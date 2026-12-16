package server

import (
	"encoding/json"

	"github.com/Autumn-27/artex/agent"
	actool "github.com/Autumn-27/norma/tool"
)

// mcpDelegateSchema exposes a native domain tool schema to the MCP gateway with
// the task_id routing field prepended. The handler tool still receives the
// inner arguments unchanged (delegateToTask removes task_id).
func mcpDelegateSchema(tool actool.CoreTool) map[string]any {
	inner := tool.InputSchema()
	out := map[string]any{"type": "object", "properties": map[string]any{}}
	props, _ := out["properties"].(map[string]any)
	if ip, ok := inner["properties"].(map[string]any); ok {
		for k, v := range ip {
			props[k] = v
		}
	}
	if req, ok := inner["required"].([]any); ok {
		out["required"] = append([]any{"task_id"}, req...)
	} else {
		out["required"] = []any{"task_id"}
	}
	props["task_id"] = strParam("任务 id")
	return out
}

// The schemas below construct a task-less ToolSet only to read InputSchema();
// handlers are never called on it.
func (s *Server) toolSetRecordFactSchema() actool.CoreTool {
	return agent.NewToolSet(nil, "").RecordFactTool()
}
func (s *Server) toolSetReportFindingSchema() actool.CoreTool {
	return agent.NewToolSet(nil, "").AddFindingTool()
}
func (s *Server) toolSetListFactsSchema() actool.CoreTool {
	return agent.NewToolSet(nil, "").ListFactsTool()
}
func (s *Server) toolSetInsertAssetsSchema() actool.CoreTool {
	return agent.NewToolSet(nil, "").InsertAssetsTool()
}

var _ = json.Marshal
