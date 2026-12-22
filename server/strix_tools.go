package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/strix"
	"github.com/Autumn-27/artex/mcphttp"
	actool "github.com/Autumn-27/norma/tool"
)

const defaultStrixRunnerURL = "http://strix-runner:8790/mcp"

func (s *Server) strixRunnerCall(ctx context.Context, tool string, args any) (map[string]any, error) {
	url := strings.TrimSpace(os.Getenv("STRIX_RUNNER_URL"))
	if url == "" {
		url = defaultStrixRunnerURL
	}
	token := strings.TrimSpace(os.Getenv("STRIX_RUNNER_TOKEN"))
	if token == "" {
		return nil, fmt.Errorf("STRIX_RUNNER_TOKEN 未配置")
	}
	client, err := mcphttp.New(ctx, "strix-runner", url, map[string]string{"X-Strix-Runner-Token": token}, false)
	if err != nil {
		return nil, fmt.Errorf("连接 Strix runner 失败: %w", err)
	}
	defer client.Close()
	text, err := client.Call(ctx, tool, args)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, fmt.Errorf("Strix runner 返回格式无效: %w", err)
	}
	return out, nil
}

type strixScanRequest struct {
	TaskID       json.RawMessage `json:"task_id"`
	IntentID     json.RawMessage `json:"intent_id"`
	AgentKey     string          `json:"agent_key"`
	Targets      []string        `json:"targets"`
	Target       string          `json:"target"`
	Mode         string          `json:"mode"`
	ScanMode     string          `json:"scan_mode"`
	ScopeMode    string          `json:"scope_mode"`
	DiffBase     string          `json:"diff_base"`
	Skills       []string        `json:"skills"`
	Resume       string          `json:"resume"`
	MaxBudgetUSD *float64        `json:"max_budget_usd"`
	MaxTurns     *int            `json:"max_turns"`
	MCPConfig    string          `json:"mcp_config"`
	Force        bool            `json:"force"`
}

func strixTargetDigest(targets []string) string {
	clean := make([]string, 0, len(targets))
	seen := map[string]bool{}
	for _, t := range targets {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" && !seen[t] {
			seen[t] = true
			clean = append(clean, t)
		}
	}
	sort.Strings(clean)
	h := sha256.Sum256([]byte(strings.Join(clean, "\n")))
	return hex.EncodeToString(h[:])
}

func strixStableID(prefix, raw string) string {
	h := sha256.Sum256([]byte(raw))
	return prefix + hex.EncodeToString(h[:8])
}

func strixScanDigest(targetDigest, mode, scope, diffBase string, skills []string, resume string) string {
	cleanSkills := make([]string, 0, len(skills))
	for _, skill := range skills {
		skill = strings.ToLower(strings.TrimSpace(skill))
		if skill != "" {
			cleanSkills = append(cleanSkills, skill)
		}
	}
	sort.Strings(cleanSkills)
	h := sha256.Sum256([]byte(strings.Join([]string{
		targetDigest, mode, scope, diffBase, strings.Join(cleanSkills, ","), resume,
	}, "\x00")))
	return hex.EncodeToString(h[:])
}

func strixTargetHost(target string) (string, bool) {
	t := strings.TrimSpace(target)
	if t == "" || strings.HasPrefix(t, ".") || strings.HasPrefix(t, "/") || strings.HasPrefix(t, "~") {
		return "", false // local path/repo target, handled by runner workspace
	}
	if u, err := url.Parse(t); err == nil && u.Host != "" {
		return u.Hostname(), true
	}
	// Bare host/domain/IP (optional port/path). Repositories without a scheme are
	// intentionally not treated as network hosts.
	host := t
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	if host == "" || strings.Contains(host, " ") || strings.Contains(host, "@") && !strings.Contains(host, ".") {
		return "", false
	}
	if strings.Contains(host, ":") {
		if h, _, err := splitHostPortLoose(host); err == nil {
			host = h
		}
	}
	if host == "" {
		return "", false
	}
	return host, true
}

