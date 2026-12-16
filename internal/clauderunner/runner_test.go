package clauderunner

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

func testManifest() Manifest {
	return Manifest{Schema: 1, Runner: "claude-runner", ClaudeCLIPackage: "@anthropic-ai/claude-code", ClaudeCLIVersion: "2.1.98", NodeImage: "node:22-bookworm-slim", RunnerImage: "ruoji6/claude-runner:latest"}
}

func TestProfileValidationRequiresAnthropic(t *testing.T) {
	if err := ValidateProfile(&Profile{Format: "anthropic", Model: "claude-test", APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateProfile(&Profile{Format: "openai", Model: "x", APIKey: "k"}); err == nil {
		t.Fatal("non-anthropic profile must be rejected")
	}
	if err := ValidateProfile(&Profile{Format: "anthropic", Model: "x"}); err == nil {
		t.Fatal("missing API key must be rejected")
	}
	if err := ValidateProfile(&Profile{Format: "anthropic", Model: "x", APIKey: "k", BaseURL: "ftp://x"}); err == nil {
		t.Fatal("non-http base URL must be rejected")
	}
}

func TestClaudeRunStoresNoKeyAndPullsOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	root := t.TempDir()
	script := filepath.Join(root, "fake-claude.sh")
	body := "#!/bin/sh\ncat >/dev/null\ncat <<'JSON'\n{\"type\":\"result\",\"result\":\"ok\",\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}\nJSON\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Token: "tok", JobRoot: filepath.Join(root, "jobs"), ClaudeCLI: script, RunTimeout: 10 * time.Second}, testManifest())
	if err != nil {
		t.Fatal(err)
	}
	res := s.callTool(context.Background(), "claude_run", map[string]any{
		"task_id": "42", "prompt": "do the work",
		"profile":       map[string]any{"name": "p", "format": "anthropic", "model": "claude-test", "api_key": "secret-key", "base_url": "https://api.example.test"},
		"allowed_tools": []string{"Read", "Grep"}, "strict_mcp_config": true,
		"mcp_config": map[string]any{"mcpServers": map[string]any{}},
	})
	if res["isError"] == true {
		t.Fatalf("run failed: %+v", res)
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
	dir, _ := s.jobs.Dir(started.RunID)
	for _, name := range []string{"job.json", "request.json"} {
		data, _ := os.ReadFile(filepath.Join(dir, name))
		if strings.Contains(string(data), "secret-key") {
			t.Fatalf("%s leaked API key", name)
		}
	}
	pulled := s.callTool(context.Background(), "claude_pull", map[string]any{"run_id": started.RunID})
	if pulled["isError"] == true {
		t.Fatalf("pull failed: %+v", pulled)
	}
	text := pulled["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, "result") || !strings.Contains(text, "stdout") {
		t.Fatalf("pull missing output: %s", text)
	}
	// Wait for the run goroutine to remove its active marker.
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(dir, "active")); os.IsNotExist(err) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestClaudeRunnerRejectsNonAnthropicAndFixedFlags(t *testing.T) {
	s, err := New(Config{Token: "tok", JobRoot: t.TempDir(), ClaudeCLI: "/usr/bin/true"}, testManifest())
	if err != nil {
		t.Fatal(err)
	}
	res := s.callTool(context.Background(), "claude_run", map[string]any{
		"prompt": "x", "profile": map[string]any{"format": "openai", "model": "x", "api_key": "k"},
	})
	if res["isError"] != true {
		t.Fatal("non-anthropic profile must fail")
	}
	budget, turns := 1.5, 4
	args := strings.Join(buildClaudeArgs(runRequest{
		Profile: Profile{Model: "claude-x"}, AllowedTools: []string{"Read", "Grep"},
		MCPConfig: map[string]any{"mcpServers": map[string]any{}}, StrictMCPConfig: true,
		MaxBudgetUSD: &budget, MaxTurns: &turns, PermissionMode: "default",
	}, "/tmp/job"), " ")
	for _, want := range []string{"-p", "--output-format stream-json", "--model claude-x", "--mcp-config /tmp/job/mcp.json", "--strict-mcp-config", "--allowedTools Read Grep", "--max-budget-usd 1.5", "--max-turns 4", "--permission-mode default"} {
		if !strings.Contains(args, want) {
			t.Fatalf("args missing %q: %s", want, args)
		}
	}
	for _, forbidden := range []string{"--dangerously-skip-permissions"} {
		if strings.Contains(args, forbidden) {
			t.Fatalf("default args must not include %q: %s", forbidden, args)
		}
	}
}
