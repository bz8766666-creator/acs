package cairnimport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSidecarSource(t *testing.T) {
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Cairn-Token")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/snapshot":
			_, _ = w.Write([]byte(`{"snapshot":{"sha256":"abc","size_bytes":10,"tables":{"projects":1,"facts":2},"read_only":true},"read_only":true}`))
		case "/api/projects":
			if r.URL.Query().Get("offset") != "0" || r.URL.Query().Get("limit") != "500" {
				t.Errorf("projects page params: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"projects":[{"id":"p1","title":"Legacy","status":"active","created_at":"2026-12-01T00:00:00Z"}],"read_only":true}`))
		case "/api/projects/p1/facts":
			_, _ = w.Write([]byte(`{"rows":[{"id":"origin","project_id":"p1","description":"origin"},{"id":"f001","project_id":"p1","description":"fact"}],"read_only":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	src := NewSidecarSource(srv.URL, "secret-token")
	defer src.Close()
	info, err := src.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.SHA256 != "abc" || info.Tables["facts"] != 2 || !info.ReadOnly {
		t.Fatalf("info = %+v", info)
	}
	if gotToken != "secret-token" {
		t.Fatalf("token header = %q", gotToken)
	}
	projects, err := fetchAllProjects(context.Background(), src)
	if err != nil || len(projects) != 1 || rowString(projects[0], "id") != "p1" {
		t.Fatalf("projects = %v err=%v", projects, err)
	}
	rows, err := fetchAll(context.Background(), src, "p1", "facts", 2)
	if err != nil || len(rows) != 2 || rowString(rows[1], "description") != "fact" {
		t.Fatalf("facts = %v err=%v", rows, err)
	}
	if src.Kind() != "sidecar" || src.Ref() != srv.URL {
		t.Fatalf("source identity = %s %s", src.Kind(), src.Ref())
	}
}
