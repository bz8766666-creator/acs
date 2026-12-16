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
