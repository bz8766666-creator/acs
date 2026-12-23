package guard

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/intercept"
)

func TestGuardTargetScopeGate(t *testing.T) {
	g := New()
	var gotTask int64
	g.SetTargetScopeChecker(func(_ context.Context, taskID int64, host string) (bool, string) {
		gotTask = taskID
		if taskID == 7 && host == "example.com" {
			return true, ""
		}
		return false, "目标不在授权范围内"
	})
	ctx := intercept.WithTaskContext(context.Background(), "7", "worker", nil)
	input, _ := json.Marshal(map[string]string{"url": "https://example.com/a"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "WebFetch", input); blocked {
		t.Fatal("in-scope WebFetch was blocked")
	}
	if gotTask != 7 {
		t.Fatalf("checker task = %d, want 7", gotTask)
	}
	bad, _ := json.Marshal(map[string]string{"url": "https://evil.example/a"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "WebFetch", bad); !blocked {
		t.Fatal("out-of-scope WebFetch was allowed")
	}
	bashBad, _ := json.Marshal(map[string]string{"command": "curl evil.example/path"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "Bash", bashBad); !blocked {
		t.Fatal("out-of-scope bare-host curl was allowed")
	}

	// No task context outside a conversation must still fail closed.
	if blocked, _, _ := g.Hooks().PreToolUse(context.Background(), "WebFetch", input); !blocked {
		t.Fatal("unbound WebFetch was allowed")
	}
	// A conversation has no task_scope; its tool chain still runs in the
	// conversation sandbox and must not be rejected merely for lacking a task.
	convCtx := intercept.WithConvID(context.Background(), 1)
	if blocked, _, _ := g.Hooks().PreToolUse(convCtx, "WebFetch", input); blocked {
		t.Fatal("conversation WebFetch was blocked")
	}
	if blocked, _, _ := g.Hooks().PreToolUse(convCtx, "Bash", bashBad); blocked {
		t.Fatal("conversation Bash was blocked")
	}
}

func TestGuardTargetScopeGateMCPToolArgs(t *testing.T) {
	g := New()
	g.SetTargetScopeChecker(func(_ context.Context, _ int64, host string) (bool, string) {
		if host == "example.com" {
			return true, ""
		}
		return false, "目标不在授权范围内"
	})
	ctx := intercept.WithTaskContext(context.Background(), "7", "worker", nil)
	inScope, _ := json.Marshal(map[string]any{
		"url":    "https://example.com/login",
		"method": "GET",
		"note":   "open the authorized page",
	})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__browser__browser_navigate", inScope); blocked {
		t.Fatal("in-scope MCP browser navigation was blocked")
	}
	outOfScope, _ := json.Marshal(map[string]any{
		"url":    "https://outside.invalid/path",
		"method": "GET",
	})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__browser__browser_navigate", outOfScope); !blocked {
		t.Fatal("out-of-scope MCP browser navigation was allowed")
	}
	nested, _ := json.Marshal(map[string]any{
		"targets": []any{"https://example.com/a", "https://evil.example/b"},
	})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__custom__scan", nested); !blocked {
		t.Fatal("out-of-scope target nested in MCP args was allowed")
	}
	noHost, _ := json.Marshal(map[string]any{"task_id": "7", "agent_key": "worker"})
	if blocked, _, _ := g.Hooks().PreToolUse(ctx, "mcp__custom__status", noHost); blocked {
		t.Fatal("hostless MCP metadata call was blocked")
	}
}

