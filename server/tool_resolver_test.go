package server

import (
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestMCPToolAllowed(t *testing.T) {
	cases := []struct {
		name       string
		vis        db.MCPVisibility
		hasVis     bool
		tool       string
		skillGated bool
		want       bool
	}{
		{"no row/server not gated", db.MCPVisibility{}, false, "t", false, false},
		{"no row/skill gated", db.MCPVisibility{}, false, "t", true, true},
		{"server allow", db.MCPVisibility{Server: true, HasRows: true}, true, "t", false, true},
		{"explicit deny overrides server allow", db.MCPVisibility{Server: true, HasRows: true, HasTools: true, Tools: map[string]bool{"t": false}}, true, "t", false, false},
		{"tool allow without server", db.MCPVisibility{HasRows: true, HasTools: true, Tools: map[string]bool{"t": true}}, true, "t", false, true},
		{"tool allowlist excludes other tool", db.MCPVisibility{HasRows: true, HasTools: true, Tools: map[string]bool{"other": true}}, true, "t", false, false},
		{"explicit deny not bypassed by skill", db.MCPVisibility{HasRows: true, HasTools: true, Tools: map[string]bool{"t": false}}, true, "t", true, false},
		{"disabled server row blocks skill", db.MCPVisibility{HasRows: true}, true, "t", true, false},
	}
	for _, tc := range cases {
		if got := mcpToolAllowed(tc.vis, tc.hasVis, tc.tool, tc.skillGated); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
