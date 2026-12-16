package strixrunner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildScanArgsUsesOnlyFixedParameters(t *testing.T) {
	budget := 3.5
	turns := 60
	args := strings.Join(buildScanArgs(scanRequest{
		Targets: []string{"https://a.test", "https://b.test"}, ScanMode: "quick",
		ScopeMode: "full", DiffBase: "origin/main", Skills: []string{"sql_injection"},
		MaxBudgetUSD: &budget, MaxTurns: &turns,
	}), " ")
	for _, want := range []string{"-n", "-t https://a.test", "-t https://b.test", "--scan-mode quick", "--scope-mode full", "--diff-base origin/main", "--skills sql_injection", "--max-budget 3.5", "--max-turns 60"} {
		if !strings.Contains(args, want) {
			t.Fatalf("args missing %q: %s", want, args)
		}
	}
	for _, forbidden := range []string{"--scope ", "--spec ", "--json-schema"} {
		if strings.Contains(args, forbidden) {
			t.Fatalf("args expose forbidden %q: %s", forbidden, args)
		}
	}
}

func TestStrixJobOutcomeUsesArtifactsNotExitCode(t *testing.T) {
	writeRun := func(t *testing.T, status, complete string) string {
		t.Helper()
		dir := t.TempDir()
		runDir := filepath.Join(dir, "strix_runs", "run-x")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "run.json"), []byte(`{"run_id":"run-x","status":"`+status+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "coverage.json"), []byte(`{"schema_version":1,"completeness":{"complete":`+complete+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "findings.sarif"), []byte(`{"version":"2.1.0","runs":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	if status, _ := strixJobOutcome(writeRun(t, "completed", "true"), os.ErrClosed); status != "done" {
		t.Fatalf("completed run with non-zero outer error should be done, got %s", status)
	}
	if status, _ := strixJobOutcome(writeRun(t, "running", "false"), os.ErrClosed); status != "failed" {
		t.Fatalf("incomplete run that exited should be failed, got %s", status)
	}
	empty := t.TempDir()
	if status, _ := strixJobOutcome(empty, nil); status != "failed" {
		t.Fatalf("missing artifacts should fail, got %s", status)
	}
}
