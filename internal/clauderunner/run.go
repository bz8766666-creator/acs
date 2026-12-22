package clauderunner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type runRequest struct {
	TaskID             string           `json:"task_id"`
	AgentKey           string           `json:"agent_key"`
	Prompt             string           `json:"prompt"`
	Profile            Profile          `json:"profile"`
	AllowedTools       []string         `json:"allowed_tools"`
	DisallowedTools    []string         `json:"disallowed_tools"`
	MCPConfig          map[string]any   `json:"mcp_config"`
	StrictMCPConfig    bool             `json:"strict_mcp_config"`
	AppendSystemPrompt string           `json:"append_system_prompt"`
	SessionID          string           `json:"session_id"`
	Resume             string           `json:"resume"`
	MaxBudgetUSD       *float64         `json:"max_budget_usd"`
	MaxTurns           *int             `json:"max_turns"`
	PermissionMode     string           `json:"permission_mode"`
	SkipPermissions    bool             `json:"skip_permissions"`
	ScopeHook          *scopeHookConfig `json:"scope_hook"`
}

type scopeHookConfig struct {
	URL    string `json:"url"`
	Token  string `json:"token"`
	TaskID string `json:"task_id"`
}

func (s *Server) startRun(ctx context.Context, args map[string]any) map[string]any {
	raw, _ := json.Marshal(args)
	var req runRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return toolError("invalid run arguments: " + err.Error())
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return toolError("prompt is required")
	}
	if err := ValidateProfile(&req.Profile); err != nil {
		return toolError(err.Error())
	}
	if req.MaxBudgetUSD != nil && *req.MaxBudgetUSD <= 0 {
		return toolError("max_budget_usd must be positive")
	}
	if req.MaxTurns != nil && *req.MaxTurns <= 0 {
		return toolError("max_turns must be positive")
	}
	if _, err := exec.LookPath(s.cfg.ClaudeCLI); err != nil {
		return toolError("Claude CLI not available: " + s.cfg.ClaudeCLI)
	}
	job, err := s.jobs.Create(&Job{
		TaskID: req.TaskID, AgentKey: req.AgentKey, ProfileName: req.Profile.Name,
		Model: req.Profile.Model, SessionID: req.SessionID, Resume: req.Resume, Status: "queued",
	})
	if err != nil {
		return toolError("create job: " + err.Error())
	}
	dir, err := s.jobs.Dir(job.RunID)
	if err != nil {
		return toolError(err.Error())
	}
	for _, name := range []string{"workspace", "artifacts", "home"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o750); err != nil {
			_ = s.jobs.MarkFinished(job.RunID, "failed", err.Error(), 1)
			return toolError("prepare job dir: " + err.Error())
		}
	}
	// Prompt and per-run MCP config are sensitive artifacts; keep them out of
	// job.json/request metadata and restrict permissions.
	if err := os.WriteFile(filepath.Join(dir, "prompt.txt"), []byte(req.Prompt), 0o600); err != nil {
		_ = s.jobs.MarkFinished(job.RunID, "failed", err.Error(), 1)
		return toolError("write prompt: " + err.Error())
	}
	if len(req.MCPConfig) > 0 {
		b, _ := json.MarshalIndent(req.MCPConfig, "", "  ")
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), b, 0o600); err != nil {
			_ = s.jobs.MarkFinished(job.RunID, "failed", err.Error(), 1)
			return toolError("write mcp config: " + err.Error())
		}
	}
	if req.ScopeHook != nil {
		hook := req.ScopeHook
		if strings.TrimSpace(hook.URL) == "" || strings.TrimSpace(hook.Token) == "" || strings.TrimSpace(hook.TaskID) == "" {
			_ = s.jobs.MarkFinished(job.RunID, "failed", "scope hook is incomplete", 1)
			return toolError("scope hook is incomplete")
		}
		scriptPath := filepath.Join(dir, "scope-hook.js")
		script := strings.Join([]string{
			"#!/usr/bin/env node",
			"let raw = '';",
			"process.stdin.setEncoding('utf8');",
			"process.stdin.on('data', (c) => { raw += c; });",
			"process.stdin.on('end', async () => {",
			"  try {",
			"    const ev = JSON.parse(raw || '{}');",
			"    const body = JSON.stringify({task_id: process.env.ARTEX_SCOPE_TASK || '', tool_name: ev.tool_name || '', tool_input: ev.tool_input || {}});",
			"    const res = await fetch(process.env.ARTEX_SCOPE_URL, {method: 'POST', headers: {'Content-Type': 'application/json', 'Authorization': 'Bearer ' + (process.env.ARTEX_SCOPE_TOKEN || '')}, body});",
			"    let j = {}; try { j = await res.json(); } catch {}",
			"    if (!res.ok || !j.allowed) { process.stderr.write((j && j.message) || '任务授权范围校验失败，已阻止工具调用'); process.exit(2); }",
			"    process.exit(0);",
			"  } catch (e) { process.stderr.write('任务授权范围校验服务不可用，已阻止工具调用'); process.exit(2); }",
			"});",
			"",
		}, "\n")
		if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
			_ = s.jobs.MarkFinished(job.RunID, "failed", err.Error(), 1)
			return toolError("write scope hook: " + err.Error())
		}
		settings := map[string]any{
			"hooks": map[string]any{
				"PreToolUse": []map[string]any{{
					"matcher": "Bash|WebFetch|WebSearch",
					"hooks": []map[string]any{{
						"type":    "command",
						"command": "node " + strconv.Quote(scriptPath),
						"timeout": 30,
					}},
				}},
			},
		}
		sb, _ := json.MarshalIndent(settings, "", "  ")
		if err := os.WriteFile(filepath.Join(dir, "scope-settings.json"), sb, 0o600); err != nil {
			_ = s.jobs.MarkFinished(job.RunID, "failed", err.Error(), 1)
			return toolError("write scope hook settings: " + err.Error())
		}
	}
	meta := map[string]any{
		"task_id": req.TaskID, "agent_key": req.AgentKey, "profile_name": req.Profile.Name,
		"model": req.Profile.Model, "base_url": req.Profile.BaseURL, "allowed_tools": req.AllowedTools,
		"disallowed_tools": req.DisallowedTools, "strict_mcp_config": req.StrictMCPConfig,
		"session_id": req.SessionID, "resume": req.Resume, "max_budget_usd": req.MaxBudgetUSD,
		"max_turns": req.MaxTurns, "permission_mode": req.PermissionMode, "skip_permissions": req.SkipPermissions,
		"scope_hook_enabled": req.ScopeHook != nil,
	}
	metaRaw, _ := json.MarshalIndent(meta, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, "request.json"), metaRaw, 0o640)
	go s.runJob(job.RunID, req)
	return toolJSON(map[string]any{"run_id": job.RunID, "status": "queued", "job": job})
}

