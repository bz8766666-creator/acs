package server

import (
	"context"
	"io"
	"log"
	"path/filepath"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/skill"
	actool "github.com/Autumn-27/norma/tool"
)

// ResolvedAgentTools is the single resolved view of the extra tools an agent
// gets from skills/MCP/host-tool providers. Native agents consume it through
// agent.ToolAugment; the future MCP Gateway will consume the same resolver so
// visibility/filtering rules cannot drift between execution paths.
type ResolvedAgentTools struct {
	Extra    []actool.CoreTool
	Deferred agent.DeferredInfo
	Cleanup  func()
}

// ToolResolver owns the agent tool-visibility assembly: visible skills become
// the Skill meta-tool, visible MCP servers connect and expose only allowed
// tools, and host tools are appended for the DB tools table to filter.
type ToolResolver struct {
	pg             *db.DB
	skillDir       string
	defaultWorkDir string
	hostTools      func() ([]actool.CoreTool, map[string][]string)
}

func NewToolResolver(pg *db.DB, skillDir, defaultWorkDir string, hostTools func() ([]actool.CoreTool, map[string][]string)) *ToolResolver {
	return &ToolResolver{pg: pg, skillDir: skillDir, defaultWorkDir: defaultWorkDir, hostTools: hostTools}
}

// Resolve assembles the agent's visible tool additions. Errors connecting one
// MCP server are logged and skip that server (matching the pre-resolver
// behavior); DB/loading errors are returned.
func (r *ToolResolver) Resolve(ctx context.Context, agentKey string) (ResolvedAgentTools, error) {
	empty := ResolvedAgentTools{Cleanup: func() {}}
	if r == nil || r.pg == nil {
		return empty, nil
	}
	a, err := r.pg.GetAgentByKey(agentKey)
	if err != nil || a == nil {
		return empty, err
	}
	var extra []actool.CoreTool

	// --- skills: visible skills -> Skill meta-tool + mcps gating set. ---
	var reg *skill.Registry
	if names, _ := r.pg.AgentSkillNames(a.ID); len(names) > 0 {
		nameSet := make(map[string]bool, len(names))
		for _, n := range names {
			nameSet[n] = true
		}
		if allReg, err := skill.LoadDir(r.skillDir); err == nil && allReg != nil {
			reg = skill.NewRegistry()
			for _, s := range allReg.List() {
				if s.Dir != "" && nameSet[filepath.Base(s.Dir)] {
					reg.Add(s)
				}
			}
			if len(reg.List()) == 0 {
				reg = nil
			}
		}
	}
	gated := map[string]bool{}
	if reg != nil {
		for _, s := range reg.List() {
			for _, srv := range s.MCPs {
				gated[srv] = true
			}
		}
	}

	visibility, err := r.pg.AgentMCPVisibility(a.ID)
	if err != nil {
		return empty, err
	}

	var closers []io.Closer
	serverTools := map[string][]string{}
	var allNames, globalNames []string
	globalSet := map[string]bool{}
	{
		all, _ := r.pg.ListMCP()
		for _, m := range all {
			if !m.Enabled {
				continue
			}
			vis, hasVis := visibility[m.ID]
			directVisible := hasVis && vis.HasAllowedTool()
			skillGated := gated[m.Name]
			if !directVisible && !skillGated {
				continue
			}
			mcpWorkDir := agent.RunInfoFrom(ctx).WorkDir
			if mcpWorkDir == "" {
				mcpWorkDir = r.defaultWorkDir
			}
			cl, err := connectMCP(ctx, m, mcpWorkDir)
			if err != nil {
				log.Printf("[mcp] %s 连接失败: %v", m.Name, err)
				continue
			}
			closers = append(closers, cl)
			ts, err := cl.Tools(ctx)
			if err != nil {
				log.Printf("[mcp] %s tools/list 失败: %v", m.Name, err)
				continue
			}
			for _, t := range ts {
				if m.Name == browserMCPName && isBrowserScreenshotTool(t.Name()) &&
					(agentKey != "reporter" || !r.pg.GetBool(settingBrowserScreenshot, defaultBrowserScreenshot)) {
					continue
				}
				if !mcpToolAllowed(vis, hasVis, t.Name(), skillGated) {
					continue
				}
				extra = append(extra, t)
				allNames = append(allNames, t.Name())
				serverTools[m.Name] = append(serverTools[m.Name], t.Name())
				if directVisible && !skillGated {
					globalNames = append(globalNames, t.Name())
					globalSet[t.Name()] = true
				}
			}
		}
	}

	unlock := actool.NewUnlockSet(globalNames...)
	unlockSkill := func(skillName string) {
		if reg == nil {
			return
		}
		if s, ok := reg.Get(skillName); ok {
			for _, srv := range s.MCPs {
				unlock.Add(serverTools[srv]...)
			}
		}
	}
	if reg != nil {
		reg.OnInvoke = func(s skill.Skill) string {
			unlockSkill(s.Name)
			var reveal []string
			for _, srv := range s.MCPs {
				for _, n := range serverTools[srv] {
					if !globalSet[n] {
						reveal = append(reveal, n)
					}
				}
			}
			return actool.RenderDeferredToolsBlock(reveal)
		}
		extra = append(extra, meterSkillTool(reg.Tool(), r.pg, reg, a.Key, agent.RunInfoFrom(ctx)))
	}

	if r.hostTools != nil {
		ht, deferredBinds := r.hostTools()
		extra = append(extra, ht...)
		for name, boundAgents := range deferredBinds {
			if !contains(boundAgents, a.Key) {
				continue
			}
			allNames = append(allNames, name)
			globalNames = append(globalNames, name)
			globalSet[name] = true
			if unlock != nil {
				unlock.Add(name)
			}
		}
	}

	cleanup := func() {
		for _, c := range closers {
			_ = c.Close()
		}
	}
	return ResolvedAgentTools{
		Extra: extra,
		Deferred: agent.DeferredInfo{
			Deferred:    allNames,
			GlobalNames: globalNames,
			Unlock:      unlock,
			UnlockSkill: unlockSkill,
		},
		Cleanup: cleanup,
	}, nil
}

// mcpToolAllowed applies explicit per-tool decisions over the server-level
// allow. Per-tool deny wins; a server with only per-tool rows exposes only the
// explicitly enabled tools. Skill gating only supplies a default when the agent
// has no explicit row for this server (so an explicit deny is never bypassed).
func mcpToolAllowed(vis db.MCPVisibility, hasVis bool, tool string, skillGated bool) bool {
	if hasVis {
		if allowed, ok := vis.Tools[tool]; ok {
			return allowed
		}
		if vis.Server {
			return true
		}
		if vis.HasRows {
			return false
		}
	}
	return skillGated
}
