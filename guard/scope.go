package guard

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/Autumn-27/artex/intercept"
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
		return nil
	}
	return extractHosts(text)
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
	for _, raw := range scopeURLRE.FindAllString(text, -1) {
		if u, err := url.Parse(raw); err == nil {
			add(u.Hostname())
		}
	}
	for _, raw := range scopeIPv4RE.FindAllString(text, -1) {
		if net.ParseIP(raw) != nil {
			add(raw)
		}
	}
	if scopeNetworkCmdRE.MatchString(text) {
		for _, raw := range scopeHostTokenRE.FindAllString(text, -1) {
			host := strings.ToLower(raw)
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
