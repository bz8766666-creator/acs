// Package agentruntime is the single execution-runtime boundary for ARTEX
// agents. Planner, Worker, MainAgent, Chat, and goal decomposition all resolve
// an agent's runtime here; unsupported runtimes fail explicitly instead of
// silently falling back to native.
package agentruntime

import (
	"context"
	"fmt"
	"strings"
)

const (
	RuntimeNative     = "native"
	RuntimeClaudeCode = "claudecode"
)

// RunRequest carries the identity/context of one agent run plus the native
// execution callback. Exportable metadata is available to future runtimes
// (Claude Code runner); the native runtime executes Execute in-process.
type RunRequest struct {
	AgentKey       string
	Runtime        string
	RunID          string
	TaskID         int64
	IntentID       int64
	ConversationID int64
	SessionID      string
	Prompt         string
	WorkDir        string
	Tools          []string
	Skills         []string
	ToolPolicy     ToolPolicy
	LLM            string
	Budget         int64
	// Resume asks the Claude Code runtime to resume an existing CLI session.
	Resume   string
	MaxTurns int
	// Execute is implemented only by the native runtime path. A non-native
	// runtime must ignore it and perform its own execution.
	Execute func(ctx context.Context) (text, reason string, err error)
}

type RunResult struct {
	Text   string
	Reason string
	RunID  string
}

type Runtime interface {
	Name() string
	Run(ctx context.Context, req RunRequest) (RunResult, error)
}

type nativeRuntime struct{}

func (nativeRuntime) Name() string { return RuntimeNative }

func (nativeRuntime) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	if req.Execute == nil {
		return RunResult{}, fmt.Errorf("native runtime: missing execution callback")
	}
	text, reason, err := req.Execute(ctx)
	if err != nil {
		return RunResult{}, err
	}
	return RunResult{Text: text, Reason: reason, RunID: req.RunID}, nil
}

// ClaudeCodeRun is the server-wired executor for runtime=claudecode. It talks to
// the isolated claude-runner, builds the per-run MCP config/short-lived token,
// and must not fall back to native when the runner is unavailable.
var ClaudeCodeRun func(ctx context.Context, req RunRequest) (RunResult, error)

type claudeCodeRuntime struct{}

func (claudeCodeRuntime) Name() string { return RuntimeClaudeCode }

func (claudeCodeRuntime) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	if ClaudeCodeRun == nil {
		return RunResult{}, fmt.Errorf("claudecode runtime: executor not configured")
	}
	return ClaudeCodeRun(ctx, req)
}

var runtimes = map[string]Runtime{
	RuntimeNative:     nativeRuntime{},
	RuntimeClaudeCode: claudeCodeRuntime{},
}

// Resolve returns the runtime selected by name. Empty means native (the default
// for DB rows created before the runtime column existed). Unknown names are an
// explicit error.
func Resolve(name string) (Runtime, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		name = RuntimeNative
	}
	rt, ok := runtimes[name]
	if !ok {
		available := make([]string, 0, len(runtimes))
		for k := range runtimes {
			available = append(available, k)
		}
		return nil, fmt.Errorf("runtime %q 不支持或尚未实现（当前可用: %s）", name, strings.Join(available, ", "))
	}
	return rt, nil
}
