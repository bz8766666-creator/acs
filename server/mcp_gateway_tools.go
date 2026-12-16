package server

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
)

// mcpGatewayToolList is the T1.6 extension of the platform MCP surface. Tools
// that need a task check token task visibility first (cross-task tokens are
// rejected) and then reuse the same ToolSet/orchestration implementation as
// native agents, so permissions/behavior do not drift.
func (s *Server) mcpGatewayToolList() []mcpTool {
	return []mcpTool{
		{
			Name: "list_task_assets", Scope: db.APIScopeRead,
			Description: "查询指定任务的资产库（与原生 list_assets 同源）：按 DSL/id/ids 查询，默认只返回该任务及关联任务可见资产。" + mcpUntrustedNote,
			Schema: objSchema(map[string]any{
				"task_id": strParam("任务 id"),
				"dsl":     strParam("DSL 查询表达式；未传 id/ids 时必填"),
				"type":    strParam("可选：资产类型过滤"),
				"id":      intParam("可选：单个资产 id"),
				"ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：多个资产 id"},
				"limit":   intParam("返回上限，默认 10"),
				"offset":  intParam("分页偏移，默认 0"),
			}, "task_id"),
			Run: func(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
				return s.mcpDelegateArgs(ctx, token, in, (*agent.ToolSet).ListAssetsTool)
			},
		},
		{
			Name: "add_task_intent", Scope: db.APIScopeTaskControl,
			Description: "给指定任务直接下发探索意图(intent)写入 frontier；与原生 add_task_intent 同源，并会自动恢复已完成/暂停任务。" + mcpUntrustedNote,
			Schema: objSchema(map[string]any{
				"task_id":    strParam("任务 id"),
				"summary":    strParam("探索方向摘要（单条或 intents 数组）"),
				"intents":    map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "多条意图数组；元素字段同 summary/asset_ids/parent_ids/priority"},
				"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
				"parent_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
				"priority":   intParam("优先级 0-10"),
			}, "task_id"),
			Run: func(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
				return s.mcpDelegateArgs(ctx, token, in, func(ts *agent.ToolSet) actool.CoreTool { return s.toolAddTaskIntent() })
			},
		},
		{
			Name: "set_task_goals", Scope: db.APIScopeTaskControl,
			Description: "给指定任务新增最终目标(goal)；与原生 set_task_goals 同源，并会自动恢复已完成/暂停任务。" + mcpUntrustedNote,
			Schema: objSchema(map[string]any{
				"task_id":   strParam("任务 id"),
				"text":      strParam("单个目标文本"),
				"vulnclass": strParam("可选：漏洞类"),
				"goals":     map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "多条目标数组；元素字段 text/vulnclass"},
			}, "task_id"),
			Run: func(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
				return s.mcpDelegateArgs(ctx, token, in, func(ts *agent.ToolSet) actool.CoreTool { return s.toolSetTaskGoals() })
			},
		},
		{
			Name: "steer_task", Scope: db.APIScopeTaskControl,
			Description: "给指定任务中正在运行的意图(work)注入纠偏消息；worker 会在下一步动作前收到。",
			Schema: objSchema(map[string]any{
				"task_id":   strParam("任务 id"),
				"intent_id": intParam("运行中的意图 id"),
				"message":   strParam("纠偏指令"),
			}, "task_id", "intent_id", "message"),
			Run: s.mcpSteerTask,
		},
		{
			Name: "get_receipt", Scope: db.APIScopeRead,
			Description: "读取异步工具调用收据（report id 为调用返回的 receipt_id）。",
			Schema:      objSchema(map[string]any{"receipt_id": intParam("收据 id")}, "receipt_id"),
			Run:         s.mcpGetReceipt,
		},
		{
			Name: "watch_receipt", Scope: db.APIScopeRead,
			Description: "等待异步工具收据完成（默认最多 60 秒，可用 timeout_seconds 调整至 300 秒）；超时返回当前运行状态，可继续轮询 get_receipt。",
			Schema: objSchema(map[string]any{
				"receipt_id":      intParam("收据 id"),
				"timeout_seconds": intParam("最长等待秒数，默认 60，最大 300"),
			}, "receipt_id"),
			Run: s.mcpWatchReceipt,
		},
		{
			Name: "list_receipts", Scope: db.APIScopeRead,
			Description: "列出当前令牌的最近异步收据，最新在前。",
			Schema:      objSchema(map[string]any{"limit": intParam("返回条数，默认 50")}),
			Run:         s.mcpListReceipts,
		},
		{
			Name: "list_skills", Scope: db.APIScopeRead,
			Description: "列出当前 agent 可见的 Skill（名称、描述、声明解锁的 MCP server）。仅 agent_run token 可用。",
			Schema:      objSchema(map[string]any{}),
			Run:         s.mcpListSkills,
		},
		{
			Name: "load_skill", Scope: db.APIScopeRead,
			Description: "加载当前 agent 可见的 Skill 正文（instructions）。仅 agent_run token 可用。",
			Schema:      objSchema(map[string]any{"name": strParam("Skill 名称")}, "name"),
			Run:         s.mcpLoadSkill,
		},
		{
			Name: "probe", Scope: db.APIScopeRead, Async: true,
			Description: "异步探测 ARTEX 出口代理链路（代理/证书/目标公共探测地址），返回 receipt_id，用 get_receipt/watch_receipt 读取结果。",
			Schema:      objSchema(map[string]any{}),
			Run:         s.mcpProbe,
		},
		{
			Name: "record_fact", Scope: db.APIScopeTaskControl,
			Description: "给指定任务写入探索事实/结论（与原生 record_fact 同源，需传 intent_id；支持单条或 facts 批量）。" + mcpUntrustedNote,
			Schema:      mcpDelegateSchema(s.toolSetRecordFactSchema()),
			Run: func(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
				return s.mcpDelegateArgs(ctx, token, in, (*agent.ToolSet).RecordFactTool)
			},
		},
		{
			Name: "add_task_finding", Scope: db.APIScopeTaskControl,
			Description: "给指定任务上报确认漏洞（与原生 report_finding 同源；候选/线索请用 record_fact 或 Strix 候选）。" + mcpUntrustedNote,
			Schema:      mcpDelegateSchema(s.toolSetReportFindingSchema()),
			Run: func(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
				return s.mcpDelegateArgs(ctx, token, in, (*agent.ToolSet).AddFindingTool)
			},
		},
		{
			Name: "list_facts", Scope: db.APIScopeRead,
			Description: "分页列出指定任务的探索事实/结论（与原生 list_facts 同源）。" + mcpUntrustedNote,
			Schema:      mcpDelegateSchema(s.toolSetListFactsSchema()),
			Run: func(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
				return s.mcpDelegateArgs(ctx, token, in, (*agent.ToolSet).ListFactsTool)
			},
		},
		{
			Name: "insert_assets", Scope: db.APIScopeTaskControl,
			Description: "登记资产到资产库（与原生 insert_assets 同源，支持批量）。" + mcpUntrustedNote,
			Schema:      mcpDelegateSchema(s.toolSetInsertAssetsSchema()),
			Run: func(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
				return s.mcpDelegateArgs(ctx, token, in, (*agent.ToolSet).InsertAssetsTool)
			},
		},
		{
			Name: "strix_scan", Scope: db.APIScopeTaskControl,
			Description: "启动独立 Strix runner 的应用层扫描；返回 run_id。支持 quick/standard/deep，任务 scope 先校验；6h 内相同任务/目标/模式自动复用，日限与目标锁生效。",
			Schema:      strixToolSchemas()["strix_scan"],
			Run:         s.mcpStrixScan,
		},
		{
			Name: "strix_status", Scope: db.APIScopeRead,
			Description: "按 run_id 查询 Strix runner 状态；只返回当前令牌可见任务的 run。",
			Schema:      strixToolSchemas()["strix_status"],
			Run:         s.mcpStrixStatus,
		},
		{
			Name: "strix_pull", Scope: db.APIScopeRead,
			Description: "拉取并导入一个 Strix run 的 run.json/coverage.json/findings.sarif/vulnerabilities.json：候选 finding 写 pending、去重，记录 coverage 链接与成本。",
			Schema:      strixToolSchemas()["strix_pull"],
			Run:         s.mcpStrixPull,
		},
		{
			Name: "strix_cancel", Scope: db.APIScopeTaskControl,
			Description: "取消一个 Strix run，回收其 runner 作业与目标锁。",
			Schema:      strixToolSchemas()["strix_cancel"],
			Run:         s.mcpStrixCancel,
		},
		{
			Name: "strix_runs", Scope: db.APIScopeRead,
			Description: "列出指定任务最近的 Strix run（状态、模式、成本、artifact hash）。",
			Schema:      strixToolSchemas()["strix_runs"],
			Run:         s.mcpStrixRuns,
		},
	}
}

