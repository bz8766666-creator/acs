package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/agentruntime"
	"github.com/Autumn-27/artex/internal/claudecode"
	"github.com/Autumn-27/artex/mcphttp"
)

const defaultClaudeRunnerURL = "http://claude-runner:8791/mcp"

func (s *Server) claudeRunnerURL() string {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_RUNNER_URL")); v != "" {
		return v
	}
	return defaultClaudeRunnerURL
}

func (s *Server) claudeRunnerCall(ctx context.Context, tool string, args any) (map[string]any, error) {
	token := strings.TrimSpace(os.Getenv("CLAUDE_RUNNER_TOKEN"))
	if token == "" {
		return nil, fmt.Errorf("CLAUDE_RUNNER_TOKEN 未配置")
	}
	client, err := mcphttp.New(ctx, "claude-runner", s.claudeRunnerURL(), map[string]string{"X-Claude-Runner-Token": token}, false)
	if err != nil {
		return nil, fmt.Errorf("连接 Claude runner 失败: %w", err)
	}
	defer client.Close()
	text, err := client.Call(ctx, tool, args)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, fmt.Errorf("Claude runner 返回格式无效: %w", err)
	}
	return out, nil
}

// claudeProfileFor resolves the Anthropic-compatible profile for one agent run.
// Task runs use the same precedence as native (agent binding -> routing policy /
// task chain -> global); conversations use agent binding -> active profile.
// Only format=anthropic is accepted; nothing is silently converted.
func (s *Server) claudeProfileFor(agentKey string, taskID int64) (*db.LLMProfile, string, error) {
	if s != nil && s.m != nil && s.m.pg != nil && taskID > 0 {
		if t, ok := s.m.Task(strconv.FormatInt(taskID, 10)); ok && t != nil {
			res, err := s.resolveTaskRoleLLM(t, agentKey)
			if err != nil {
				return nil, "", err
			}
			if res.ProfileID == nil {
				return nil, res.Source, fmt.Errorf("claude runtime 需要绑定的 LLM Profile（当前来源 %s: %s）", res.Source, res.Reason)
			}
			p, err := s.m.pg.ProfileByID(*res.ProfileID)
			if err != nil || p == nil {
				return nil, res.Source, fmt.Errorf("读取 LLM Profile 失败: %v", err)
			}
			if err := validateAnthropicProfile(p); err != nil {
				return nil, res.Source, err
			}
			return p, res.Source, nil
		}
	}
	if s == nil || s.m == nil || s.m.pg == nil {
		return nil, "", fmt.Errorf("database unavailable")
	}
	if a, err := s.m.pg.GetAgentByKey(agentKey); err == nil && a != nil && a.LLMProfileID != nil {
		if p, err := s.m.pg.ProfileByID(*a.LLMProfileID); err == nil && p != nil {
			if err := validateAnthropicProfile(p); err != nil {
				return nil, "agent_binding", err
			}
			return p, "agent_binding", nil
		}
	}
	if p, err := s.m.pg.ActiveProfile(); err == nil && p != nil {
		if err := validateAnthropicProfile(p); err != nil {
			return nil, "global_profile", err
		}
		return p, "global_profile", nil
	}
	return nil, "global", fmt.Errorf("没有可用的 Anthropic LLM Profile")
}

func validateAnthropicProfile(p *db.LLMProfile) error {
	if p == nil {
		return fmt.Errorf("LLM Profile 不存在")
	}
	if strings.ToLower(strings.TrimSpace(p.Format)) != "anthropic" {
		return fmt.Errorf("Claude runtime 只支持 anthropic 格式的 LLM Profile（当前 %q: %s）", p.Format, p.Name)
	}
	if strings.TrimSpace(p.APIKey) == "" {
		return fmt.Errorf("LLM Profile %s 未设置 API Key", p.Name)
	}
	return nil
}

func claudeSessionKey(req agentruntime.RunRequest) string {
	agentKey := req.AgentKey
	if req.TaskID > 0 {
		if agentKey == "worker" && req.IntentID > 0 {
			return fmt.Sprintf("task:%d:worker:intent:%d", req.TaskID, req.IntentID)
		}
		return fmt.Sprintf("task:%d:%s", req.TaskID, agentKey)
	}
	if req.ConversationID > 0 {
		return fmt.Sprintf("conv:%d:%s", req.ConversationID, agentKey)
	}
	return fmt.Sprintf("session:%s:%s", req.SessionID, agentKey)
}

type claudeInvocation struct {
	AgentKey       string
	TaskID         int64
	IntentID       int64
	ConversationID int64
	SessionKey     string
	Prompt         string
	Resume         string
	MaxTurns       int
	MaxBudgetUSD   float64
}

