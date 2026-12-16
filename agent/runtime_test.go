package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/internal/agentruntime"
)

func TestRunWithRuntimeUnsupportedDoesNotFallback(t *testing.T) {
	old := RuntimeResolver
	RuntimeResolver = func(agentKey string) (string, error) { return "bogus", nil }
	defer func() { RuntimeResolver = old }()

	called := false
	_, err := runWithRuntime(context.Background(), "worker", agentRuntimeRequestForTest(), func(context.Context) (string, string, error) {
		called = true
		return "ok", "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Fatalf("expected explicit runtime error, got %v", err)
	}
	if called {
		t.Fatal("native execution ran for an unsupported runtime")
	}
}

func TestRunWithRuntimeNative(t *testing.T) {
	old := RuntimeResolver
	RuntimeResolver = func(agentKey string) (string, error) { return "native", nil }
	defer func() { RuntimeResolver = old }()

	called := false
	res, err := runWithRuntime(context.Background(), "worker", agentRuntimeRequestForTest(), func(context.Context) (string, string, error) {
		called = true
		return "hello", "done", nil
	})
	if err != nil || !called || res.Text != "hello" || res.Reason != "done" {
		t.Fatalf("native runtime result = %+v, err=%v, called=%v", res, err, called)
	}
}

func agentRuntimeRequestForTest() agentruntime.RunRequest {
	return agentruntime.RunRequest{TaskID: 7, Prompt: "hi", WorkDir: "."}
}

func TestChatUnsupportedRuntimeFailsExplicitly(t *testing.T) {
	old := RuntimeResolver
	RuntimeResolver = func(agentKey string) (string, error) { return "claudecode", nil }
	defer func() { RuntimeResolver = old }()

	c := &ChatAgent{}
	_, err := c.Chat(context.Background(), "custom_agent", "session-1", "hi", 1, 0, false, nil)
	if err == nil || !strings.Contains(err.Error(), "claudecode") {
		t.Fatalf("expected explicit claudecode runtime error, got %v", err)
	}
}
