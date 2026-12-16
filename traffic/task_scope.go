package traffic

import (
	"net"
	"strings"
)

// TaskScopeRule is the host-level projection of a task's authorization scope
// sent to the standalone gateway. Empty rules deny all hosts for that task.
type TaskScopeRule struct {
	Domains []string `json:"domains,omitempty"` // suffix match (root/company domains)
	Hosts   []string `json:"hosts,omitempty"`   // exact host match
	CIDRs   []string `json:"cidrs,omitempty"`   // IP/CIDR rules
}

func normalizeTrafficScopeHost(raw string) string {
	h := strings.Trim(strings.TrimSpace(hostOnly(strings.TrimSpace(raw))), "[]")
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if ip := net.ParseIP(h); ip != nil {
		return ip.String()
	}
	return h
}

// AllowsHost reports whether rawHost is inside the compiled task scope.
func (r TaskScopeRule) AllowsHost(rawHost string) bool {
	host := normalizeTrafficScopeHost(rawHost)
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		for _, cidr := range r.CIDRs {
			if _, network, err := net.ParseCIDR(cidr); err == nil && network.Contains(ip) {
				return true
			}
		}
	}
	for _, h := range r.Hosts {
		if host == normalizeTrafficScopeHost(h) {
			return true
		}
	}
	for _, d := range r.Domains {
		d = normalizeTrafficScopeHost(d)
		if d == "" {
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}
