package agentruntime

import (
	"context"
	"testing"
)

func TestResolveRuntimes(t *testing.T) {
	if rt, err := Resolve(""); err != nil || rt.Name() != RuntimeNative {
		t.Fatalf("empty runtime should resolve native: rt=%v err=%v", rt, err)
	}
	if rt, err := Resolve("native"); err != nil || rt.Name() != RuntimeNative {
		t.Fatalf("native runtime: rt=%v err=%v", rt, err)
	}
	if rt, err := Resolve("claudecode"); err != nil || rt.Name() != RuntimeClaudeCode {
		t.Fatalf("claudecode runtime: rt=%v err=%v", rt, err)
	}
}

func TestNativeRunAndPolicy(t *testing.T) {
	rt, _ := Resolve("native")
	res, err := rt.Run(context.Background(), RunRequest{Execute: func(context.Context) (string, string, error) {
		return "text", "done", nil
	}})
	if err != nil || res.Text != "text" {
		t.Fatalf("native run: %+v err=%v", res, err)
	}
	p := ToolPolicy{Allow: []string{"mcp__browser__*"}, Deny: []string{"mcp__browser__danger"}}
	if !p.Allows("mcp__browser__navigate") || p.Allows("mcp__browser__danger") || p.Allows("Bash") {
		t.Fatalf("unexpected policy result")
	}
}
