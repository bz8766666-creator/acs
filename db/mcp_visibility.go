package db

import (
	"sort"
	"strings"
)

// MCPVisibility describes one agent's explicit visibility rows for one MCP
// server. Server=true is the legacy server-level allow-all row. Tools maps
// explicit per-tool decisions (true allow, false deny); a per-tool deny wins
// over the server-level allow. HasRows records that an explicit row exists even
// if all rows are disabled, so an explicit deny is not bypassed by skill gating.
type MCPVisibility struct {
	Server   bool
	Tools    map[string]bool
	HasRows  bool
	HasTools bool
}

// HasAllowedTool reports whether any explicit row grants access to this server.
func (v MCPVisibility) HasAllowedTool() bool {
	if v.Server {
		return true
	}
	for _, allowed := range v.Tools {
		if allowed {
			return true
		}
	}
	return false
}

// AgentMCPVisibility returns all visibility rows (enabled and disabled) for an
// agent, keyed by MCP server id.
func (d *DB) AgentMCPVisibility(agentID int64) (map[int64]MCPVisibility, error) {
	rows, err := d.Query(`SELECT resource_id, mcp_tool_name, enabled FROM agent_visibility WHERE agent_id=$1 AND resource_kind='mcp'`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]MCPVisibility{}
	for rows.Next() {
		var id int64
		var tool string
		var enabled bool
		if err := rows.Scan(&id, &tool, &enabled); err != nil {
			return nil, err
		}
		v := out[id]
		if v.Tools == nil {
			v.Tools = map[string]bool{}
		}
		v.HasRows = true
		if tool == "" {
			v.Server = enabled
		} else {
			v.Tools[tool] = enabled
			v.HasTools = true
		}
		out[id] = v
	}
	return out, rows.Err()
}

// SetAgentMCPVisibility replaces the server-level rows for an agent and, when
// replaceTools is true, replaces all per-tool rows with toolRules. A nil
// toolRules map with replaceTools=true clears all per-tool rules.
func (d *DB) SetAgentMCPVisibility(agentID int64, serverIDs []int64, toolRules map[int64]map[string]bool, replaceTools bool) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`DELETE FROM agent_visibility WHERE agent_id=$1 AND resource_kind='mcp' AND mcp_tool_name=''`, agentID); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for _, id := range serverIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		if _, err := tx.Exec(`INSERT INTO agent_visibility(agent_id,resource_kind,resource_id,mcp_tool_name,enabled) VALUES ($1,'mcp',$2,'',true)
ON CONFLICT (agent_id,resource_kind,resource_id,mcp_tool_name) DO UPDATE SET enabled=true`, agentID, id); err != nil {
			return err
		}
	}
	if replaceTools {
		if _, err := tx.Exec(`DELETE FROM agent_visibility WHERE agent_id=$1 AND resource_kind='mcp' AND mcp_tool_name <> ''`, agentID); err != nil {
			return err
		}
		ids := make([]int64, 0, len(toolRules))
		for id := range toolRules {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, id := range ids {
			if id <= 0 {
				continue
			}
			rules := toolRules[id]
			names := make([]string, 0, len(rules))
			for name := range rules {
				if strings.TrimSpace(name) != "" {
					names = append(names, name)
				}
			}
			sort.Strings(names)
			for _, name := range names {
				if _, err := tx.Exec(`INSERT INTO agent_visibility(agent_id,resource_kind,resource_id,mcp_tool_name,enabled) VALUES ($1,'mcp',$2,$3,$4)
ON CONFLICT (agent_id,resource_kind,resource_id,mcp_tool_name) DO UPDATE SET enabled=EXCLUDED.enabled`, agentID, id, name, rules[name]); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}
