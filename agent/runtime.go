package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/Autumn-27/artex/internal/agentruntime"
)

// RuntimeResolver returns the runtime name stored for an agent. The server wires
// it to the PG agents table; tests without a server default to native.
var RuntimeResolver func(agentKey string) (string, error)

// ResolveRuntime resolves an agent's configured runtime name. An unknown agent or
// a DB failure is returned so callers fail explicitly.
func ResolveRuntime(agentKey string) (string, error) {
	if RuntimeResolver == nil {
		return agentruntime.RuntimeNative, nil
	}
	name, err := RuntimeResolver(agentKey)
	if err != nil {
		return "", err
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		name = agentruntime.RuntimeNative
	}
	return name, nil
}

// ensureRuntime validates the runtime before expensive setup (sandbox, MCP
// connections, session creation). Unsupported runtimes fail here.
func ensureRuntime(agentKey string) error {
	name, err := ResolveRuntime(agentKey)
	if err != nil {
		return fmt.Errorf("无法读取 agent %q 的 runtime: %w", agentKey, err)
	}
	if _, err := agentruntime.Resolve(name); err != nil {
		return fmt.Errorf("agent %q: %w", agentKey, err)
	}
	return nil
}

// runWithRuntime dispatches one agent run through the resolved runtime. The
// native implementation invokes the supplied callback; future runtimes can use
// the exported request metadata and ignore the callback.
func runWithRuntime(ctx context.Context, agentKey string, req agentruntime.RunRequest, native func(context.Context) (string, string, error)) (agentruntime.RunResult, error) {
	name, err := ResolveRuntime(agentKey)
	if err != nil {
		return agentruntime.RunResult{}, fmt.Errorf("无法读取 agent %q 的 runtime: %w", agentKey, err)
	}
	req.AgentKey, req.Runtime = agentKey, name
	if req.RunID == "" {
		req.RunID = TaskPromptContextFrom(ctx).RunID
	}
	if req.Execute == nil {
		req.Execute = native
	}
	rt, err := agentruntime.Resolve(name)
	if err != nil {
		return agentruntime.RunResult{}, fmt.Errorf("agent %q: %w", agentKey, err)
	}
	return rt.Run(ctx, req)
}
