package guard

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Autumn-27/artex/intercept"
	"golang.org/x/net/publicsuffix"
	"mvdan.cc/sh/v3/syntax"
)

// TargetScopeChecker decides whether a concrete host is inside a task's
// authorized scope. A non-empty reason denies the call.
type TargetScopeChecker func(ctx context.Context, taskID int64, host string) (allowed bool, reason string)

var (
	scopeURLRE        = regexp.MustCompile(`(?i)\b(?:https?|wss?|ftp)://[^\s"'<>]+`)
	scopeIPv4RE       = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	scopeNetworkCmdRE = regexp.MustCompile(`(?i)\b(curl|wget|http|https|nmap|masscan|dig|nslookup|host|ping|nc|ncat|telnet|ssh|scp|sftp|openssl|sqlmap|ffuf|gobuster|dirsearch|nikto|whatweb|httpx|katana|dnsx|subfinder|amass)\b`)
	scopeHostTokenRE  = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}\b`)
	scopeFileExt      = map[string]bool{"json": true, "txt": true, "yaml": true, "yml": true, "xml": true, "csv": true, "py": true, "js": true, "sh": true, "md": true, "html": true, "htm": true, "zip": true, "tar": true, "gz": true, "log": true, "conf": true, "ini": true, "env": true, "php": true, "asp": true, "aspx": true, "jsp": true}
	// RFC 2606 / common private-use suffixes are valid host targets even though
	// publicsuffix treats them as unknown (it would also label e.g. `json.tool`
	// as an unknown single-label TLD, so this allow-list must stay narrow).
	scopeReservedTLD = map[string]bool{"example": true, "invalid": true, "test": true, "localhost": true, "local": true, "internal": true, "lan": true, "home": true, "corp": true}
)

// targetHostsForTool extracts target hosts from the tools that can originate
// target HTTP/shell traffic. Tools operating on graph/evidence only are left
// alone; network enforcement for arbitrary tools is done by the traffic proxy.
func targetHostsForTool(tool string, input []byte) []string {
	var text string
	shellTool := false
	switch tool {
	case "WebFetch":
		var in struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(input, &in) == nil {
			text = in.URL
		}
	case "Bash", "shell_open":
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &in) == nil {
			text = in.Command
		}
		shellTool = true
	case "shell_send":
		var in struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(input, &in) == nil {
			text = in.Text
		}
		shellTool = true
	case "ExecuteExtraTool":
		// norma's deferred-tool wrapper invokes the real tool from its Run
		// method without passing it through this PreToolUse hook again. Unwrap
		// here or Bash/WebFetch/MCP targets called via the wrapper escape scope.
		var in struct {
			ToolName string          `json:"tool_name"`
			Params   json.RawMessage `json:"params"`
		}
		if json.Unmarshal(input, &in) == nil && in.ToolName != "" && in.ToolName != "ExecuteExtraTool" {
			return targetHostsForTool(in.ToolName, in.Params)
		}
		return nil
	default:
		// External MCP tools (browser, HTTP-backed integrations, etc.) do not
		// share the native tool argument schemas. Scan every string value in
		// their JSON arguments and validate any URL / IP / host token we find.
		// A tool that only carries graph/metadata fields yields no hosts and
		// remains allowed; a target-bearing tool cannot bypass task_scope just
		// because it is reached through an MCP server.
		if strings.HasPrefix(tool, "mcp__") {
			return extractHostsFromMCP(tool, input)
		}
		return nil
	}
	if shellTool {
		return extractShellHosts(text)
	}
	return extractHosts(text)
}

// TargetHostsForTool exposes the same target extraction used by the native
// PreToolUse guard to other execution surfaces (for example the Claude CLI
// pre-tool hook endpoint). Keep the tool-specific behaviour in this package.
func TargetHostsForTool(tool string, input []byte) []string {
	return targetHostsForTool(tool, input)
}

// extractHostsFromJSON walks all string values in an MCP tool's JSON input and
// runs the same target-host extraction used for native network tools.
func extractHostsFromJSON(input []byte) []string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		// A malformed payload cannot be validated. Returning the raw string as
		// text makes checkTargetScope fail closed when it contains a host; a
		// payload without one is left to the tool's own validation.
		return extractHosts(string(input))
	}
	var out []string
	var walk func(any)
	walk = func(x any) {
		switch n := x.(type) {
		case string:
			out = append(out, extractHosts(n)...)
		case []any:
			for _, item := range n {
				walk(item)
			}
		case map[string]any:
			for _, item := range n {
				walk(item)
			}
		}
	}
	walk(v)
	return dedupeHosts(out)
}

// MCP input is structured JSON. For known browser / Strix / Cairn tools we
// inspect only fields that carry a destination, instead of treating any URL or
// host-shaped text in a note, selector, prompt field or filename as a target.
var mcpTargetFields = map[string]map[string]bool{
	"mcp__browser__browser_navigate":         {"url": true},
	"mcp__browser__browser_tabs":             {"url": true},
	"mcp__Strix__strix_scan":                 {"targets": true},
	"mcp__CairnLegacy__cairn_engage":         {"target": true},
	"mcp__CairnLegacy__cairn_project_create": {"origin": true},
	"mcp__CairnLegacy__cairn_probe":          {"url": true},
	"mcp__CairnLegacy__strix_scan":           {"target": true},
}

// Code-bearing browser inputs can navigate even though their field is not a
// URL: scan them for explicit URLs / IP literals only.
var mcpURLOnlyFields = map[string]map[string]bool{
	"mcp__browser__browser_evaluate":        {"function": true},
	"mcp__browser__browser_run_code_unsafe": {"code": true},
}

func isKnownMCPFamily(tool string) bool {
	for _, prefix := range []string{"mcp__browser__", "mcp__Strix__", "mcp__Cairn__", "mcp__CairnLegacy__"} {
		if strings.HasPrefix(tool, prefix) {
			return true
		}
	}
	return false
}

func hostsFromStructuredValue(v any, urlOnly bool) []string {
	var out []string
	var visit func(any)
	visit = func(x any) {
		switch n := x.(type) {
		case string:
			if urlOnly {
				out = append(out, extractURLIPHosts(n)...)
			} else {
				out = append(out, extractArgHosts(n)...)
			}
		case []any:
			for _, item := range n {
				visit(item)
			}
		case map[string]any:
			for _, item := range n {
				visit(item)
			}
		}
	}
	visit(v)
	return dedupeHosts(out)
}

func extractHostsFromMCPFields(v any, fields map[string]bool, urlOnly bool) []string {
	var out []string
	var walk func(any)
	walk = func(x any) {
		switch n := x.(type) {
		case map[string]any:
			for key, val := range n {
				if fields[strings.ToLower(key)] {
					out = append(out, hostsFromStructuredValue(val, urlOnly)...)
					continue
				}
				walk(val)
			}
		case []any:
			for _, item := range n {
				walk(item)
			}
		}
	}
	walk(v)
	return dedupeHosts(out)
}

// extractHostsFromMCP parses a known MCP tool's input according to its schema.
// Unknown MCP servers keep the conservative all-string fallback because their
// input shape is unknown.
func extractHostsFromMCP(tool string, input []byte) []string {
	var v any
	if err := json.Unmarshal(input, &v); err != nil {
		return extractHosts(string(input))
	}
	if fields, ok := mcpTargetFields[tool]; ok {
		return extractHostsFromMCPFields(v, fields, false)
	}
	if fields, ok := mcpURLOnlyFields[tool]; ok {
		return extractHostsFromMCPFields(v, fields, true)
	}
	if isKnownMCPFamily(tool) {
		return nil
	}
	return extractHostsFromJSON(input)
}

func dedupeHosts(hosts []string) []string {
	seen := make(map[string]bool, len(hosts))
	out := hosts[:0]
	for _, h := range hosts {
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

func extractHosts(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	out := extractURLIPHosts(text)
	if scopeNetworkCmdRE.MatchString(text) {
		out = append(out, extractBareHostTokens(text)...)
	}
	return dedupeHosts(out)
}

// extractArgHosts is used for arguments of a known network command. The
// command name is not present in the argument text, so the network-word gate
// in extractHosts cannot apply here.
func extractArgHosts(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	out := extractURLIPHosts(text)
	out = append(out, extractBareHostTokens(text)...)
	return dedupeHosts(out)
}

// extractBareHostTokens extracts host-shaped tokens from shell text while
// rejecting Python/JS modules and response attributes (json.tool, resp.read,
// r.text), URL substrings, path pieces and known file extensions. Callers
// decide when bare-host scanning is appropriate.
func extractBareHostTokens(text string) []string {
	urlSpans := scopeURLRE.FindAllStringIndex(text, -1)
	var out []string
	for _, loc := range scopeHostTokenRE.FindAllStringIndex(text, -1) {
		host := strings.ToLower(text[loc[0]:loc[1]])
		if loc[0] > 0 && (text[loc[0]-1] == '.' || text[loc[0]-1] == '/') {
			continue
		}
		insideURL := false
		for _, span := range urlSpans {
			if loc[0] >= span[0] && loc[1] <= span[1] {
				insideURL = true
				break
			}
		}
		if insideURL {
			continue
		}
		if loc[1] < len(text) && (text[loc[1]] == '(' || text[loc[1]] == '[') {
			continue
		}
		if suffix, icann := publicsuffix.PublicSuffix(host); suffix == "" || (!icann && !strings.Contains(suffix, ".") && !scopeReservedTLD[suffix]) {
			continue
		}
		if i := strings.LastIndexByte(host, '.'); i >= 0 && scopeFileExt[host[i+1:]] {
			continue
		}
		out = append(out, host)
	}
	return out
}

// shellWordLiteral returns the literal text of a shell word, including its
// single/double-quoted literal parts. Any expansion (variable, command
// substitution, glob) makes the word opaque and returns an empty string.
func shellWordLiteral(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	var b strings.Builder
	var parts func([]syntax.WordPart) bool
	parts = func(ps []syntax.WordPart) bool {
		for _, part := range ps {
			switch p := part.(type) {
			case *syntax.Lit:
				b.WriteString(p.Value)
			case *syntax.SglQuoted:
				b.WriteString(p.Value)
			case *syntax.DblQuoted:
				if !parts(p.Parts) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if !parts(w.Parts) {
		return ""
	}
	return b.String()
}

var shellInterpreterNames = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true}
var shellWrapperNames = map[string]bool{"sudo": true, "env": true, "timeout": true, "nohup": true, "time": true, "nice": true, "command": true, "exec": true, "xargs": true}

// extractURLIPHosts extracts only explicit URL hostnames and IPv4 literals.
// These are unambiguous and can be scanned in the whole command text without
// mistaking code attributes/modules for network targets.
func extractURLIPHosts(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(host string) {
		host = strings.TrimSuffix(strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]"), ".")
		if host == "" || seen[host] {
			return
		}
		if net.ParseIP(host) == nil && !strings.Contains(host, ".") {
			return
		}
		seen[host] = true
		out = append(out, host)
	}
	for _, span := range scopeURLRE.FindAllStringIndex(text, -1) {
		if u, err := url.Parse(text[span[0]:span[1]]); err == nil {
			add(u.Hostname())
		}
	}
	for _, raw := range scopeIPv4RE.FindAllString(text, -1) {
		if net.ParseIP(raw) != nil {
			add(raw)
		}
	}
	return out
}

func isNetworkCommand(name string) bool {
	return name != "" && scopeNetworkCmdRE.MatchString(name)
}

// isCodeInterpreterCommand covers common host interpreters whose -c/-e argument
// may make a network request. Their argument text is checked for explicit URLs
// and IPs only; plain code tokens remain excluded from bare-host detection.
func isCodeInterpreterCommand(name string) bool {
	switch name {
	case "node", "nodejs", "deno", "bun", "python", "python2", "python3", "python3.12", "python3.11", "python3.10", "perl", "ruby", "php":
		return true
	}
	if strings.HasPrefix(name, "python3.") {
		return true
	}
	return false
}

// extractShellHosts limits bare-host scanning to arguments of real network
// commands (including simple wrappers and `sh -c`). Dotted identifiers in
// inline Python/JS source, modules and response attributes are not targets.
func extractShellHosts(command string) []string {
	if strings.TrimSpace(command) == "" {
		return nil
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(command), "guard-scope")
	if err != nil {
		// Preserve coverage for syntactically odd but still executed shell.
		return extractHosts(command)
	}
	var out []string
	var scanCall func(*syntax.CallExpr)
	scanCall = func(call *syntax.CallExpr) {
		if call == nil || len(call.Args) == 0 {
			return
		}
		head := strings.TrimSpace(shellWordLiteral(call.Args[0]))
		if head == "" || strings.ContainsAny(head, "\r\n") {
			return
		}
		name := strings.ToLower(filepath.Base(head))
		if isNetworkCommand(name) {
			for _, w := range call.Args[1:] {
				arg := shellWordLiteral(w)
				if arg != "" {
					out = append(out, extractArgHosts(arg)...)
				}
			}
			return
		}
		if shellInterpreterNames[name] {
			for i := 1; i+1 < len(call.Args); i++ {
				flag := shellWordLiteral(call.Args[i])
				if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.Contains(flag[1:], "c") {
					script := shellWordLiteral(call.Args[i+1])
					if script != "" {
						out = append(out, extractShellHosts(script)...)
					}
					i++
				}
			}
			return
		}
		if isCodeInterpreterCommand(name) {
			// Python/Node etc. can issue HTTP requests from inline code. Keep
			// explicit URL/IP detection there, but never treat code attributes
			// or variable names as bare hosts.
			for _, w := range call.Args[1:] {
				arg := shellWordLiteral(w)
				if arg != "" {
					out = append(out, extractURLIPHosts(arg)...)
				}
			}
			return
		}
		if shellWrapperNames[name] {
			for i := 1; i < len(call.Args); i++ {
				sub := strings.TrimSpace(shellWordLiteral(call.Args[i]))
				if sub == "" {
					continue
				}
				base := strings.ToLower(filepath.Base(sub))
				if isNetworkCommand(base) || shellInterpreterNames[base] || shellWrapperNames[base] {
					scanCall(&syntax.CallExpr{Args: call.Args[i:]})
					return
				}
			}
		}
	}
	syntax.Walk(tree, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok {
			scanCall(call)
		}
		return true
	})
	return dedupeHosts(out)
}

func (g *Guard) checkTargetScope(ctx context.Context, tool string, input []byte) (blocked bool, message string) {
	g.mu.Lock()
	checker := g.scopeCheck
	g.mu.Unlock()
	if checker == nil {
		return false, ""
	}
	hosts := targetHostsForTool(tool, input)
	if len(hosts) == 0 {
		return false, ""
	}
	taskID := intercept.TaskIDFromContext(ctx)
	if taskID <= 0 {
		// Interactive conversation sandboxes carry a conversation id rather than
		// a task id. They have no per-task allowlist, but they are still isolated
		// by the conversation sandbox, recording proxy, gateway policy and the
		// existing global blacklist/SSRF checks. Only task-bound runs can be
		// checked against task_scope; blocking every conversation WebFetch/Bash
		// here made ordinary chat unusable.
		if intercept.ConvIDFromContext(ctx) > 0 {
			return false, ""
		}
		return true, systemBlockMessage("当前调用未绑定任务，无法验证授权测试范围；请先创建任务并登记 task_scope")
	}
	for _, host := range hosts {
		allowed, reason := checker(ctx, taskID, host)
		if !allowed {
			if strings.TrimSpace(reason) == "" {
				reason = "目标不在授权测试范围内"
			}
			return true, systemBlockMessage(reason)
		}
	}
	return false, ""
}
