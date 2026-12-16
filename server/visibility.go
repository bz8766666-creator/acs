package server

import (
	"sort"
	"strconv"

	"github.com/Autumn-27/artex/db"
)

// mcpVisibilityPayload returns the legacy server-level list and explicit
// per-tool rules for an agent. The frontend may render both; older clients can
// ignore mcp_tools and continue using the server-level list.
func mcpVisibilityPayload(pg *db.DB, agentID int64) ([]int64, map[string]map[string]bool) {
	vis, err := pg.AgentMCPVisibility(agentID)
	if err != nil {
		return []int64{}, map[string]map[string]bool{}
	}
	mcp := make([]int64, 0)
	tools := map[string]map[string]bool{}
	for id, v := range vis {
		if v.Server {
			mcp = append(mcp, id)
		}
		if v.HasTools {
			copyRules := make(map[string]bool, len(v.Tools))
			for name, allowed := range v.Tools {
				copyRules[name] = allowed
			}
			tools[strconv.FormatInt(id, 10)] = copyRules
		}
	}
	sort.Slice(mcp, func(i, j int) bool { return mcp[i] < mcp[j] })
	return mcp, tools
}
