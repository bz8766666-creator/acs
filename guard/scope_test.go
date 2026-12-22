package guard

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/intercept"
)

func TestGuardTargetScopeGate(t *testing.T) {
	g := New()
	var gotTask int64
	g.SetTargetScopeChecker(func(_ context.Context, taskID int64, host string) (bool, string) {
		gotTask = taskID
		if taskID == 7 && host == "example.com" {
			return true, ""
		}
		return false, "目标不在授权范围内"
	})
	ctx := intercept.WithTaskContext(context.Background(), "7", "worker", nil)
	input, _ := json.Marshal(map[string]string{"url": "https://example.com/a"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "WebFetch", input); blocked {
		t.Fatal("in-scope WebFetch was blocked")
	}
	if gotTask != 7 {
		t.Fatalf("checker task = %d, want 7", gotTask)
	}
	bad, _ := json.Marshal(map[string]string{"url": "https://evil.example/a"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "WebFetch", bad); !blocked {
		t.Fatal("out-of-scope WebFetch was allowed")
	}
	bashBad, _ := json.Marshal(map[string]string{"command": "curl evil.example/path"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "Bash", bashBad); !blocked {
		t.Fatal("out-of-scope bare-host curl was allowed")
	}

	// No task context must fail closed for target tools.
	if blocked, _, _ := g.Hooks().PreToolUse(context.Background(), "WebFetch", input); !blocked {
		t.Fatal("unbound WebFetch was allowed")
	}
}

func TestGuardTargetScopeGateMCPToolArgs(t *testing.T) {
	g := New()
	g.SetTargetScopeChecker(func(_ context.Context, _ int64, host string) (bool, string) {
		if host == "example.com" {
			return true, ""
		}
		return false, "目标不在授权范围内"
	})
	ctx := intercept.WithTaskContext(context.Background(), "7", "worker", nil)
	inScope, _ := json.Marshal(map[string]any{
		"url":    "https://example.com/login",
		"method": "GET",
		"note":   "open the authorized page",
	})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__browser__browser_navigate", inScope); blocked {
		t.Fatal("in-scope MCP browser navigation was blocked")
	}
	outOfScope, _ := json.Marshal(map[string]any{
		"url":    "https://outside.invalid/path",
		"method": "GET",
	})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__browser__browser_navigate", outOfScope); !blocked {
		t.Fatal("out-of-scope MCP browser navigation was allowed")
	}
	nested, _ := json.Marshal(map[string]any{
		"targets": []any{"https://example.com/a", "https://evil.example/b"},
	})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__custom__scan", nested); !blocked {
		t.Fatal("out-of-scope target nested in MCP args was allowed")
	}
	noHost, _ := json.Marshal(map[string]any{"task_id": "7", "agent_key": "worker"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__custom__status", noHost); blocked {
		t.Fatal("hostless MCP metadata call was blocked")
	}
}
