package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/intercept"
	actool "github.com/Autumn-27/norma/tool"
)

// toolClaudeCode lets a native ARTEX agent delegate a bounded coding/long
// reasoning task to the isolated Claude CLI runner. It reuses the same profile
// validation, MCP token, usage ledger and session handling as runtime=claudecode.
func (s *Server) toolClaudeCode() actool.CoreTool {
	return wrTool("claude_code",
		"把一段代码/长推理任务委托给隔离的 Claude CLI runner 执行（与 runtime=claudecode 共用执行面）。"+
			"只在原生 agent 里作为可选工具出现；传入 prompt 后 runner 在独立 workspace 中运行，"+
			"返回最终文本与用量。任务上下文自动绑定当前任务（task_scope + 短时 MCP token），"+
			"不会把 ARTEX 主密钥交给 CLI。",
		objSchema(map[string]any{
			"prompt":         strParam("要交给 Claude CLI 的完整任务说明"),
			"resume":         strParam("可选：续跑已有 Claude CLI session id"),
			"max_turns":      map[string]any{"type": "integer", "minimum": 1, "description": "可选：最大回合数"},
			"max_budget_usd": map[string]any{"type": "number", "description": "可选：最大预算（USD）"},
			"task_id":        strParam("可选：任务 id；默认取当前运行上下文"),
		}, "prompt"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Prompt       string  `json:"prompt"`
				Resume       string  `json:"resume"`
				MaxTurns     int     `json:"max_turns"`
				MaxBudgetUSD float64 `json:"max_budget_usd"`
				TaskID       string  `json:"task_id"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf("参数无效: " + err.Error()), nil
			}
			if strings.TrimSpace(a.Prompt) == "" {
				return actool.Errorf("prompt 不能为空"), nil
			}
			ri := agent.RunInfoFrom(ctx)
			agentKey := ri.AgentKey
			if agentKey == "" {
				agentKey = "worker"
			}
			taskID := ri.TaskID
			if strings.TrimSpace(a.TaskID) != "" {
				if id, err := strconv.ParseInt(strings.TrimSpace(a.TaskID), 10, 64); err == nil && id > 0 {
					taskID = id
				}
			}
			convID := intercept.ConvIDFromContext(ctx)
			sessionKey := ""
			if taskID > 0 {
				sessionKey = fmt.Sprintf("task:%d:%s:claude_code", taskID, agentKey)
			} else if convID > 0 {
				sessionKey = fmt.Sprintf("conv:%d:%s:claude_code", convID, agentKey)
			}
			res, runID, err := s.runClaudeInvocation(ctx, claudeInvocation{
				AgentKey: agentKey, TaskID: taskID, ConversationID: convID,
				SessionKey: sessionKey, Prompt: a.Prompt, Resume: a.Resume,
				MaxTurns: a.MaxTurns, MaxBudgetUSD: a.MaxBudgetUSD,
			})
			if err != nil {
				return actool.Errorf("Claude Code 执行失败: " + err.Error()), nil
			}
			return jsonResult(map[string]any{
				"run_id": runID, "text": res.Text, "session_id": res.SessionID,
				"usage": map[string]any{
					"input_tokens": res.Usage.InputTokens, "output_tokens": res.Usage.OutputTokens,
					"cache_read": res.Usage.CacheRead, "cache_write": res.Usage.CacheWrite,
				},
				"cost_usd": res.Usage.CostUSD,
			})
		})
}

// seedClaudeCodeBinding binds claude_code to the three main execution agents once,
// without resurrecting a later user unbind.
func (s *Server) seedClaudeCodeBinding() {
	const flag = "claude_code_tool_seed_v1"
	if s.m.pg.GetBool(flag, false) {
		return
	}
	if err := s.m.pg.AddAgentToToolBinding("worker", []string{"claude_code"}); err != nil {
		return
	}
	_ = s.m.pg.AddAgentToToolBinding("planner", []string{"claude_code"})
	_ = s.m.pg.AddAgentToToolBinding("mainagent", []string{"claude_code"})
	_ = s.m.pg.SetBool(flag, true)
}
