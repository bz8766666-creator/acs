package cairnimport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/cairnsidecar"
)

// PageSize is the maximum rows per page accepted by the snapshot sidecar.
const PageSize = 500

// Source is a read-only view of a legacy Cairn snapshot. SQLite reads the
// snapshot file directly; SidecarSource reads the same snapshot through the
// T5.1 read-only HTTP sidecar.
type Source interface {
	Kind() string
	Ref() string
	Info(ctx context.Context) (*cairnsidecar.SnapshotInfo, error)
	Projects(ctx context.Context, limit, offset int) ([]cairnsidecar.Row, error)
	Rows(ctx context.Context, projectID, table string, limit, offset int) ([]cairnsidecar.Row, error)
	Close() error
}

type sqliteSource struct {
	path string
	db   *sql.DB
	info *cairnsidecar.SnapshotInfo
}

// OpenSQLiteSource opens a read-only Cairn snapshot file. It verifies the
// sibling .sha256 file when present and computes the snapshot hash/counts once.
func OpenSQLiteSource(ctx context.Context, path string) (Source, error) {
	info, err := cairnsidecar.VerifySnapshotFile(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("open snapshot: %w", err)
	}
	sqlDB, err := cairnsidecar.OpenSnapshot(path)
	if err != nil {
		return nil, fmt.Errorf("open snapshot: %w", err)
	}
	return &sqliteSource{path: info.Path, db: sqlDB, info: info}, nil
}

func (s *sqliteSource) Kind() string { return "sqlite" }
func (s *sqliteSource) Ref() string  { return s.path }

func (s *sqliteSource) Info(context.Context) (*cairnsidecar.SnapshotInfo, error) {
	return s.info, nil
}

func (s *sqliteSource) Projects(ctx context.Context, limit, offset int) ([]cairnsidecar.Row, error) {
	return cairnsidecar.QueryTable(ctx, s.db, "projects", "", limit, offset)
}

func (s *sqliteSource) Rows(ctx context.Context, projectID, table string, limit, offset int) ([]cairnsidecar.Row, error) {
	return cairnsidecar.QueryTable(ctx, s.db, table, projectID, limit, offset)
}

func (s *sqliteSource) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

// SidecarSource reads the T5.1 read-only HTTP sidecar with the internal token.
type SidecarSource struct {
	baseURL string
	token   string
	client  *http.Client
	info    *cairnsidecar.SnapshotInfo
}

// NewSidecarSource constructs a client for the read-only Cairn sidecar.
func NewSidecarSource(baseURL, token string) *SidecarSource {
	return &SidecarSource{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		client:  &http.Client{Timeout: 2 * time.Minute},
	}
}

func (s *SidecarSource) Kind() string { return "sidecar" }
func (s *SidecarSource) Ref() string  { return s.baseURL }

func (s *SidecarSource) do(ctx context.Context, method, path string, out any) error {
	if s.baseURL == "" {
		return errors.New("sidecar url is empty")
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if s.token != "" {
		req.Header.Set("X-Cairn-Token", s.token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return fmt.Errorf("sidecar %s %s: %s: %s", method, path, resp.Status, msg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("sidecar %s: invalid json: %w", path, err)
	}
	return nil
}

func (s *SidecarSource) Info(ctx context.Context) (*cairnsidecar.SnapshotInfo, error) {
	if s.info != nil {
		return s.info, nil
	}
	var out struct {
		Snapshot *cairnsidecar.SnapshotInfo `json:"snapshot"`
		ReadOnly bool                       `json:"read_only"`
	}
	if err := s.do(ctx, http.MethodGet, "/api/snapshot", &out); err != nil {
		return nil, err
	}
	if out.Snapshot == nil {
		return nil, errors.New("sidecar snapshot metadata missing")
	}
	if !out.ReadOnly || !out.Snapshot.ReadOnly {
		return nil, errors.New("sidecar did not report read_only")
	}
	s.info = out.Snapshot
	return s.info, nil
}

func (s *SidecarSource) Projects(ctx context.Context, limit, offset int) ([]cairnsidecar.Row, error) {
	var out struct {
		Projects []cairnsidecar.Row `json:"projects"`
	}
	path := fmt.Sprintf("/api/projects?limit=%d&offset=%d", limit, offset)
	if err := s.do(ctx, http.MethodGet, path, &out); err != nil {
		return nil, err
	}
	return out.Projects, nil
}

func (s *SidecarSource) Rows(ctx context.Context, projectID, table string, limit, offset int) ([]cairnsidecar.Row, error) {
	var out struct {
		Rows []cairnsidecar.Row `json:"rows"`
	}
	path := fmt.Sprintf("/api/projects/%s/%s?limit=%d&offset=%d",
		url.PathEscape(projectID), url.PathEscape(table), limit, offset)
	if err := s.do(ctx, http.MethodGet, path, &out); err != nil {
		return nil, err
	}
	return out.Rows, nil
}

func (s *SidecarSource) Close() error { return nil }

// fetchAll reads every row of one table/project. expected is the snapshot's
// declared table count; it is only used as a sanity bound, never to skip rows.
func fetchAll(ctx context.Context, src Source, projectID, table string, expected int64) ([]cairnsidecar.Row, error) {
	var out []cairnsidecar.Row
	offset := 0
	for {
		rows, err := src.Rows(ctx, projectID, table, PageSize, offset)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", table, err)
		}
		out = append(out, rows...)
		if len(rows) < PageSize {
			break
		}
		offset += len(rows)
		if expected > 0 && int64(offset) > expected+PageSize {
			return nil, fmt.Errorf("read %s: pagination exceeded expected row count %d", table, expected)
		}
	}
	return out, nil
}

// fetchAllProjects reads the projects table page by page.
func fetchAllProjects(ctx context.Context, src Source) ([]cairnsidecar.Row, error) {
	var out []cairnsidecar.Row
	offset := 0
	for {
		rows, err := src.Projects(ctx, PageSize, offset)
		if err != nil {
			return nil, fmt.Errorf("read projects: %w", err)
		}
		out = append(out, rows...)
		if len(rows) < PageSize {
			break
		}
		offset += len(rows)
	}
	return out, nil
}
