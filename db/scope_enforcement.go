package db

import (
	"context"
	"net"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

// ScopeRules is the host-level projection of a task's authorization scope. It
// is sent to the standalone gateway and used by fast in-process checks. Asset
// ICP/keyword matches are evaluated separately against the database.
type ScopeRules struct {
	Domains  []string `json:"domains,omitempty"` // suffix match (root/company domains)
	Hosts    []string `json:"hosts,omitempty"`   // exact host match (task subdomain scope)
	CIDRs    []string `json:"cidrs,omitempty"`   // IP/CIDR rules
	HasScope bool     `json:"has_scope"`
}

func (r ScopeRules) Empty() bool {
	return len(r.Domains) == 0 && len(r.Hosts) == 0 && len(r.CIDRs) == 0
}

// NormalizeScopeHost converts a URL, host:port or bare host into the canonical
// lowercase host used by scope matching. IP literals are returned in compact form.
func NormalizeScopeHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			raw = u.Hostname()
		}
	} else {
		raw = strings.Trim(raw, "[]")
		if h, _, err := net.SplitHostPort(raw); err == nil {
			raw = h
		}
	}
	raw = strings.TrimSuffix(strings.Trim(raw, "[]"), ".")
	if ip := net.ParseIP(raw); ip != nil {
		return ip.String()
	}
	if ascii, err := idna.Lookup.ToASCII(raw); err == nil {
		raw = ascii
	}
	return strings.ToLower(raw)
}

// AllowsHost matches a normalized host against only the host-level rules.
func (r ScopeRules) AllowsHost(rawHost string) bool {
	host := NormalizeScopeHost(rawHost)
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
		if host == NormalizeScopeHost(h) {
			return true
		}
	}
	for _, d := range r.Domains {
		d = NormalizeScopeHost(d)
		if d == "" {
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// TaskScopeRules loads the host-level authorization rules for a task, expanding
// kind=company rows through company_scope. It returns HasScope=false only when the
// task has no task_scope rows at all (fail-closed).
func (d *DB) TaskScopeRules(ctx context.Context, taskID int64) (ScopeRules, error) {
	var rules ScopeRules
	rows, err := d.QueryContext(ctx, `
SELECT ts.kind, COALESCE(ts.domain,''), COALESCE(ts.net::text,''), COALESCE(ts.value,''),
       COALESCE(cs.kind,''), COALESCE(cs.domain,''), COALESCE(cs.net::text,''), COALESCE(cs.value,'')
FROM task_scope ts
LEFT JOIN company_scope cs ON ts.kind='company' AND cs.company_id=ts.company_id
WHERE ts.task_id=$1`, taskID)
	if err != nil {
		return rules, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	add := func(slice *[]string, v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		key := v
		if seen[key] {
			return
		}
		seen[key] = true
		*slice = append(*slice, v)
	}
	for rows.Next() {
		var tsKind, tsDomain, tsNet, tsValue, csKind, csDomain, csNet, csValue string
		if err := rows.Scan(&tsKind, &tsDomain, &tsNet, &tsValue, &csKind, &csDomain, &csNet, &csValue); err != nil {
			return ScopeRules{}, err
		}
		rules.HasScope = true
		switch tsKind {
		case "root_domain", "subdomain":
			if tsKind == "root_domain" {
				add(&rules.Domains, NormalizeScopeHost(tsDomain))
			} else {
				add(&rules.Hosts, NormalizeScopeHost(tsDomain))
			}
		case "ip", "cidr":
			add(&rules.CIDRs, tsNet)
		case "company":
			switch csKind {
			case "domain":
				add(&rules.Domains, NormalizeScopeHost(csDomain))
			case "ip", "cidr":
				add(&rules.CIDRs, csNet)
			}
		}
	}
	return rules, rows.Err()
}

// TaskScopeAllowsHost is the authoritative in-process authorization check. It
// fails closed when the task has no scope. In addition to host rules it resolves
// task/company ICP and keyword rules against known assets, so those scopes can
// authorize their matched hosts without making every host under a keyword valid.
func (d *DB) TaskScopeAllowsHost(ctx context.Context, taskID int64, rawHost string) (allowed bool, reason string, err error) {
	host := NormalizeScopeHost(rawHost)
	if host == "" {
		return false, "无法解析目标主机，授权范围校验失败", nil
	}
	rules, err := d.TaskScopeRules(ctx, taskID)
	if err != nil {
		return false, "", err
	}
	if rules.AllowsHost(host) {
		return true, "", nil
	}
	if !rules.HasScope {
		return false, "任务尚未登记测试范围（task_scope），请先登记授权范围后再访问目标", nil
	}
	root, _ := RootDomain(host)
	var matched bool
	err = d.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM assets a
  WHERE (
      lower(COALESCE(a.domain,''))=$1 OR lower(COALESCE(a.root_domain,''))=$1
      OR lower(COALESCE(a.root_domain,''))=$3 OR COALESCE(a.ip,'')=$1
  )
  AND (
    EXISTS (
      SELECT 1 FROM task_scope ts
      WHERE ts.task_id=$2 AND (
        (ts.kind='icp' AND (
          lower(regexp_replace(COALESCE(a.icp,''), '[[:space:]]+', '', 'g'))=ts.value
          OR lower(regexp_replace(COALESCE(a.app_icp,''), '[[:space:]]+', '', 'g'))=ts.value
        ))
        OR (ts.kind='keyword' AND (
          strpos(lower(COALESCE(a.domain,'')), ts.value)>0
          OR strpos(lower(COALESCE(a.app_name,'')), ts.value)>0
          OR strpos(lower(COALESCE(a.page_title,'')), ts.value)>0
        ))
      )
    )
    OR EXISTS (
      SELECT 1 FROM task_scope ts
      JOIN company_scope cs ON ts.kind='company' AND cs.company_id=ts.company_id
      WHERE ts.task_id=$2 AND cs.kind IN ('icp','keyword') AND (
        (cs.kind='icp' AND (
          lower(regexp_replace(COALESCE(a.icp,''), '[[:space:]]+', '', 'g'))=cs.value
          OR lower(regexp_replace(COALESCE(a.app_icp,''), '[[:space:]]+', '', 'g'))=cs.value
        ))
        OR (cs.kind='keyword' AND (
          strpos(lower(COALESCE(a.domain,'')), cs.value)>0
          OR strpos(lower(COALESCE(a.app_name,'')), cs.value)>0
          OR strpos(lower(COALESCE(a.page_title,'')), cs.value)>0
        ))
      )
    )
  )
)`, host, taskID, root).Scan(&matched)
	if err != nil {
		return false, "", err
	}
	if matched {
		return true, "", nil
	}
	return false, "目标 " + host + " 不在当前任务的授权测试范围（task_scope）内", nil
}