// runClaudeInvocation executes one Claude CLI job through the isolated runner:
// profile validation, per-run MCP token/config, allowlist, stream-json parsing,
// usage ledger and session resume bookkeeping.
func (s *Server) runClaudeInvocation(ctx context.Context, inv claudeInvocation) (claudecode.Result, string, error) {
	if strings.TrimSpace(inv.Prompt) == "" {
		return claudecode.Result{}, "", fmt.Errorf("prompt 为空")
	}
	profile, _, err := s.claudeProfileFor(inv.AgentKey, inv.TaskID)
	if err != nil {
		return claudecode.Result{}, "", err
	}
	var mcpConfig map[string]any
	var scopeHook map[string]any
	// Fail closed: network-capable CLI built-ins are not exposed unless the
	// agent explicitly opts in through its tool_policy.
	builtinTools := append([]string(nil), claudecode.SafeBuiltinTools...)
	var mcpToolNames []string
	if inv.TaskID > 0 {
		if !s.m.pg.GetBool(db.SettingMCPServerEnabled, false) {
			return claudecode.Result{}, "", fmt.Errorf("runtime=claudecode 需要启用 ARTEX MCP 服务器（/api/mcp-server/settings enabled=true）")
		}
		tok, plaintext, err := s.issueAgentRunToken(inv.AgentKey, inv.TaskID, inv.SessionKey, []string{db.APIScopeRead, db.APIScopeTaskControl}, 50*time.Minute)
		if err != nil {
			return claudecode.Result{}, "", fmt.Errorf("签发 run token 失败: %w", err)
		}
		defer func() { _ = s.m.pg.RevokeAPIToken(tok.ID) }()
		mcpURL := strings.TrimSpace(os.Getenv("ARTEX_MCP_URL"))
		if mcpURL == "" {
			mcpURL = "http://artex:8787/mcp"
		}
		mcpConfig = map[string]any{
			"mcpServers": map[string]any{
				"artex": map[string]any{
					"type": "http", "url": mcpURL,
					"headers": map[string]any{"Authorization": "Bearer " + plaintext},
				},
			},
		}
		scopeURL := strings.TrimRight(mcpURL, "/") + "/scope-check"
		// Only tools the token+tool_policy allow are advertised to the CLI.
		for _, tool := range s.mcpTools() {
			if s.mcpToolAllowed(tok, tool) {
				mcpToolNames = append(mcpToolNames, tool.Name)
			}
		}
		scopeHook = map[string]any{
			"url": scopeURL, "token": plaintext, "task_id": strconv.FormatInt(inv.TaskID, 10),
		}
	}
	// Filter CLI built-ins through the agent's tool policy (if any).
	if a, err := s.m.pg.GetAgentByKey(inv.AgentKey); err == nil && a != nil {
		if policy, perr := agentruntime.ParseToolPolicy([]byte(a.ToolPolicy)); perr == nil && !policy.Empty() {
			all := append(append([]string(nil), claudecode.SafeBuiltinTools...), claudecode.NetworkBuiltinTools...)
			filtered := all[:0]
			for _, name := range all {
				if policy.Allows(name) {
					filtered = append(filtered, name)
				}
			}
			builtinTools = filtered
		}
		if inv.MaxTurns == 0 && a.MaxTurns > 0 {
			inv.MaxTurns = a.MaxTurns
		}
	}
	allowed := claudecode.AllowedTools(builtinTools, mcpToolNames)

	sessionKey := inv.SessionKey
	if sessionKey == "" {
		sessionKey = fmt.Sprintf("task:%d:%s", inv.TaskID, inv.AgentKey)
	}
	// The Claude runner gives every invocation a fresh HOME/workspace, so a CLI
	// session from an earlier run is not resumable. Auto-resuming the stored
	// Claude session made the first call succeed and every subsequent call fail
	// with "No conversation found with session ID". Only honor an explicit
	// caller-supplied resume and otherwise start a fresh isolated session.
	resume := inv.Resume
	sessionID := ""
	if resume == "" {
		sessionID = claudecode.SessionUUID(sessionKey)
	}
	appendPrompt := ""
	if inv.TaskID > 0 {
		var goal, scopeSummary string
		if t, err := s.m.pg.GetTask(inv.TaskID); err == nil && t != nil {
			goal = t.Goal
		}
		if s.m.assets != nil {
			if scopes, err := s.m.assets.ListTaskScope(inv.TaskID); err == nil && len(scopes) > 0 {
				scopeSummary = agent.FormatTaskScope(scopes)
			}
		}
		appendPrompt = claudecode.AppendSystemPrompt(strconv.FormatInt(inv.TaskID, 10), goal, scopeSummary, inv.SessionKey)
	} else {
		appendPrompt = claudecode.AppendSystemPrompt("", "", "", inv.SessionKey)
	}
	// Reuse the agent's ARTEX role prompt so runtime=claudecode keeps the same
	// methodology/constraints as native; append-only (never replaces CLI rules).
	if a, err := s.m.pg.GetAgentByKey(inv.AgentKey); err == nil && a != nil {
		if rolePrompt, perr := s.m.pg.CurrentPrompt(a.ID); perr == nil && strings.TrimSpace(rolePrompt) != "" {
			appendPrompt += "\n\n[ARTEX Agent Role Prompt]\n" + rolePrompt
		}
	}
	maxBudget := inv.MaxBudgetUSD
	if maxBudget <= 0 && inv.TaskID > 0 {
		remaining, bounded, budgetErr := s.claudeRemainingBudget(inv.TaskID)
		if budgetErr != nil {
			return claudecode.Result{}, "", fmt.Errorf("读取任务预算失败: %w", budgetErr)
		}
		if bounded {
			if remaining <= 0 {
				s.pauseTaskForBudget(strconv.FormatInt(inv.TaskID, 10), "Claude Code 任务预算已用尽")
				return claudecode.Result{}, "", fmt.Errorf("任务 USD 预算已用尽，Claude Code 调用已阻止")
			}
			maxBudget = remaining
		}
	}
	taskArg := ""
	if inv.TaskID > 0 {
		taskArg = strconv.FormatInt(inv.TaskID, 10)
	}
	args := map[string]any{
		"task_id": taskArg, "agent_key": inv.AgentKey, "prompt": inv.Prompt,
		"profile": map[string]any{
			"name": profile.Name, "format": profile.Format, "model": profile.Model,
			"base_url": profile.BaseURL, "api_key": profile.APIKey, "proxy": profile.Proxy,
		},
		"allowed_tools":        allowed,
		"strict_mcp_config":    len(mcpConfig) > 0,
		"append_system_prompt": appendPrompt,
	}
	if len(mcpConfig) > 0 {
		args["mcp_config"] = mcpConfig
	}
	if resume != "" {
		args["resume"] = resume
	} else {
		args["session_id"] = sessionID
	}
	if inv.MaxTurns > 0 {
		args["max_turns"] = inv.MaxTurns
	}
	if maxBudget > 0 {
		args["max_budget_usd"] = maxBudget
	}
	if scopeHook != nil {
		args["scope_hook"] = scopeHook
	}
	started, err := s.claudeRunnerCall(ctx, "claude_run", args)
	if err != nil {
		return claudecode.Result{}, "", fmt.Errorf("启动 Claude run 失败: %w", err)
	}
	runID, _ := started["run_id"].(string)
	if runID == "" {
		return claudecode.Result{}, "", fmt.Errorf("Claude runner 未返回 run_id")
	}
	_ = s.m.pg.CreateClaudeRun(db.ClaudeRun{
		RunID: runID, TaskID: inv.TaskID, AgentKey: inv.AgentKey, IntentID: inv.IntentID,
		ConversationID: inv.ConversationID, SessionKey: sessionKey, Model: profile.Model,
		ProfileID: profile.ID, Status: "queued",
	})
	// Poll the runner until terminal or ctx cancellation. On cancellation send a
	// SIGTERM-backed claude_cancel and return immediately.
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	status := "queued"
	for {
		select {
		case <-ctx.Done():
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = s.claudeRunnerCall(cctx, "claude_cancel", map[string]any{"run_id": runID})
			cancel()
			_ = s.m.pg.FinishClaudeRun(runID, "cancelled", "", ctx.Err().Error(), 0, 0, 0, 0, 0)
			return claudecode.Result{}, runID, ctx.Err()
		case <-ticker.C:
			st, err := s.claudeRunnerCall(ctx, "claude_status", map[string]any{"run_id": runID})
			if err != nil {
				_ = s.m.pg.FinishClaudeRun(runID, "failed", "", err.Error(), 0, 0, 0, 0, 0)
				return claudecode.Result{}, runID, fmt.Errorf("查询 Claude run 状态失败: %w", err)
			}
			status, _ = st["status"].(string)
			if status == "done" || status == "failed" || status == "cancelled" {
				goto done
			}
		}
	}
done:
	pulled, err := s.claudeRunnerCall(ctx, "claude_pull", map[string]any{"run_id": runID})
	if err != nil {
		_ = s.m.pg.FinishClaudeRun(runID, "failed", "", err.Error(), 0, 0, 0, 0, 0)
		return claudecode.Result{}, runID, fmt.Errorf("拉取 Claude 输出失败: %w", err)
	}
	stdout, _ := pulled["stdout"].(string)
	res, perr := claudecode.ParseStreamText(stdout)
	if perr != nil && status == "done" {
		_ = s.m.pg.FinishClaudeRun(runID, "failed", "", perr.Error(), 0, 0, 0, 0, 0)
		return claudecode.Result{}, runID, fmt.Errorf("解析 Claude 输出失败: %w", perr)
	}
	s.recordClaudeUsage(profile, inv.AgentKey, inv.TaskID, inv.IntentID, runID, status, res)
	if res.SessionID != "" && status == "done" && !res.IsError {
		_ = s.m.pg.SaveClaudeSession(db.ClaudeSession{
			SessionKey: sessionKey, TaskID: inv.TaskID, AgentKey: inv.AgentKey,
			ClaudeSessionID: res.SessionID, RunID: runID,
		})
	}
	_ = s.m.pg.FinishClaudeRun(runID, status, res.SessionID, res.ErrorText, res.Usage.CostUSD,
		res.Usage.InputTokens, res.Usage.OutputTokens, res.Usage.CacheRead, res.Usage.CacheWrite)
	if status == "cancelled" {
		_ = s.m.pg.FinishClaudeRun(runID, "cancelled", res.SessionID, "cancelled", res.Usage.CostUSD,
			res.Usage.InputTokens, res.Usage.OutputTokens, res.Usage.CacheRead, res.Usage.CacheWrite)
		return res, runID, context.Canceled
	}
	if status != "done" || res.IsError {
		msg := res.ErrorText
		if msg == "" && status != "done" {
			msg = "Claude run " + status
		}
		return res, runID, fmt.Errorf("Claude run 失败: %s", msg)
	}
	return res, runID, nil
}

