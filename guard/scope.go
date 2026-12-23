package guard

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/Autumn-27/artex/intercept"
	"golang.org/x/net/publicsuffix"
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
	case "shell_send":
		var in struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(input, &in) == nil {
			text = in.Text
		}
	default:
		// External MCP tools (browser, HTTP-backed integrations, etc.) do not
		// share the native tool argument schemas. Scan every string value in
		// their JSON arguments and validate any URL / IP / host token we find.
		// A tool that only carries graph/metadata fields yields no hosts and
		// remains allowed; a target-bearing tool cannot bypass task_scope just
		// because it is reached through an MCP server.
		if strings.HasPrefix(tool, "mcp__") {
			return extractHostsFromJSON(input)
		}
		return nil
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
	seen := map[string]bool{}
	var out []string
	add := func(host string) {
		host = strings.TrimSuffix(strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]"), ".")
		if host == "" {
			return
		}
		if net.ParseIP(host) == nil && !strings.Contains(host, ".") {
			return
		}
		if seen[host] {
			return
		}
		seen[host] = true
		out = append(out, host)
	}
	urlSpans := scopeURLRE.FindAllStringIndex(text, -1)
	for _, span := range urlSpans {
		if u, err := url.Parse(text[span[0]:span[1]]); err == nil {
			add(u.Hostname())
		}
	}
	for _, raw := range scopeIPv4RE.FindAllString(text, -1) {
		if net.ParseIP(raw) != nil {
			add(raw)
		}
	}
	if scopeNetworkCmdRE.MatchString(text) {
		for _, loc := range scopeHostTokenRE.FindAllStringIndex(text, -1) {
			host := strings.ToLower(text[loc[0]:loc[1]])
			// Dotted tokens occur constantly inside shell commands: Python modules
			// (json.tool), JS/Python attributes (r.text, resp.body, httpx.get) and
			// path fragments (/workspace/fetch_test.mjs). They are not network
			// targets. URL hosts are already extracted above with url.Parse; for
			// bare-host arguments require a recognized public suffix and reject
			// path/property continuations.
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
				// Handled by url.Parse above; host tokens inside paths/queries are
				// not destinations (e.g. encoded %2Fswapspace.co).
				continue
			}
			if loc[1] < len(text) && (text[loc[1]] == '(' || text[loc[1]] == '[') {
				// Code attributes like resp.read()/subprocess.run() can look like
				// a host if the method name is also a public suffix (.read/.run).
				continue
			}
			if suffix, icann := publicsuffix.PublicSuffix(host); suffix == "" || (!icann && !strings.Contains(suffix, ".") && !scopeReservedTLD[suffix]) {
				continue
			}
			if i := strings.LastIndexByte(host, '.'); i >= 0 && scopeFileExt[host[i+1:]] {
				continue
			}
			add(host)
		}
	}
	return out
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