func splitHostPortLoose(v string) (string, string, error) {
	if strings.HasPrefix(v, "[") {
		if i := strings.Index(v, "]"); i > 0 {
			host := strings.Trim(v[:i+1], "[]")
			port := strings.TrimPrefix(v[i+1:], ":")
			return host, port, nil
		}
	}
	if i := strings.LastIndex(v, ":"); i > 0 && strings.Count(v, ":") == 1 {
		return v[:i], v[i+1:], nil
	}
	return v, "", nil
}

func (s *Server) strixCheckTarget(ctx context.Context, t *Task, target string) error {
	host, ok := strixTargetHost(target)
	if !ok {
		return nil
	}
	id, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("invalid task id")
	}
	allowed, reason, err := s.m.pg.TaskScopeAllowsHost(ctx, id, host)
	if err != nil {
		return fmt.Errorf("授权范围校验失败: %w", err)
	}
	if !allowed {
		return fmt.Errorf("目标 %s 不在当前任务授权范围: %s", target, reason)
	}
	return nil
}

func strixTerminalStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "done", "completed", "failed", "cancelled", "canceled", "stopped":
		return true
	default:
		return false
	}
}

func (s *Server) strixAuthorizeScan(token *db.APIToken, scan *db.StrixScan) (*Task, actool.Result) {
	if scan == nil {
		return nil, actool.Errorf("strix run not found")
	}
	t, ok := s.mcpLookupTask(token, strconv.FormatInt(scan.TaskID, 10))
	if !ok {
		return nil, actool.Errorf("strix run not found")
	}
	return t, actool.Result{}
}

func runnerStatus(result map[string]any) string {
	if v, ok := result["status"].(string); ok && v != "" {
		return strings.ToLower(v)
	}
	if job, ok := result["job"].(map[string]any); ok {
		if v, ok := job["status"].(string); ok {
			return strings.ToLower(v)
		}
	}
	return ""
}

func (s *Server) strixUpdateScanStatus(ctx context.Context, scan *db.StrixScan, runner map[string]any) {
	if scan == nil {
		return
	}
	status := runnerStatus(runner)
	if status == "" {
		return
	}
	errMsg := ""
	if e, ok := runner["error"].(string); ok {
		errMsg = e
	}
	_ = s.m.pg.UpdateStrixScanStatus(scan.RunID, status, errMsg)
	if strixTerminalStatus(status) && scan.LockKey != "" {
		_ = s.m.pg.ReleaseStrixLock(ctx, scan.LockKey, scan.RunID)
	}
}

