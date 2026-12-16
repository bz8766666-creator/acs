package cairnsidecar

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func createCairnDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cairn.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
CREATE TABLE projects (id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active', created_at TEXT NOT NULL);
CREATE TABLE facts (id TEXT NOT NULL, project_id TEXT NOT NULL, description TEXT NOT NULL, PRIMARY KEY(id, project_id));
CREATE TABLE intents (id TEXT NOT NULL, project_id TEXT NOT NULL, description TEXT NOT NULL, worker TEXT, created_at TEXT NOT NULL, PRIMARY KEY(id, project_id));
CREATE TABLE hints (id TEXT NOT NULL, project_id TEXT NOT NULL, content TEXT NOT NULL, creator TEXT, created_at TEXT NOT NULL, PRIMARY KEY(id, project_id));
CREATE TABLE asset_links (id INTEGER PRIMARY KEY AUTOINCREMENT, project_id TEXT NOT NULL, asset_id TEXT NOT NULL, ref_kind TEXT NOT NULL, ref_id TEXT NOT NULL, created_at TEXT NOT NULL);
INSERT INTO projects(id,title,status,created_at) VALUES ('p1','Test Project','active','2026-01-01T00:00:00Z');
INSERT INTO facts(id,project_id,description) VALUES ('f1','p1','fact one'),('f2','p1','fact two');
INSERT INTO intents(id,project_id,description,worker,created_at) VALUES ('i1','p1','intent one','w1','2026-01-02T00:00:00Z');
INSERT INTO hints(id,project_id,content,creator,created_at) VALUES ('h1','p1','hint one','strix','2026-01-03T00:00:00Z');
`)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExportSnapshotReadOnlyAndHash(t *testing.T) {
	src := createCairnDB(t)
	before, _ := os.ReadFile(src)
	out := filepath.Join(t.TempDir(), "snapshot.db")
	info, err := ExportSnapshot(context.Background(), src, out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Tables["projects"] != 1 || info.Tables["facts"] != 2 || info.Tables["asset_links"] != 0 {
		t.Fatalf("counts=%v", info.Tables)
	}
	if len(info.SHA256) != 64 {
		t.Fatalf("sha=%q", info.SHA256)
	}
	// Source is untouched by export.
	after, _ := os.ReadFile(src)
	if !bytes.Equal(before, after) {
		t.Fatal("export modified the source database")
	}
	// Snapshot opens read-only and cannot be written.
	db, err := OpenSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects(id,title,created_at) VALUES ('p2','x','2026-01-04T00:00:00Z')`); err == nil {
		t.Fatal("snapshot accepted a write")
	}
	if _, err := os.Stat(out + ".sha256"); err != nil {
		t.Fatalf("missing sha256 sidecar: %v", err)
	}
	if _, err := VerifySnapshotFile(context.Background(), out); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// Corrupting the file must fail verification.
	_ = os.WriteFile(out+".sha256", []byte(strings.Repeat("0", 64)+"  snapshot.db\n"), 0o640)
	if _, err := VerifySnapshotFile(context.Background(), out); err == nil {
		t.Fatal("hash mismatch must fail verify")
	}
}

func TestReadOnlyQueryTableFiltersByProject(t *testing.T) {
	db, err := OpenSnapshot(createCairnDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := QueryTable(context.Background(), db, "facts", "p1", 10, 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("facts rows=%d err=%v", len(rows), err)
	}
	if _, err := QueryTable(context.Background(), db, "not_a_table", "", 10, 0); err == nil {
		t.Fatal("unknown table must fail")
	}
}

func TestSidecarMCPIsReadOnlyAndTokenGuarded(t *testing.T) {
	snap := filepath.Join(t.TempDir(), "snap.db")
	if _, err := ExportSnapshot(context.Background(), createCairnDB(t), snap); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Token: "tok"}, snap)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler()
	// /healthz is readable without token.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"read_only":true`) {
		t.Fatalf("health=%d %s", rec.Code, rec.Body.String())
	}
	// MCP requires the token.
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/mcp", strings.NewReader(body)))
	if rec.Code != 401 {
		t.Fatalf("unauthorized MCP=%d", rec.Code)
	}
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	req.Header.Set("X-Cairn-Token", "tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `cairn_list`) {
		t.Fatalf("tools/list=%d %s", rec.Code, rec.Body.String())
	}
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"cairn_list","arguments":{"table":"facts","project_id":"p1","limit":10}}}`
	req = httptest.NewRequest("POST", "/mcp", strings.NewReader(call))
	req.Header.Set("X-Cairn-Token", "tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "fact one") || !strings.Contains(rec.Body.String(), "fact two") {
		t.Fatalf("cairn_list=%d %s", rec.Code, rec.Body.String())
	}
	// REST read endpoint.
	req = httptest.NewRequest("GET", "/api/projects/p1/facts", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out struct {
		Rows []Row `json:"rows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Rows) != 2 {
		t.Fatalf("rest facts rows=%d err=%v body=%s", len(out.Rows), err, rec.Body.String())
	}
	// Write methods are not exposed.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/projects/p1/facts", strings.NewReader(`{"description":"x"}`))
	req.Header.Set("X-Cairn-Token", "tok")
	h.ServeHTTP(rec, req)
	if rec.Code == 200 {
		t.Fatal("write API unexpectedly accepted")
	}
	// Snapshot file remains unchanged after the MCP/REST reads.
	infoBefore, _ := os.Stat(snap)
	_ = infoBefore
	if _, err := os.Stat(snap + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("read-only sidecar created a WAL file: %v", err)
	}
}

func TestSidecarStartsWithoutSnapshot(t *testing.T) {
	srv, err := New(Config{Token: "tok"}, filepath.Join(t.TempDir(), "missing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"snapshot_available":false`) {
		t.Fatalf("health=%d %s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest("GET", "/api/snapshot", nil)
	req.Header.Set("X-Cairn-Token", "tok")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing snapshot api=%d", rec.Code)
	}
}