func (s *Server) runJob(runID string, req runRequest) {
	dir, err := s.jobs.Dir(runID)
	if err != nil {
		return
	}
	active := filepath.Join(dir, "active")
	_ = os.WriteFile(active, []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o600)
	defer os.Remove(active)
	_ = s.jobs.UpdateStatus(runID, "running", "")

	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.RunTimeout)
	defer cancel()
	s.cancels.Store(runID, context.CancelFunc(cancel))
	defer s.cancels.Delete(runID)

	args := buildClaudeArgs(req, dir)
	cmd := exec.CommandContext(ctx, s.cfg.ClaudeCLI, args...)
	cmd.Dir = filepath.Join(dir, "workspace")
	cmd.Stdin = strings.NewReader(req.Prompt)
	cmd.Env = append(os.Environ(),
		"HOME="+filepath.Join(dir, "home"),
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_AUTOUPDATER=1",
		"ANTHROPIC_AUTH_TOKEN="+req.Profile.APIKey,
		"ANTHROPIC_MODEL="+req.Profile.Model,
	)
	if req.Profile.BaseURL != "" {
		cmd.Env = append(cmd.Env, "ANTHROPIC_BASE_URL="+req.Profile.BaseURL)
	}
	if req.Profile.Proxy != "" {
		cmd.Env = append(cmd.Env, "HTTPS_PROXY="+req.Profile.Proxy, "HTTP_PROXY="+req.Profile.Proxy)
	}
	if req.ScopeHook != nil {
		cmd.Env = append(cmd.Env,
			"ARTEX_SCOPE_URL="+req.ScopeHook.URL,
			"ARTEX_SCOPE_TOKEN="+req.ScopeHook.Token,
			"ARTEX_SCOPE_TASK="+req.ScopeHook.TaskID,
		)
	}
	stdout, err := os.OpenFile(filepath.Join(dir, "stdout.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		cmd.Stdout = stdout
		defer stdout.Close()
	}
	stderr, err := os.OpenFile(filepath.Join(dir, "stderr.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		cmd.Stderr = stderr
		defer stderr.Close()
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = 30 * time.Second
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-t.C:
				_ = os.Chtimes(active, now, now)
			}
		}
	}()
	err = cmd.Run()
	if ctx.Err() == context.Canceled {
		_ = s.jobs.MarkFinished(runID, "cancelled", "cancelled by request", 0)
		return
	}
	if err != nil {
		code := 1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		_ = s.jobs.MarkFinished(runID, "failed", err.Error(), code)
		return
	}
	_ = s.jobs.MarkFinished(runID, "done", "", 0)
}