func (s *Server) mcpStrixScan(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	t, failure := s.mcpTask(token, in)
	if t == nil {
		return failure, nil
	}
	var a strixScanRequest
	if err := json.Unmarshal(in, &a); err != nil {
		return actool.Errorf("参数无效: " + err.Error()), nil
	}
	if len(a.Targets) == 0 && a.Target != "" {
		a.Targets = []string{a.Target}
	}
	if a.ScanMode == "" {
		a.ScanMode = a.Mode
	}
	if a.ScanMode == "" {
		a.ScanMode = "quick"
	}
	policy, err := s.m.pg.GetStrixPolicy(a.ScanMode)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	if !policy.Enabled {
		return actool.Errorf(fmt.Sprintf("Strix 模式 %s 已禁用", a.ScanMode)), nil
	}
	if a.Resume == "" && len(a.Targets) == 0 {
		return actool.Errorf("targets 为必填（除非使用 resume）"), nil
	}
	if a.Resume != "" && len(a.Targets) > 0 {
		return actool.Errorf("resume 不能与 targets 同时使用"), nil
	}
	scopeMode := strings.TrimSpace(a.ScopeMode)
	if scopeMode == "" {
		scopeMode = "auto"
	}
	switch scopeMode {
	case "auto", "diff", "full":
	default:
		return actool.Errorf("scope_mode 只能是 auto/diff/full"), nil
	}
	for _, target := range a.Targets {
		if err := s.strixCheckTarget(ctx, t, target); err != nil {
			return actool.Errorf(err.Error()), nil
		}
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	lockDigest := strixTargetDigest(a.Targets)
	if lockDigest == "" {
		lockDigest = strixStableID("resume:", a.Resume)
	}
	lockKey := "strix:" + lockDigest
	targetDigest := strixScanDigest(lockDigest, policy.ScanMode, scopeMode, a.DiffBase, a.Skills, a.Resume)
	if !a.Force {
		reused, err := s.m.pg.FindReusableStrixScan(taskID, targetDigest, a.ScanMode, policy.ReuseHours)
		if err != nil {
			return actool.Errorf("查询复用结果失败: " + err.Error()), nil
		}
		if reused != nil {
			return jsonResult(map[string]any{
				"run_id": reused.RunID, "reused": true, "status": reused.Status,
				"mode": reused.Mode, "target_digest": targetDigest, "reuse_hours": policy.ReuseHours,
				"message": "命中 6h 复用窗口，未启动新扫描；可用 force=true 强制重扫",
			})
		}
		today, err := s.m.pg.StrixScansToday(taskID)
		if err != nil {
			return actool.Errorf("查询每日扫描额度失败: " + err.Error()), nil
		}
		if policy.MaxScansPerDay > 0 && today >= policy.MaxScansPerDay {
			return actool.Errorf(fmt.Sprintf("任务今日 Strix 扫描次数已达上限 %d；可用 force=true 跳过限额", policy.MaxScansPerDay)), nil
		}
	}
	remaining, bounded, err := s.taskBudgetRemaining(taskID)
	if err != nil {
		return actool.Errorf("读取任务预算失败: " + err.Error()), nil
	}
	if bounded && remaining <= 0 {
		s.pauseTaskForBudget(t.ID, "Strix 任务预算已用尽")
		return actool.Errorf("任务 USD 预算已用尽，Strix 扫描已阻止"), nil
	}
	acquired, err := s.m.pg.AcquireStrixLock(ctx, lockKey, "", taskID, 4*time.Hour)
	if err != nil {
		return actool.Errorf("获取扫描锁失败: " + err.Error()), nil
	}
	if !acquired {
		return actool.Errorf("目标正在被另一个 Strix 扫描占用，请稍后重试"), nil
	}
	intentID, _ := strconv.ParseInt(mcpIDString(a.IntentID), 10, 64)
	maxTurns := policy.MaxTurns
	if a.MaxTurns != nil && *a.MaxTurns > 0 {
		maxTurns = *a.MaxTurns
	}
	maxBudget := policy.MaxBudgetUSD
	if a.MaxBudgetUSD != nil && *a.MaxBudgetUSD > 0 {
		maxBudget = *a.MaxBudgetUSD
	}
	if bounded && (maxBudget <= 0 || remaining < maxBudget) {
		maxBudget = remaining
	}
	args := map[string]any{
		"task_id": t.ID, "intent_id": mcpIDString(a.IntentID), "agent_key": token.AgentKey,
		"targets": a.Targets, "scan_mode": policy.ScanMode, "scope_mode": scopeMode,
		"diff_base": a.DiffBase, "skills": a.Skills, "resume": a.Resume,
		"mcp_config": a.MCPConfig,
	}
	if maxTurns > 0 {
		args["max_turns"] = maxTurns
	}
	if maxBudget > 0 {
		args["max_budget_usd"] = maxBudget
	}
	runner, err := s.strixRunnerCall(ctx, "strix_scan", args)
	if err != nil {
		_ = s.m.pg.ReleaseStrixLock(ctx, lockKey, "")
		return actool.Errorf("启动 Strix 扫描失败: " + err.Error()), nil
	}
	runID, _ := runner["run_id"].(string)
	if runID == "" {
		_ = s.m.pg.ReleaseStrixLock(ctx, lockKey, "")
		return actool.Errorf("Strix runner 未返回 run_id"), nil
	}
	scan := db.StrixScan{
		RunID: runID, TaskID: taskID, TokenID: token.ID, AgentKey: token.AgentKey, IntentID: intentID,
		Mode: a.ScanMode, ScanMode: policy.ScanMode, ScopeMode: scopeMode, DiffBase: a.DiffBase,
		TargetDigest: targetDigest, TargetSummary: strings.Join(a.Targets, ", "), Targets: a.Targets,
		LockKey: lockKey, Status: "queued",
	}
	if err := s.m.pg.CreateStrixScan(scan); err != nil {
		_ = s.m.pg.ReleaseStrixLock(ctx, lockKey, runID)
		return actool.Errorf("登记 Strix run 失败: " + err.Error()), nil
	}
	_ = s.m.pg.SetStrixLockRunID(ctx, lockKey, runID)
	if err := s.m.pg.RecordStrixLedger(ctx, taskID, runID, a.ScanMode, a.Targets); err != nil {
		return actool.Errorf("登记扫描 ledger 失败: " + err.Error()), nil
	}
	return jsonResult(map[string]any{
		"run_id": runID, "reused": false, "status": "queued", "mode": a.ScanMode,
		"target_digest": targetDigest, "max_turns": maxTurns, "max_budget_usd": maxBudget,
	})
}

func (s *Server) mcpStrixStatus(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(in, &a); err != nil || strings.TrimSpace(a.RunID) == "" {
		return actool.Errorf("run_id 为必填"), nil
	}
	scan, err := s.m.pg.GetStrixScan(a.RunID)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	if scan == nil {
		return actool.Errorf("strix run not found"), nil
	}
	if _, failure := s.strixAuthorizeScan(token, scan); failure.IsError {
		return failure, nil
	}
	runner, err := s.strixRunnerCall(ctx, "strix_status", map[string]any{"run_id": a.RunID})
	if err != nil {
		return actool.Errorf("查询 Strix runner 失败: " + err.Error()), nil
	}
	s.strixUpdateScanStatus(ctx, scan, runner)
	scan.RunJSON, scan.CoverageJSON = nil, nil
	return jsonResult(map[string]any{"run": scan, "runner": runner})
}

func (s *Server) mcpStrixPull(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(in, &a); err != nil || strings.TrimSpace(a.RunID) == "" {
		return actool.Errorf("run_id 为必填"), nil
	}
	scan, err := s.m.pg.GetStrixScan(a.RunID)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	if scan == nil {
		return actool.Errorf("strix run not found"), nil
	}
	if _, failure := s.strixAuthorizeScan(token, scan); failure.IsError {
		return failure, nil
	}
	runner, err := s.strixRunnerCall(ctx, "strix_pull", map[string]any{"run_id": a.RunID})
	if err != nil {
		return actool.Errorf("拉取 Strix 产物失败: " + err.Error()), nil
	}
	rawArtifacts, _ := runner["artifacts"].(map[string]any)
	if len(rawArtifacts) == 0 {
		return actool.Errorf("Strix runner 未返回产物"), nil
	}
	files := map[string][]byte{}
	for name, v := range rawArtifacts {
		if s, ok := v.(string); ok {
			files[name] = []byte(s)
		}
	}
	artifacts, err := strix.LoadArtifactsFromMap(files)
	if err != nil {
		return actool.Errorf("Strix 产物校验失败: " + err.Error()), nil
	}
	if expected, ok := runner["artifact_hash"].(string); ok && expected != "" && expected != artifacts.ArtifactHash {
		return actool.Errorf("Strix 产物哈希不匹配"), nil
	}
	if hashes, ok := runner["hashes"].(map[string]any); ok {
		for name, v := range hashes {
			want, _ := v.(string)
			if want != "" && artifacts.Hashes[name] != want {
				return actool.Errorf("Strix 产物哈希不匹配: " + name), nil
			}
		}
	}
	imported, err := s.m.pg.ImportStrixArtifacts(ctx, scan.TaskID, scan.RunID, artifacts)
	if err != nil {
		return actool.Errorf("导入 Strix 产物失败: " + err.Error()), nil
	}
	if strixTerminalStatus(imported.Status) && scan.LockKey != "" {
		_ = s.m.pg.ReleaseStrixLock(ctx, scan.LockKey, scan.RunID)
	}
	return jsonResult(map[string]any{"run_id": scan.RunID, "import": imported})
}

func (s *Server) mcpStrixCancel(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(in, &a); err != nil || strings.TrimSpace(a.RunID) == "" {
		return actool.Errorf("run_id 为必填"), nil
	}
	scan, err := s.m.pg.GetStrixScan(a.RunID)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	if scan == nil {
		return actool.Errorf("strix run not found"), nil
	}
	if _, failure := s.strixAuthorizeScan(token, scan); failure.IsError {
		return failure, nil
	}
	runner, err := s.strixRunnerCall(ctx, "strix_cancel", map[string]any{"run_id": a.RunID})
	if err != nil {
		return actool.Errorf("取消 Strix 扫描失败: " + err.Error()), nil
	}
	s.strixUpdateScanStatus(ctx, scan, runner)
	if scan.LockKey != "" && strixTerminalStatus(runnerStatus(runner)) {
		_ = s.m.pg.ReleaseStrixLock(ctx, scan.LockKey, scan.RunID)
	}
	return jsonResult(map[string]any{"run_id": a.RunID, "runner": runner})
}

func (s *Server) mcpStrixRuns(_ context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		TaskID json.RawMessage `json:"task_id"`
		Limit  int             `json:"limit"`
	}
	_ = json.Unmarshal(in, &a)
	raw := strings.TrimSpace(mcpIDString(a.TaskID))
	if raw == "" && token != nil && token.TaskID > 0 {
		raw = strconv.FormatInt(token.TaskID, 10)
	}
	if raw == "" {
		return actool.Errorf("task_id 为必填"), nil
	}
	if _, ok := s.mcpLookupTask(token, raw); !ok {
		return actool.Errorf("task 不存在: " + raw), nil
	}
	taskID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return actool.Errorf("task_id 无效"), nil
	}
	scans, err := s.m.pg.ListStrixScans(taskID, a.Limit)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	for _, scan := range scans {
		scan.RunJSON, scan.CoverageJSON = nil, nil
	}
	return jsonResult(map[string]any{"runs": scans})
}

