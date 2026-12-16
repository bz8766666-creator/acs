// Package cairnsidecar implements the read-only Cairn migration sidecar: an
// immutable snapshot exporter and a query-only HTTP/MCP server. It never opens
// the live Cairn database for writing and exposes no write tools.
package cairnsidecar

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Tables is the read-only whitelist of Cairn tables the sidecar may expose.
// Older Cairn snapshots may lack some of them; callers filter by availability.
var Tables = []string{
	"projects", "facts", "intents", "intent_sources", "hints", "assets",
	"asset_links", "findings", "receipts", "tasks", "costs", "tool_calls",
	"scoped_counters", "settings", "counters", "controller_locks",
}

// SnapshotInfo describes an exported snapshot. It is safe to expose: it has no
// secrets and no row contents.
type SnapshotInfo struct {
	Path       string           `json:"path,omitempty"`
	SHA256     string           `json:"sha256"`
	SizeBytes  int64            `json:"size_bytes"`
	Tables     map[string]int64 `json:"tables"`
	ExportedAt time.Time        `json:"exported_at"`
	ReadOnly   bool             `json:"read_only"`
}

func sqliteFileURI(path string, params url.Values) string {
	u := &url.URL{Scheme: "file", Path: path}
	if len(params) > 0 {
		u.RawQuery = params.Encode()
	}
	return u.String()
}

// OpenSnapshot opens a snapshot strictly read-only: immutable=1 tells SQLite not
// to create journal/WAL/SHM files beside it, and query_only rejects any write.
func OpenSnapshot(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(abs); err != nil {
		return nil, err
	} else if st.IsDir() {
		return nil, fmt.Errorf("snapshot path is a directory: %s", abs)
	}
	params := url.Values{"mode": {"ro"}, "immutable": {"1"}}
	db, err := sql.Open("sqlite", sqliteFileURI(abs, params))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(`PRAGMA query_only=ON`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// ExportSnapshot copies the live Cairn DB into a consistent standalone snapshot
// using VACUUM INTO. The source is opened read-only; the destination is written
// atomically and accompanied by a .sha256 file.
func ExportSnapshot(ctx context.Context, src, dst string) (*SnapshotInfo, error) {
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	dstAbs, err := filepath.Abs(dst)
	if err != nil {
		return nil, err
	}
	if srcAbs == dstAbs {
		return nil, errors.New("source and destination must differ")
	}
	if st, err := os.Stat(srcAbs); err != nil {
		return nil, err
	} else if st.IsDir() {
		return nil, fmt.Errorf("source is a directory: %s", srcAbs)
	}
	if err := os.MkdirAll(filepath.Dir(dstAbs), 0o750); err != nil {
		return nil, err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", dstAbs, os.Getpid())
	_ = os.Remove(tmp)
	params := url.Values{"mode": {"ro"}}
	srcDB, err := sql.Open("sqlite", sqliteFileURI(srcAbs, params))
	if err != nil {
		return nil, err
	}
	defer srcDB.Close()
	// VACUUM INTO reads the source and creates a fresh, standalone DB file. The
	// source connection stays read-only; no writes touch the live Cairn file.
	if _, err := srcDB.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("snapshot export: %w", err)
	}
	if err := os.Rename(tmp, dstAbs); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	info, err := InspectSnapshot(ctx, dstAbs)
	if err != nil {
		return nil, err
	}
	sum := info.SHA256
	if err := os.WriteFile(dstAbs+".sha256", []byte(sum+"  "+filepath.Base(dstAbs)+"\n"), 0o640); err != nil {
		return nil, err
	}
	return info, nil
}

// VerifySnapshotFile checks the .sha256 sibling (if present) and returns the
// snapshot metadata.
func VerifySnapshotFile(ctx context.Context, path string) (*SnapshotInfo, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := InspectSnapshot(ctx, abs)
	if err != nil {
		return nil, err
	}
	if data, err := os.ReadFile(abs + ".sha256"); err == nil {
		want := strings.Fields(string(data))
		if len(want) > 0 && want[0] != info.SHA256 {
			return nil, fmt.Errorf("snapshot sha256 mismatch: want %s got %s", want[0], info.SHA256)
		}
	}
	return info, nil
}

// InspectSnapshot opens a snapshot read-only, hashes the file and counts every
// whitelisted table that exists.
func InspectSnapshot(ctx context.Context, path string) (*SnapshotInfo, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	info := &SnapshotInfo{Path: abs, SizeBytes: st.Size(), Tables: map[string]int64{}, ExportedAt: time.Now().UTC(), ReadOnly: true}
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	info.SHA256 = hex.EncodeToString(h.Sum(nil))
	db, err := OpenSnapshot(abs)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := db.QueryRowContext(ctx, `PRAGMA query_only`).Scan(new(int)); err != nil {
		return nil, err
	}
	existing, err := existingTables(ctx, db)
	if err != nil {
		return nil, err
	}
	for _, t := range Tables {
		if !existing[t] {
			continue
		}
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM "`+t+`"`).Scan(&n); err != nil {
			return nil, err
		}
		info.Tables[t] = n
	}
	return info, nil
}

func existingTables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

func allowedTable(table string) bool {
	for _, t := range Tables {
		if t == table {
			return true
		}
	}
	return false
}

// tableColumns returns column names for a table in declared order.
func tableColumns(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	if !allowedTable(table) {
		return nil, fmt.Errorf("table %q is not readable", table)
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info("`+table+`")`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(cols) == 0 {
		return nil, fmt.Errorf("table %q does not exist in this snapshot", table)
	}
	sort.Strings(cols)
	return cols, nil
}

// Row is a JSON-safe snapshot row.
type Row map[string]any

// QueryTable reads rows from one whitelisted table with optional project filter.
func QueryTable(ctx context.Context, db *sql.DB, table, projectID string, limit, offset int) ([]Row, error) {
	if !allowedTable(table) {
		return nil, fmt.Errorf("table %q is not readable", table)
	}
	cols, err := tableColumns(ctx, db, table)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
	}
	q := `SELECT ` + strings.Join(quoted, ",") + ` FROM "` + table + `"`
	args := []any{}
	if projectID != "" {
		for _, c := range cols {
			if c == "project_id" {
				q += ` WHERE project_id = ?`
				args = append(args, projectID)
				break
			}
		}
	}
	// Prefer a deterministic recent-first order where a time/id column exists.
	// The id tie-breaker matters for pagination: rows written in the same second
	// share created_at, and an unordered tie would let LIMIT/OFFSET pages overlap
	// or skip rows.
	if hasCol(cols, "created_at") {
		q += ` ORDER BY created_at DESC`
		if hasCol(cols, "id") {
			q += `, id DESC`
		}
	} else if hasCol(cols, "id") {
		q += ` ORDER BY id DESC`
	}
	q += ` LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := Row{}
		for i, c := range cols {
			row[c] = jsonSafe(vals[i])
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func hasCol(cols []string, name string) bool {
	for _, c := range cols {
		if c == name {
			return true
		}
	}
	return false
}

func jsonSafe(v any) any {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	default:
		return x
	}
}

func jsonBytes(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