func TestTargetHostsForBashIgnoreModuleAndCodeTokens(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		want []string
	}{
		{
			name: "python json.tool after curl",
			cmd:  `curl -s "https://api.changenow.io/v1/currencies" 2>&1 | python3 -m json.tool 2>/dev/null | head -80`,
			want: []string{"api.changenow.io"},
		},
		{
			name: "js property after URL",
			cmd:  `node -e 'fetch("https://api.changenow.io/v1/health").then(r => r.text())'`,
			want: []string{"api.changenow.io"},
		},
		{
			name: "python response attrs",
			cmd:  `python3 -c 'import urllib.request\nr=urllib.request.urlopen("https://api.changenow.io/v1/health")\nprint(r.status, r.text)'`,
			want: []string{"api.changenow.io"},
		},
		{
			name: "heredoc written to file is not a network call",
			cmd:  "cat > /workspace/i1178/fetch_test.mjs <<'JS'\nfetch('https://api.changenow.io/v1/health').then(r => r.text())\nJS",
			want: nil,
		},
		{
			name: "bare host still checked",
			cmd:  "curl evil.example/path",
			want: []string{"evil.example"},
		},
		{
			name: "method names with parens",
			cmd:  `python3 -c 'import subprocess; print(subprocess.run(["getent","hosts"])); r=resp.read(); print(r.status)'`,
			want: nil,
		},
		{
			name: "encoded host inside URL query",
			cmd:  `curl 'https://swapspace.co/api/web/qr?content=http%3A%2F%2Fswapspace.co'`,
			want: []string{"swapspace.co"},
		},
		{
			name: "bash -c nested network command",
			cmd:  `bash -c 'curl evil.example/path'`,
			want: []string{"evil.example"},
		},
		{
			name: "timeout wrapper network command",
			cmd:  `timeout 5 curl evil.example/path`,
			want: []string{"evil.example"},
		},
		{
			name: "sudo wrapper network command",
			cmd:  `sudo -n curl evil.example/path`,
			want: []string{"evil.example"},
		},
		{
			name: "echo mentioning curl is not a network call",
			cmd:  `echo "curl evil.example/path"`,
			want: nil,
		},
		{
			name: "echo URL is not a network call",
			cmd:  `echo "https://docs.python.org/3/"`,
			want: nil,
		},
		{
			name: "comment URL is ignored",
			cmd:  "# docs https://docs.python.org/3/\ncurl https://api.changenow.io/v1/currencies",
			want: []string{"api.changenow.io"},
		},
		{
			name: "echo IP numeric literal is ignored",
			cmd:  `echo "version 1.2.3.4"`,
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]string{"command": tc.cmd})
			got := targetHostsForTool("Bash", input)
			sort.Strings(got)
			sort.Strings(tc.want)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hosts=%v want=%v", got, tc.want)
			}
		})
	}
	if strings.Contains(strings.Join(targetHostsForTool("Bash", []byte(`{"command":"curl https://example.com | python3 -m json.tool"}`)), ","), "json.tool") {
		t.Fatal("json.tool leaked as a target")
	}
}

func TestTargetHostsForMCPFieldSelection(t *testing.T) {
	cases := []struct {
		name string
		tool string
		in   string
		want []string
	}{
		{
			name: "browser navigate url only, not note",
			tool: "mcp__browser__browser_navigate",
			in:   `{"url":"https://swapspace.co/a","note":"see https://docs.example.com/x"}`,
			want: []string{"swapspace.co"},
		},
		{
			name: "browser evaluate function URL, not selector",
			tool: "mcp__browser__browser_evaluate",
			in:   `{"function":"async () => (await fetch('https://api.example.com/')).text()","target":"div.example.com","filename":"report.app"}`,
			want: []string{"api.example.com"},
		},
		{
			name: "browser unsafe code URL",
			tool: "mcp__browser__browser_run_code_unsafe",
			in:   `{"code":"await page.goto('https://api.example.com/x')"}`,
			want: []string{"api.example.com"},
		},
		{
			name: "browser fill value URL is not a destination",
			tool: "mcp__browser__browser_fill_form",
			in:   `{"fields":[{"name":"url","value":"https://not-a-target.example.com/"}]}`,
			want: nil,
		},
		{
			name: "strix scan targets",
			tool: "mcp__Strix__strix_scan",
			in:   `{"targets":["https://one.example.com/a","two.example.com"],"scan_mode":"quick"}`,
			want: []string{"one.example.com", "two.example.com"},
		},
		{
			name: "cairn probe url, not body noise",
			tool: "mcp__CairnLegacy__cairn_probe",
			in:   `{"url":"https://api.example.com/x","body":"{\"callback\":\"https://noise.example.com\"}"}`,
			want: []string{"api.example.com"},
		},
		{
			name: "cairn project origin",
			tool: "mcp__CairnLegacy__cairn_project_create",
			in:   `{"origin":"https://api.example.com","goal":"test","hints":"ignore https://noise.example.com"}`,
			want: []string{"api.example.com"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := targetHostsForTool(tc.tool, []byte(tc.in))
			sort.Strings(got)
			sort.Strings(tc.want)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hosts=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestTargetHostsForExecuteExtraToolUnwrap(t *testing.T) {
	cases := []struct {
		name, in string
		want     []string
	}{
		{"bash", `{"tool_name":"Bash","params":{"command":"curl evil.example/path"}}`, []string{"evil.example"}},
		{"webfetch", `{"tool_name":"WebFetch","params":{"url":"https://evil.example/"}}`, []string{"evil.example"}},
		{"mcp", `{"tool_name":"mcp__browser__browser_navigate","params":{"url":"https://evil.example/"}}`, []string{"evil.example"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := targetHostsForTool("ExecuteExtraTool", []byte(tc.in))
			if len(got) != 1 || got[0] != tc.want[0] {
				t.Fatalf("hosts=%v want=%v", got, tc.want)
			}
		})
	}
	if got := targetHostsForTool("ExecuteExtraTool", []byte(`{"tool_name":"ExecuteExtraTool","params":{}}`)); len(got) != 0 {
		t.Fatalf("nested unwrap must not return hosts: %v", got)
	}
}
