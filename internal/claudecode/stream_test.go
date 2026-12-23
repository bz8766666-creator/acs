package claudecode

import (
	"strings"
	"testing"
)

func TestParseStreamExtractsTextUsageAndSession(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-123","model":"claude-test"}`,
		`{"type":"assistant","message":{"model":"claude-test","content":[{"type":"text","text":"thinking..."}],"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":10,"cache_creation_input_tokens":5}}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"final answer"}]}}`,
		`{"type":"result","subtype":"success","result":"final answer","session_id":"sess-123","total_cost_usd":0.02,"usage":{"input_tokens":120,"output_tokens":30,"cache_read_input_tokens":15,"cache_creation_input_tokens":5}}`,
		`not json log line`,
	}, "\n")
	res, err := ParseStreamText(stream)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "final answer" || res.IsError {
		t.Fatalf("result=%+v", res)
	}
	if res.SessionID != "sess-123" || res.Model != "claude-test" {
		t.Fatalf("session/model = %q/%q", res.SessionID, res.Model)
	}
	// The result event's usage overwrites earlier per-message usage.
	if res.Usage.InputTokens != 120 || res.Usage.OutputTokens != 30 || res.Usage.CacheRead != 15 || res.Usage.CacheWrite != 5 {
		t.Fatalf("usage=%+v", res.Usage)
	}
	if res.Usage.CostUSD != 0.02 {
		t.Fatalf("cost=%v", res.Usage.CostUSD)
	}
}

func TestParseStreamErrorAndEmpty(t *testing.T) {
	if _, err := ParseStreamText(""); err == nil {
		t.Fatal("empty output must error")
	}
	res, err := ParseStreamText(`{"type":"result","subtype":"error","is_error":true,"error":"quota exceeded"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || res.ErrorText != "quota exceeded" {
		t.Fatalf("error result=%+v", res)
	}
}

func TestParseStreamErrorsArrayDetail(t *testing.T) {
	res, err := ParseStreamText(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["No conversation found with session ID: abc"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || res.ErrorText != "No conversation found with session ID: abc" {
		t.Fatalf("error detail=%+v", res)
	}
}

func TestSessionUUIDStable(t *testing.T) {
	a := SessionUUID("task:7:worker:intent:3")
	b := SessionUUID("task:7:worker:intent:3")
	c := SessionUUID("task:7:planner")
	if a != b || a == c {
		t.Fatalf("uuid unstable: %q %q %q", a, b, c)
	}
	if len(a) != 36 || a[14] != '4' {
		t.Fatalf("not a uuid v4 shape: %q", a)
	}
}

func TestAllowedToolsAndAppendPrompt(t *testing.T) {
	tools := AllowedTools([]string{"Read", "Bash"}, []string{"record_fact", "mcp__artex__list_facts"})
	joined := strings.Join(tools, ",")
	for _, want := range []string{"Read", "Bash", "mcp__artex__record_fact", "mcp__artex__list_facts"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("allowed tools missing %q: %v", want, tools)
		}
	}
	prompt := AppendSystemPrompt("7", "goal", "root_domain:example.test", "run-1")
	for _, want := range []string{"TaskID", "TaskGoal", "TaskScope", "gate-first", "task_scope"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("append prompt missing %q", want)
		}
	}
}
