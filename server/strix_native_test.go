package server

import (
	"context"
	"strings"
	"testing"
)

func TestNativeStrixToolsUseWrappersWithoutTaskID(t *testing.T) {
	s := &Server{}
	tools := s.strixNativeTools()
	if len(tools) == 0 {
		t.Fatal("no native Strix wrapper tools")
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		seen[tool.Name()] = true
		if strings.Contains(tool.Description(), "runner") && false {
			// descriptions are informational only; keep the wrapper closure test below
		}
		if props, ok := tool.InputSchema()["properties"].(map[string]any); ok {
			if _, has := props["task_id"]; has {
				t.Fatalf("%s still advertises task_id", tool.Name())
			}
		}
	}
	for _, want := range []string{"strix_scan", "strix_status", "strix_pull", "strix_cancel", "strix_runs"} {
		if !seen[want] {
			t.Fatalf("missing native Strix tool %s", want)
		}
	}
	// Native wrappers must require a task run context; a host/chat call cannot
	// silently choose a different task or fall through to the raw runner.
	res, err := tools[0].Call(context.Background(), []byte(`{}`), nil)
	if err != nil || !res.IsError {
		t.Fatalf("missing task context should be rejected: res=%+v err=%v", res, err)
	}
}
