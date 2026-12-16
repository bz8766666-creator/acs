package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/agentruntime"
	actool "github.com/Autumn-27/norma/tool"
)

// mcpExtraTools extends the platform tool whitelist with the T1.6 gateway tools.
func (s *Server) mcpGatewayTools() []mcpTool {
	return s.mcpGatewayToolList()
}

func (s *Server) mcpTools() []mcpTool {
	return append(s.mcpBaseTools(), s.mcpGatewayTools()...)
}

// mcpToolAllowed applies token scope + per-agent tool_policy to a gateway tool.
// The public API token has no agent binding; run tokens carry agent_key, so the
// same visibility decisions used by native agents apply to the CLI tool list.
func (s *Server) mcpToolAllowed(token *db.APIToken, tool mcpTool) bool {
	if token == nil || !token.HasScope(tool.Scope) {
		return false
	}
	if token.TaskID > 0 && tool.Name == "spawn_task" {
		return false // task-scoped tokens cannot create other tasks
	}
	if token.Kind == db.APITokenKindAgentRun && token.TaskID <= 0 {
		return false
	}
	if token.AgentKey == "" || s == nil || s.m == nil || s.m.pg == nil {
		return true
	}
	a, err := s.m.pg.GetAgentByKey(token.AgentKey)
	if err != nil || a == nil {
		return false
	}
	policy, err := agentruntime.ParseToolPolicy([]byte(a.ToolPolicy))
	if err != nil {
		return false
	}
	return policy.Allows(tool.Name) || policy.Allows("mcp__artex__"+tool.Name)
}

// mcpReceiptStore is implemented by *db.DB. The optional interface keeps the
// existing in-memory MCP test store working without growing mcpStore.
type mcpReceiptStore interface {
	CreateIntegrationRun(db.IntegrationRun) (int64, error)
	UpdateIntegrationRun(id int64, state, result string, isError bool, errMsg string) error
	GetIntegrationRun(id int64) (*db.IntegrationRun, error)
	ListIntegrationRuns(tokenID int64, limit int) ([]db.IntegrationRun, error)
}

func (s *Server) mcpReceipts() mcpReceiptStore {
	if s != nil && s.m != nil && s.m.pg != nil {
		return s.m.pg
	}
	if s != nil {
		if rs, ok := s.mcpStoreOverride.(mcpReceiptStore); ok {
			return rs
		}
	}
	return nil
}

func (s *Server) mcpAuditEntry(token *db.APIToken, tool string, args json.RawMessage, result actool.Result, remote string, d time.Duration) db.MCPAuditEntry {
	e := db.MCPAuditEntry{
		TokenID: token.ID, TokenName: token.Name, Tool: tool,
		Args: truncateRunes(compactJSON(args), mcpAuditArgsMax), OK: !result.IsError,
		Result: truncateRunes(result.Flatten(), mcpAuditResMax), RemoteAddr: remote,
		DurationMS: d.Milliseconds(), AgentKey: token.AgentKey, RunID: token.RunID,
	}
	if token.TaskID > 0 {
		e.TaskID = token.TaskID
	} else if id := mcpArgTaskID(args); id > 0 {
		e.TaskID = id
	}
	return e
}

func mcpArgTaskID(args json.RawMessage) int64 {
	var head struct {
		TaskID json.RawMessage `json:"task_id"`
	}
	if json.Unmarshal(args, &head) != nil {
		return 0
	}
	id, err := strconv.ParseInt(strings.TrimSpace(mcpIDString(head.TaskID)), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// serveMCPAsyncTool starts one async tool execution and returns a receipt
// immediately. Completion is persisted in integration_runs and polled through
// get_receipt/watch_receipt, so the MCP HTTP request is never held for the job.
func (s *Server) serveMCPAsyncTool(w http.ResponseWriter, store mcpStore, token *db.APIToken, rpc mcpRPCRequest, tool mcpTool, args json.RawMessage, remote string, started time.Time) {
	receipts := s.mcpReceipts()
	if receipts == nil {
		res := actool.Errorf("异步收据存储不可用")
		_ = store.InsertMCPAudit(s.mcpAuditEntry(token, tool.Name, args, res, remote, time.Since(started)))
		writeMCPResult(w, rpc.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": res.Flatten()}},
			"isError": true,
		})
		return
	}
	taskID := token.TaskID
	if taskID == 0 {
		taskID = mcpArgTaskID(args)
	}
	id, err := receipts.CreateIntegrationRun(db.IntegrationRun{
		Kind: "mcp_tool", Tool: tool.Name, TokenID: token.ID, TokenName: token.Name,
		AgentKey: token.AgentKey, RunID: token.RunID, TaskID: taskID, State: "running", Args: args,
	})
	if err != nil {
		res := actool.Errorf("创建异步收据失败: " + err.Error())
		_ = store.InsertMCPAudit(s.mcpAuditEntry(token, tool.Name, args, res, remote, time.Since(started)))
		writeMCPResult(w, rpc.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": res.Flatten()}},
			"isError": true,
		})
		return
	}
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[mcp-server] async tool %s panic: %v", tool.Name, rec)
				_ = receipts.UpdateIntegrationRun(id, "failed", "", true, "工具执行出错")
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), mcpAsyncTimeout)
		defer cancel()
		res := s.runMCPTool(ctx, &tool, token, args)
		state := "done"
		errMsg := ""
		if res.IsError {
			state = "failed"
			errMsg = res.Flatten()
		}
		if err := receipts.UpdateIntegrationRun(id, state, res.Flatten(), res.IsError, errMsg); err != nil {
			log.Printf("[mcp-server] update receipt %d failed: %v", id, err)
		}
	}()
	payload := map[string]any{
		"receipt_id": id, "state": "running", "tool": tool.Name,
		"message": "任务已异步启动；用 get_receipt 轮询，或用 watch_receipt 等待完成",
	}
	text, _ := json.Marshal(payload)
	res := actool.Text(string(text))
	_ = store.InsertMCPAudit(s.mcpAuditEntry(token, tool.Name, args, res, remote, time.Since(started)))
	writeMCPResult(w, rpc.ID, map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(text)}},
		"isError": false,
	})
}