func (s *Server) mcpDelegateArgs(ctx context.Context, token *db.APIToken, in json.RawMessage, pick func(*agent.ToolSet) actool.CoreTool) (actool.Result, error) {
	t, failure := s.mcpTask(token, in)
	if t == nil {
		return failure, nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(in, &m) != nil || m == nil {
		m = map[string]json.RawMessage{}
	}
	if v, ok := m["task_id"]; ok {
		m["task_id"], _ = json.Marshal(mcpIDString(v))
	} else {
		m["task_id"], _ = json.Marshal(t.ID)
	}
	merged, _ := json.Marshal(m)
	return s.delegateToTask(ctx, merged, pick)
}

func (s *Server) mcpSteerTask(_ context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	t, failure := s.mcpTask(token, in)
	if t == nil {
		return failure, nil
	}
	var a struct {
		IntentID json.RawMessage `json:"intent_id"`
		Message  string          `json:"message"`
	}
	if err := json.Unmarshal(in, &a); err != nil {
		return actool.Errorf("参数无效: " + err.Error()), nil
	}
	id, err := strconv.ParseInt(strings.TrimSpace(mcpIDString(a.IntentID)), 10, 64)
	if err != nil || id <= 0 || strings.TrimSpace(a.Message) == "" {
		return actool.Errorf("intent_id 和 message 为必填"), nil
	}
	node, err := t.Store.GetNode(id)
	if err != nil || node == nil || node.Kind != db.KindIntent {
		return actool.Errorf("intent_id 必须是本任务的意图"), nil
	}
	if s.engine == nil {
		return actool.Errorf("引擎不可用，无法纠偏"), nil
	}
	if err := s.engine.SteerWork(id, a.Message); err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return jsonResult(map[string]any{"ok": true, "task_id": t.ID, "intent_id": id})
}

// issueAgentRunToken is the internal issuance path for short-lived, agent/task
// bound run tokens. It is intentionally not routed through the public admin API.
func (s *Server) issueAgentRunToken(agentKey string, taskID int64, runID string, scopes []string, ttl time.Duration) (*db.APIToken, string, error) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return nil, "", fmt.Errorf("令牌存储不可用")
	}
	return s.m.pg.CreateAgentRunToken(agentKey, taskID, runID, scopes, ttl)
}