// claudeRemainingBudget is the stricter of the task total / daily remaining USD.
// bounded=false means the task has no configured USD budget. A bounded result
// with remaining<=0 must be rejected by the caller (never converted to 0 means
// unlimited). The old "< $0.01 => 0" behavior silently removed the cap.
func (s *Server) claudeRemainingBudget(taskID int64) (remaining float64, bounded bool, err error) {
	return s.taskBudgetRemaining(taskID)
}

// recordClaudeUsage writes the unified cost ledger row for one Claude CLI run.
// Profile prices win; if unset, the CLI-reported total_cost_usd is used.
func (s *Server) recordClaudeUsage(profile *db.LLMProfile, agentKey string, taskID, intentID int64, runID, status string, res claudecode.Result) {
	if s == nil || s.m == nil || s.m.pg == nil || profile == nil {
		return
	}
	u := res.Usage
	usd := 0.0
	priceSource := ""
	if profile.InputCostPerMTok > 0 || profile.OutputCostPerMTok > 0 || profile.CachedInputCostPerMTok > 0 {
		usd = float64(u.InputTokens)/1e6*profile.InputCostPerMTok +
			float64(u.OutputTokens)/1e6*profile.OutputCostPerMTok +
			float64(u.CacheRead)/1e6*profile.CachedInputCostPerMTok
		priceSource = "profile_prices"
	} else if u.CostUSD > 0 {
		usd = u.CostUSD
		priceSource = "claude_cli"
	}
	ledgerStatus := "ok"
	if status != "done" || res.IsError {
		ledgerStatus = "error"
	}
	var taskIDStr string
	if taskID > 0 {
		taskIDStr = strconv.FormatInt(taskID, 10)
	}
	_ = s.m.pg.InsertLLMUsage(&db.LLMUsage{
		TaskID: taskIDStr, Worker: agentKey, Model: profile.Model, ProfileName: profile.Name,
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
		Status: ledgerStatus, USD: usd, ProfileID: profile.ID, AgentKey: agentKey, RunID: runID,
		IntentID: intentID, Engine: "claudecode", PriceSource: priceSource,
		InputCostPerMTok: profile.InputCostPerMTok, OutputCostPerMTok: profile.OutputCostPerMTok,
		CachedInputCostPerMTok: profile.CachedInputCostPerMTok,
	})
}

// runClaudeCodeRuntime is the agentruntime.ClaudeCodeRun hook for runtime=claudecode.
func (s *Server) runClaudeCodeRuntime(ctx context.Context, req agentruntime.RunRequest) (agentruntime.RunResult, error) {
	inv := claudeInvocation{
		AgentKey: req.AgentKey, TaskID: req.TaskID, IntentID: req.IntentID,
		ConversationID: req.ConversationID, SessionKey: claudeSessionKey(req),
		Prompt: req.Prompt, Resume: req.Resume, MaxTurns: req.MaxTurns,
	}
	// Propagate task/scope prompt context into the append prompt via SessionKey.
	if tc := agent.TaskPromptContextFrom(ctx); tc.TaskID != "" || tc.TaskGoal != "" {
		// AppendSystemPrompt is built from DB in runClaudeInvocation; this preserves
		// any caller-provided run identity for the CLI session key.
		if inv.SessionKey == "" {
			inv.SessionKey = "run:" + tc.RunID
		}
	}
	res, _, err := s.runClaudeInvocation(ctx, inv)
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	return agentruntime.RunResult{Text: res.Text, RunID: req.RunID}, nil
}
