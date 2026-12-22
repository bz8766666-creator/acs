#!/bin/sh
# Host-level egress guard for the Claude CLI runner container.
#
# The CLI must be able to reach its Anthropic-compatible model provider and the
# ARTEX MCP/scope gateway, but it must not be able to reach arbitrary target
# hosts directly (Bash/WebFetch would otherwise be an L4 escape from task_scope).
# Target access is only possible through scope-checked ARTEX MCP tools.
#
# This is intentionally an allowlist, not a task_scope proxy: Claude runtime is
# fail-closed for network evidence gathering, while native agents/Strix use the
# scope-aware recording proxy and transparent gateway.
set -eu

network="${ARTEX_CLAUDE_NETWORK:-artex-claude-internal}"
domains="${ARTEX_CLAUDE_EGRESS_DOMAINS:-api.refuseless.com api.anthropic.com}"

if ! command -v docker >/dev/null 2>&1 || ! docker network inspect "$network" >/dev/null 2>&1; then
  echo "claude egress: network $network not found" >&2
  exit 0
fi

subnet=$(docker network inspect "$network" --format '{{range .IPAM.Config}}{{if .Subnet}}{{.Subnet}} {{end}}{{end}}' 2>/dev/null | awk '{for(i=1;i<=NF;i++) if ($i ~ /\./) {print $i; exit}}')
[ -n "$subnet" ] || { echo "claude egress: no IPv4 subnet for $network" >&2; exit 0; }
netid=$(docker network inspect "$network" --format '{{.Id}}')
iface="br-$(printf '%s' "$netid" | cut -c1-12)"
if ! ip link show "$iface" >/dev/null 2>&1; then
  echo "claude egress: bridge $iface not found" >&2
  exit 0
fi

ips=""
for d in $domains; do
  # Resolve to v4 addresses; skip failures so one bad optional domain does not
  # leave the chain empty.
  for ip in $(getent ahostsv4 "$d" 2>/dev/null | awk '{print $1}' | sort -u); do
    ips="$ips $ip"
  done
done
if [ -z "$ips" ]; then
  echo "claude egress: failed to resolve any allowed provider domain" >&2
  # Fail closed: keep the guard chain in place with no allowed provider.
fi

iptables -w -t filter -N ARTEX_CLAUDE_EGRESS 2>/dev/null || true
iptables -w -t filter -F ARTEX_CLAUDE_EGRESS
# Established return traffic must be allowed for the provider connections.
iptables -w -t filter -A ARTEX_CLAUDE_EGRESS -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
for ip in $ips; do
  # Only the provider's HTTP(S) endpoints are allowed. No generic internet.
  iptables -w -t filter -A ARTEX_CLAUDE_EGRESS -d "$ip" -p tcp --dport 443 -j RETURN
  iptables -w -t filter -A ARTEX_CLAUDE_EGRESS -d "$ip" -p tcp --dport 80 -j RETURN
done
iptables -w -t filter -A ARTEX_CLAUDE_EGRESS -j REJECT --reject-with icmp-port-unreachable
if ! iptables -w -t filter -C DOCKER-USER -s "$subnet" -j ARTEX_CLAUDE_EGRESS 2>/dev/null; then
  iptables -w -t filter -I DOCKER-USER 1 -s "$subnet" -j ARTEX_CLAUDE_EGRESS
fi

# Container -> host: allow only ARTEX's 8787 MCP/control endpoint; block all
# other host services (including SSH/Postgres/docker socket TCP). Loopback and
# Docker's embedded resolver are inside the container namespace, not this path.
iptables -w -t filter -N ARTEX_CLAUDE_INPUT 2>/dev/null || true
iptables -w -t filter -F ARTEX_CLAUDE_INPUT
iptables -w -t filter -A ARTEX_CLAUDE_INPUT -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
iptables -w -t filter -A ARTEX_CLAUDE_INPUT -p tcp --dport 8787 -j RETURN
iptables -w -t filter -A ARTEX_CLAUDE_INPUT -j REJECT --reject-with icmp-port-unreachable
if ! iptables -w -t filter -C INPUT -i "$iface" -j ARTEX_CLAUDE_INPUT 2>/dev/null; then
  iptables -w -t filter -I INPUT 1 -i "$iface" -j ARTEX_CLAUDE_INPUT
fi
# Docker appends per-network rules that could accept claude before our filter in
# some daemon versions; DOCKER-USER is always evaluated first, so this is the
# authoritative outbound guard.
echo "claude egress guard applied: subnet=$subnet bridge=$iface provider_ips=$(echo $ips)"