func (s *Server) mcpReceiptForToken(token *db.APIToken, rawID string) (*db.IntegrationRun, error) {
	rs := s.mcpReceipts()
	if rs == nil {
		return nil, fmt.Errorf("异步收据存储不可用")
	}
	id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || id <= 0 {
		return nil, fmt.Errorf("receipt_id 无效")
	}
	r, err := rs.GetIntegrationRun(id)
	if err != nil {
		return nil, err
	}
	if r == nil || r.TokenID != token.ID || (r.TaskID > 0 && !token.AllowsTask(r.TaskID)) {
		return nil, fmt.Errorf("receipt 不存在")
	}
	return r, nil
}

func (s *Server) mcpGetReceipt(_ context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		ReceiptID json.RawMessage `json:"receipt_id"`
	}
	_ = json.Unmarshal(in, &a)
	r, err := s.mcpReceiptForToken(token, mcpIDString(a.ReceiptID))
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return jsonResult(r)
}

func (s *Server) mcpWatchReceipt(ctx context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		ReceiptID     json.RawMessage `json:"receipt_id"`
		TimeoutSecond int             `json:"timeout_seconds"`
	}
	_ = json.Unmarshal(in, &a)
	r, err := s.mcpReceiptForToken(token, mcpIDString(a.ReceiptID))
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	timeout := a.TimeoutSecond
	if timeout <= 0 {
		timeout = 60
	}
	if timeout > 300 {
		timeout = 300
	}
	deadline := time.NewTimer(time.Duration(timeout) * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for r.State == "running" {
		select {
		case <-ctx.Done():
			return actool.Errorf("watch 被取消"), nil
		case <-deadline.C:
			return jsonResult(map[string]any{"receipt": r, "timed_out": true})
		case <-ticker.C:
			r, err = s.mcpReceiptForToken(token, mcpIDString(a.ReceiptID))
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
		}
	}
	return jsonResult(r)
}