// strixToolSchemas returns the MCP schemas for the Strix integration.
func strixToolSchemas() map[string]map[string]any {
	return map[string]map[string]any{
		"strix_scan": objSchema(map[string]any{
			"task_id":        strParam("任务 id"),
			"targets":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "目标列表（URL/域名/IP/本地目录/仓库）"},
			"target":         strParam("兼容参数：单个目标"),
			"scan_mode":      map[string]any{"type": "string", "enum": []string{"quick", "standard", "deep"}, "description": "扫描档位，默认 quick"},
			"scope_mode":     map[string]any{"type": "string", "enum": []string{"auto", "diff", "full"}, "description": "源码范围模式"},
			"diff_base":      strParam("diff 模式的比较基线"),
			"skills":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "预加载的 Strix 技能"},
			"resume":         strParam("续跑 run 名（不能与 targets 同用）"),
			"max_budget_usd": map[string]any{"type": "number", "description": "本次 LLM 预算上限（USD）"},
			"max_turns":      map[string]any{"type": "integer", "minimum": 1, "description": "每个 agent 的最大回合数"},
			"mcp_config":     strParam("受信任的 MCP 配置文件路径"),
			"force":          map[string]any{"type": "boolean", "description": "跳过 6h 复用/日限并强制启动"},
			"intent_id":      strParam("可选：关联的意图 id"),
		}, "task_id"),
		"strix_status": objSchema(map[string]any{"run_id": strParam("Strix run id")}, "run_id"),
		"strix_pull":   objSchema(map[string]any{"run_id": strParam("Strix run id")}, "run_id"),
		"strix_cancel": objSchema(map[string]any{"run_id": strParam("Strix run id")}, "run_id"),
		"strix_runs": objSchema(map[string]any{
			"task_id": strParam("可选：任务 id；任务作用域令牌可省略"),
			"limit":   intParam("返回条数，默认 50"),
		}),
	}
}
