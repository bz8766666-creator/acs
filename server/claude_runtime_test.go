package server

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/agentruntime"
)

func TestValidateAnthropicProfile(t *testing.T) {
	if err := validateAnthropicProfile(&db.LLMProfile{Format: "anthropic", Model: "claude-x", APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := validateAnthropicProfile(&db.LLMProfile{Format: "openai", Model: "gpt", APIKey: "k"}); err == nil || !strings.Contains(err.Error(), "anthropic") {
		t.Fatalf("openai profile must be rejected: %v", err)
	}
	if err := validateAnthropicProfile(&db.LLMProfile{Format: "ANTHROPIC", Model: "claude-x"}); err == nil {
		t.Fatal("missing API key must be rejected")
	}
}

func TestClaudeSessionKeyIdentity(t *testing.T) {
	cases := []struct {
		req  agentruntime.RunRequest
		want string
	}{
		{agentruntime.RunRequest{AgentKey: "worker", TaskID: 7, IntentID: 3}, "task:7:worker:intent:3"},
		{agentruntime.RunRequest{AgentKey: "planner", TaskID: 7}, "task:7:planner"},
		{agentruntime.RunRequest{AgentKey: "custom", ConversationID: 9}, "conv:9:custom"},
	}
	for _, tc := range cases {
		if got := claudeSessionKey(tc.req); got != tc.want {
			t.Fatalf("key=%q want %q", got, tc.want)
		}
	}
}

func TestClaudeRuntimeRequiresExecutorWhenUnset(t *testing.T) {
	old := agentruntime.ClaudeCodeRun
	agentruntime.ClaudeCodeRun = nil
	defer func() { agentruntime.ClaudeCodeRun = old }()
	rt, err := agentruntime.Resolve("claudecode")
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.Run(context.Background(), agentruntime.RunRequest{AgentKey: "worker", Prompt: "x"})
	if err == nil || !strings.Contains(err.Error(), "claudecode") {
		t.Fatalf("expected explicit claudecode executor error, got %v", err)
	}
}