func (s *Server) mcpListReceipts(_ context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		Limit int `json:"limit"`
	}
	_ = json.Unmarshal(in, &a)
	rs := s.mcpReceipts()
	if rs == nil {
		return actool.Errorf("异步收据存储不可用"), nil
	}
	runs, err := rs.ListIntegrationRuns(token.ID, a.Limit)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return jsonResult(map[string]any{"receipts": runs})
}

func (s *Server) mcpAgentVisibleSkills(token *db.APIToken) (*db.Agent, map[string]skill.Skill, error) {
	if token == nil || strings.TrimSpace(token.AgentKey) == "" {
		return nil, nil, fmt.Errorf("该工具需要绑定 agent 的 run token")
	}
	if s.m == nil || s.m.pg == nil {
		return nil, nil, fmt.Errorf("技能服务不可用")
	}
	a, err := s.m.pg.GetAgentByKey(token.AgentKey)
	if err != nil || a == nil {
		return nil, nil, fmt.Errorf("agent 不存在")
	}
	names, err := s.m.pg.AgentSkillNames(a.ID)
	if err != nil {
		return nil, nil, err
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	reg, err := skill.LoadDir(s.skillDir)
	if err != nil {
		return nil, nil, fmt.Errorf("skill 目录不可用")
	}
	out := map[string]skill.Skill{}
	for _, sk := range reg.List() {
		if sk.Dir != "" && want[filepath.Base(sk.Dir)] {
			out[filepath.Base(sk.Dir)] = sk
		}
	}
	return a, out, nil
}

func (s *Server) mcpListSkills(_ context.Context, token *db.APIToken, _ json.RawMessage) (actool.Result, error) {
	_, skills, err := s.mcpAgentVisibleSkills(token)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	type row struct {
		Name        string   `json:"name"`
		Description string   `json:"description,omitempty"`
		MCPs        []string `json:"mcps,omitempty"`
	}
	out := make([]row, 0, len(skills))
	for name, sk := range skills {
		out = append(out, row{Name: name, Description: sk.Description, MCPs: sk.MCPs})
	}
	return jsonResult(map[string]any{"skills": out})
}

func (s *Server) mcpLoadSkill(_ context.Context, token *db.APIToken, in json.RawMessage) (actool.Result, error) {
	var a struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(in, &a)
	name := strings.TrimSpace(a.Name)
	if name == "" {
		return actool.Errorf("name 为必填"), nil
	}
	_, skills, err := s.mcpAgentVisibleSkills(token)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	sk, ok := skills[name]
	if !ok {
		// The skill may be referenced by display name rather than directory.
		for _, cand := range skills {
			if cand.Name == name {
				sk, ok = cand, true
				break
			}
		}
	}
	if !ok {
		return actool.Errorf("skill 不存在或当前 agent 不可见: " + name), nil
	}
	return jsonResult(map[string]any{
		"name": name, "description": sk.Description, "instructions": sk.Instructions, "mcps": sk.MCPs,
	})
}

func (s *Server) mcpProbe(ctx context.Context, token *db.APIToken, _ json.RawMessage) (actool.Result, error) {
	if s.m == nil {
		return actool.Errorf("出口探测不可用"), nil
	}
	res := s.runProxyProbe(ctx, s.m.GlobalProxy(), "", s.m.egressProbes(), 10*time.Second)
	return jsonResult(res)
}
