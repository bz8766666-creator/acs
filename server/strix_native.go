package server

import (
	"context"
	"encoding/json"
	"log"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
)

// strixNativeTools exposes the same scope-checked strix_* handlers used by the
// ARTEX MCP Gateway directly to native agents that are bound to them in the
// tools table. It must never expose the raw runner's MCP: the wrapper owns
// task_scope validation, locks, reuse limits, ledger accounting and artifact
// import. The per-call task_id is forced from the current run context so a
// native tool call cannot select another task.
func (s *Server) strixNativeTools() []actool.CoreTool {
	var out []actool.CoreTool
	for _, tool := range s.mcpGatewayTools() {
		if !strings.HasPrefix(tool.Name, "strix_") {
			continue
		}
		t := tool
		out = append(out, wrTool(t.Name, t.Description, nativeStrixSchema(t.Schema),
			func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
				ri := agent.RunInfoFrom(ctx)
				if ri.TaskID <= 0 {
					return actool.Errorf("Strix 工具只能在任务运行中使用（缺少当前任务上下文）"), nil
				}
				var args map[string]any
				if len(in) == 0 {
					args = map[string]any{}
				} else if err := json.Unmarshal(in, &args); err != nil || args == nil {
					msg := "参数无效: 需要 JSON object"
					if err != nil {
						msg = "参数无效: " + err.Error()
					}
					return actool.Errorf(msg), nil
				}
				args["task_id"] = strconv.FormatInt(ri.TaskID, 10)
				raw, err := json.Marshal(args)
				if err != nil {
					return actool.Errorf("参数无效: " + err.Error()), nil
				}
				tok := &db.APIToken{
					Kind: db.APITokenKindAgentRun, AgentKey: ri.AgentKey, TaskID: ri.TaskID,
					Scopes: []string{db.APIScopeRead, db.APIScopeTaskControl},
				}
				return t.Run(ctx, tok, raw)
			}))
	}
	return out
}

// nativeStrixSchema removes task_id from the model-facing signature: the
// wrapper always fills it from the authenticated native run context.
func nativeStrixSchema(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	if props, ok := src["properties"].(map[string]any); ok {
		p := make(map[string]any, len(props))
		for k, v := range props {
			if k != "task_id" {
				p[k] = v
			}
		}
		out["properties"] = p
	}
	if req, ok := src["required"]; ok {
		switch r := req.(type) {
		case []string:
			n := make([]string, 0, len(r))
			for _, x := range r {
				if x != "task_id" {
					n = append(n, x)
				}
			}
			out["required"] = n
		case []any:
			n := make([]any, 0, len(r))
			for _, x := range r {
				if s, ok := x.(string); !ok || s != "task_id" {
					n = append(n, x)
				}
			}
			out["required"] = n
		}
	}
	return out
}

// seedStrixNativeTools registers the wrapper tools so the existing per-agent
// tools-table binding filters them to the Strix's intended agents. SeedTool is
// first-insert only, preserving any operator edits.
func (s *Server) seedStrixNativeTools() {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	agents, _ := json.Marshal([]string{"worker", "auto", "pentest"})
	for _, t := range s.strixNativeTools() {
		schema, _ := json.Marshal(t.InputSchema())
		if err := s.m.pg.SeedTool(t.Name(), t.Description(), schema, agents); err != nil {
			log.Printf("[tools] seed %s failed: %v", t.Name(), err)
		}
	}
}
