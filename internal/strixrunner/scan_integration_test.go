package strixrunner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRunnerExecutesFakeStrixAndPullsArtifacts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	root := t.TempDir()
	script := filepath.Join(root, "fake-strix.sh")
	body := `#!/bin/sh
set -e
mkdir -p strix_runs/run-fake
cat > strix_runs/run-fake/run.json <<'JSON'
{"run_id":"run-fake","status":"completed","llm_usage":{"cost":0.5,"input_tokens":10,"output_tokens":5}}
JSON
cat > strix_runs/run-fake/coverage.json <<'JSON'
{"schema_version":1,"completeness":{"complete":true},"entries":[{"surface":"auth","outcome":"reported"}]}
JSON
cat > strix_runs/run-fake/findings.sarif <<'JSON'
{"version":"2.1.0","runs":[{"results":[{"kind":"fail","ruleId":"sqli","message":{"text":"SQL Injection\n\ntest"},"properties":{"strix":{"severity":"high","id":"v1"}}}]}]}
JSON
exit 0
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	m := Manifest{Schema: 1, Runner: "strix-runner", StrixVersion: "1.8.1", StrixCommit: "394a652971850271bb838fd6e3976199bc7415ef", BaseImage: "ghcr.io/usestrix/strix-sandbox@sha256:test", KaliImage: "cairn/strix-kali@sha256:test"}
	s, err := New(Config{Token: "tok", JobRoot: filepath.Join(root, "jobs"), KaliImage: m.KaliImage, StrixCLI: script, ScanTimeout: 10 * time.Second}, m)
	if err != nil {
		t.Fatal(err)
	}
	res := s.callTool(context.Background(), "strix_scan", map[string]any{"targets": []string{"https://example.test"}, "scan_mode": "quick"})
	if res["isError"] == true {
		t.Fatalf("scan failed: %+v", res)
	}
	content := res["content"].([]map[string]any)[0]["text"].(string)
	var started struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(content), &started); err != nil || started.RunID == "" {
		t.Fatalf("start payload: %s", content)
	}
	deadline := time.Now().Add(5 * time.Second)
	var job *Job
	for time.Now().Before(deadline) {
		job, _ = s.jobs.Get(started.RunID)
		if job != nil && (job.Status == "done" || job.Status == "failed") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job == nil || job.Status != "done" {
		t.Fatalf("job=%+v", job)
	}
	// Wait for the active marker cleanup by the run goroutine.
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(root, "jobs", started.RunID, "active")); os.IsNotExist(err) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Artifact output is deterministic and pinned to the job, not a global latest-run.
	pulled := s.callTool(context.Background(), "strix_pull", map[string]any{"run_id": started.RunID})
	if pulled["isError"] == true {
		t.Fatalf("pull failed: %+v", pulled)
	}
	text := pulled["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, "findings.sarif") || !strings.Contains(text, "artifact_hash") {
		t.Fatalf("pull missing artifacts: %s", text)
	}
}
