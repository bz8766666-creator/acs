package server

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/strixrunner"
)

func TestStrixTargetDigestStableAndOrderIndependent(t *testing.T) {
	a := strixTargetDigest([]string{"https://example.test", "api.example.test", "https://example.test"})
	b := strixTargetDigest([]string{"api.example.test", "https://example.test"})
	if a == "" || a != b {
		t.Fatalf("digest not stable: %q vs %q", a, b)
	}
	if a == strixTargetDigest([]string{"api.example.test"}) {
		t.Fatal("different target sets must not collide")
	}
}

func TestStrixTargetHost(t *testing.T) {
	for target, want := range map[string]string{
		"https://example.test/path": "example.test",
		"example.test:8443/a":       "example.test",
		"10.0.0.5:443":              "10.0.0.5",
	} {
		got, ok := strixTargetHost(target)
		if !ok || got != want {
			t.Fatalf("strixTargetHost(%q)=%q,%v want %q", target, got, ok, want)
		}
	}
	for _, target := range []string{"./src", "/data/target", "~/.cache"} {
		if host, ok := strixTargetHost(target); ok || host != "" {
			t.Fatalf("local path %q must not be network-scoped: %q", target, host)
		}
	}
}

func TestStrixRunnerStatusAndSchema(t *testing.T) {
	if got := runnerStatus(map[string]any{"status": "done"}); got != "done" {
		t.Fatalf("status=%q", got)
	}
	if got := runnerStatus(map[string]any{"job": map[string]any{"status": "running"}}); got != "running" {
		t.Fatalf("nested status=%q", got)
	}
	for _, name := range []string{"strix_scan", "strix_status", "strix_pull", "strix_cancel", "strix_runs"} {
		if strixToolSchemas()[name] == nil {
			t.Fatalf("missing schema %s", name)
		}
	}
}

func TestStrixRunnerClientCanStartScan(t *testing.T) {
	m := strixrunner.Manifest{Schema: 1, Runner: "strix-runner", StrixVersion: "1.8.1", StrixCommit: "394a652971850271bb838fd6e3976199bc7415ef", BaseImage: "ghcr.io/usestrix/strix-sandbox@sha256:test", KaliImage: "cairn/strix-kali@sha256:test"}
	runner, err := strixrunner.New(strixrunner.Config{Token: "runner-token", JobRoot: t.TempDir(), KaliImage: m.KaliImage, StrixCLI: "/usr/bin/true"}, m)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(runner.Handler())
	defer srv.Close()
	t.Setenv("STRIX_RUNNER_URL", srv.URL+"/mcp")
	t.Setenv("STRIX_RUNNER_TOKEN", "runner-token")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The real server's MCP handler is Streamable HTTP; exercise the same client
	// path (initialize + tools/call) against the real runner handler.
	res, err := (&Server{}).strixRunnerCall(ctx, "strix_scan", map[string]any{"targets": []string{"https://example.test"}, "scan_mode": "quick"})
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := res["run_id"].(string); id == "" {
		t.Fatalf("runner did not return run_id: %+v", res)
	}
	// Let the fake child and its job goroutine finish before TempDir cleanup.
	time.Sleep(100 * time.Millisecond)
}
