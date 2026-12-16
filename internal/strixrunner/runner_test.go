package strixrunner

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	m := Manifest{Schema: 1, Runner: "strix-runner", StrixVersion: "1.8.1", StrixCommit: "394a652971850271bb838fd6e3976199bc7415ef", BaseImage: "ghcr.io/usestrix/strix-sandbox@sha256:test", KaliImage: "cairn/strix-kali@sha256:test"}
	s, err := New(Config{Token: "tok", JobRoot: t.TempDir(), KaliImage: m.KaliImage}, m)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHealthAndFixedMCPSchema(t *testing.T) {
	s := testServer(t)
	h := s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "394a652971850271bb838fd6e3976199bc7415ef") {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
	reqBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(reqBody))
	req.Header.Set("X-Strix-Runner-Token", "tok")
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("tools/list status = %d", rec.Code)
	}
	var resp struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range resp.Result.Tools {
		got[tool.Name] = true
		props, _ := tool.InputSchema["properties"].(map[string]any)
		for _, forbidden := range []string{"scope", "spec", "json_schema"} {
			if _, ok := props[forbidden]; ok {
				t.Fatalf("%s exposes forbidden property %s", tool.Name, forbidden)
			}
		}
	}
	for _, want := range []string{"strix_scan", "strix_status", "strix_cancel", "strix_pull", "strix_runs"} {
		if !got[want] {
			t.Fatalf("missing fixed tool %s", want)
		}
	}
}

func TestRunnerRequiresTokenAndDoesNotPretendToScan(t *testing.T) {
	s := testServer(t)
	h := s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)))
	if rec.Code != 401 {
		t.Fatalf("unauthorized status = %d", rec.Code)
	}
	req := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"strix_scan","arguments":{}}}`))
	req.Header.Set("X-Strix-Runner-Token", "tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Result.IsError {
		t.Fatalf("T3.1 scan must be explicitly not implemented: %s", rec.Body.String())
	}
}

func TestJobCleanupOnlyRemovesExpiredTerminalJobs(t *testing.T) {
	root := t.TempDir()
	store, err := NewJobStore(root)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := store.Create(&Job{ID: "run-old", Status: "failed"})
	old.UpdatedAt = time.Now().Add(-48 * time.Hour)
	if err := writeJob(filepath.Join(root, old.ID, "job.json"), old); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(root, old.ID), old.UpdatedAt, old.UpdatedAt)
	live, _ := store.Create(&Job{ID: "run-live", Status: "running"})
	_ = os.WriteFile(filepath.Join(root, live.ID, "active"), []byte("1"), 0o600)
	n, err := store.CleanupOrphans(time.Now(), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("removed %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(root, old.ID)); !os.IsNotExist(err) {
		t.Fatal("old job directory still exists")
	}
	if _, err := os.Stat(filepath.Join(root, live.ID)); err != nil {
		t.Fatal("live job directory was removed")
	}
}

func TestReapOrphanContainersUsesDedicatedProxy(t *testing.T) {
	root := t.TempDir()
	store, err := NewJobStore(root)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := store.Create(&Job{ID: "run-old", Status: "failed"})
	old.UpdatedAt = time.Now().Add(-48 * time.Hour)
	if err := writeJob(filepath.Join(root, old.ID, "job.json"), old); err != nil {
		t.Fatal(err)
	}
	deleted := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Strix-Docker-Token") != "tok" {
			http.Error(w, "unauthorized", 401)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
			if r.URL.Query().Get("filters") == "" {
				http.Error(w, "missing filter", 400)
				return
			}
			_, _ = w.Write([]byte(`[{"Id":"cid1","Created":` + `0` + `,"Labels":{"strix.runner.managed":"true","strix.runner.owner":"strix-runner","strix.run-id":"run-old"}}]`))
		case r.Method == http.MethodDelete && r.URL.Path == "/containers/cid1":
			deleted = "yes"
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := &Server{cfg: Config{DockerHost: srv.URL, DockerToken: "tok", JobTTL: 24 * time.Hour}, jobs: store}
	n, err := s.reapOrphanContainers(t.Context(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || deleted != "yes" {
		t.Fatalf("removed=%d deleted=%q", n, deleted)
	}
}

func TestRunnerJobStatusCancelAndRuns(t *testing.T) {
	s := testServer(t)
	job, err := s.jobs.Create(&Job{ID: "run-job", Status: "queued", Labels: map[string]string{"strix-run-id": "run-job"}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(args string) map[string]any {
		body := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":` + args + `}`
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		req.Header.Set("X-Strix-Runner-Token", "tok")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out struct {
			Result map[string]any `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Result
	}
	res := call(`{"name":"strix_status","arguments":{"run_id":"run-job"}}`)
	if res["isError"] == true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), job.ID) {
		t.Fatalf("status: %+v", res)
	}
	res = call(`{"name":"strix_cancel","arguments":{"run_id":"run-job"}}`)
	if res["isError"] == true {
		t.Fatalf("cancel: %+v", res)
	}
	got, _ := s.jobs.Get("run-job")
	if got.Status != "cancelling" {
		t.Fatalf("status after cancel = %q", got.Status)
	}
	res = call(`{"name":"strix_runs","arguments":{"limit":1}}`)
	if res["isError"] == true || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), "run-job") {
		t.Fatalf("runs: %+v", res)
	}
	res = call(`{"name":"strix_scan","arguments":{"targets":["https://example.test"]}}`)
	if res["isError"] != true {
		t.Fatal("T3.1 strix_scan must stay explicitly unimplemented")
	}
}

func TestJobCleanupReclaimsStaleActiveMarker(t *testing.T) {
	root := t.TempDir()
	store, err := NewJobStore(root)
	if err != nil {
		t.Fatal(err)
	}
	job, _ := store.Create(&Job{ID: "run-crashed", Status: "running"})
	job.CreatedAt = time.Now().Add(-48 * time.Hour)
	job.UpdatedAt = job.CreatedAt
	if err := writeJob(filepath.Join(root, job.ID, "job.json"), job); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(root, job.ID, "active")
	if err := os.WriteFile(active, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(active, old, old)
	if ActiveFresh := store.ActiveFresh(job.ID, time.Now(), 24*time.Hour); ActiveFresh {
		t.Fatal("stale active marker must not be trusted")
	}
	n, err := store.CleanupOrphans(time.Now(), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("removed %d, want 1", n)
	}
}
