package agentruntime

import (
	"bytes"
	"encoding/json"
	"strings"
)

// ToolPolicy is the per-agent tool allow/deny filter stored in agents.tool_policy.
// Allow is evaluated as an allowlist when non-empty; Deny always wins. Patterns
// support a trailing wildcard ("mcp__browser__*").
type ToolPolicy struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// ParseToolPolicy parses an empty value as the empty policy.
func ParseToolPolicy(raw []byte) (ToolPolicy, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ToolPolicy{}, nil
	}
	var p ToolPolicy
	if err := json.Unmarshal(raw, &p); err != nil {
		return ToolPolicy{}, err
	}
	return p, nil
}

func (p ToolPolicy) Empty() bool { return len(p.Allow) == 0 && len(p.Deny) == 0 }

func policyMatch(pattern, name string) bool {
	if pattern == "" {
		return false
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == name
}

// Allows reports whether name survives the policy.
func (p ToolPolicy) Allows(name string) bool {
	if len(p.Allow) > 0 {
		ok := false
		for _, pattern := range p.Allow {
			if policyMatch(pattern, name) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, pattern := range p.Deny {
		if policyMatch(pattern, name) {
			return false
		}
	}
	return true
}