func appendListArg(args []string, flag string, values []string) []string {
	if len(values) == 0 {
		return args
	}
	args = append(args, flag)
	return append(args, values...)
}

func buildClaudeArgs(req runRequest, jobDir string) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if req.Profile.Model != "" {
		args = append(args, "--model", req.Profile.Model)
	}
	if req.Resume != "" {
		args = append(args, "--resume", req.Resume)
	} else if req.SessionID != "" {
		args = append(args, "--session-id", req.SessionID)
	}
	if req.AppendSystemPrompt != "" {
		args = append(args, "--append-system-prompt", req.AppendSystemPrompt)
	}
	if len(req.MCPConfig) > 0 {
		args = append(args, "--mcp-config", filepath.Join(jobDir, "mcp.json"))
	}
	if req.StrictMCPConfig {
		args = append(args, "--strict-mcp-config")
	}
	if req.ScopeHook != nil {
		args = append(args, "--settings", filepath.Join(jobDir, "scope-settings.json"))
	}
	args = appendListArg(args, "--allowedTools", req.AllowedTools)
	args = appendListArg(args, "--disallowedTools", req.DisallowedTools)
	if req.MaxBudgetUSD != nil && *req.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(*req.MaxBudgetUSD, 'f', -1, 64))
	}
	if req.MaxTurns != nil && *req.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(*req.MaxTurns))
	}
	if req.PermissionMode != "" {
		args = append(args, "--permission-mode", req.PermissionMode)
	}
	if req.SkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

func (s *Server) statusPayload(job *Job) map[string]any {
	out := map[string]any{"run_id": job.RunID, "status": job.Status, "job": job}
	if dir, err := s.jobs.Dir(job.RunID); err == nil {
		for _, name := range []string{"stdout.jsonl", "stderr.log"} {
			if info, err := os.Stat(filepath.Join(dir, name)); err == nil {
				out[name+"_bytes"] = info.Size()
			}
		}
	}
	return out
}

func readCapped(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, limit)
	n, _ := f.Read(buf)
	return string(buf[:n])
}

func (s *Server) pullRun(args map[string]any) map[string]any {
	runID, _ := args["run_id"].(string)
	if runID == "" {
		return toolError("run_id is required")
	}
	job, err := s.jobs.Get(runID)
	if err != nil {
		return toolError(err.Error())
	}
	dir, err := s.jobs.Dir(runID)
	if err != nil {
		return toolError(err.Error())
	}
	out := map[string]any{
		"run_id": runID, "status": job.Status, "job": job,
		"stdout": readCapped(filepath.Join(dir, "stdout.jsonl"), 8<<20),
		"stderr": readCapped(filepath.Join(dir, "stderr.log"), 1<<20),
	}
	return toolJSON(out)
}
