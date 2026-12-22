#!/bin/sh
# Host-level isolation for Strix sandbox containers.
#
# A Strix sandbox is allowed to reach public targets (its runner validates scan
# targets against task_scope), but it must never reach the host's control-plane,
# PostgreSQL, Docker proxies, or other container networks. This is defence in
# depth for the remaining per-task egress gap; it does not replace the
# task_scope egress gateway.
set -eu

network="${ARTEX_STRIX_SANDBOX_NETWORK:-strix-sandbox}"
if ! command -v docker >/dev/null 2>&1 || ! docker network inspect "$network" >/dev/null 2>&1; then
  echo "strix sandbox firewall: network $network not found" >&2
  exit 0
fi
subnet=$(docker network inspect "$network" --format '{{range .IPAM.Config}}{{if .Subnet}}{{.Subnet}} {{end}}{{end}}' 2>/dev/null | awk '{for(i=1;i<=NF;i++) if ($i ~ /\./) {print $i; exit}}')
[ -n "$subnet" ] || { echo "strix sandbox firewall: no IPv4 subnet" >&2; exit 0; }
netid=$(docker network inspect "$network" --format '{{.Id}}')
iface="br-$(printf '%s' "$netid" | cut -c1-12)"
ip link show "$iface" >/dev/null 2>&1 || { echo "strix sandbox firewall: bridge $iface not found" >&2; exit 0; }

# Build list of other Docker networks. Containers must not use this sandbox as a
# pivot into ARTEX, PostgreSQL, the runner/proxy networks or the assistant lanes.
other_cidrs=""
for n in $(docker network ls --format '{{.Name}}'); do
  [ "$n" = "$network" ] && continue
  for c in $(docker network inspect "$n" --format '{{range .IPAM.Config}}{{if .Subnet}}{{.Subnet}} {{end}}{{end}}' 2>/dev/null); do
    case "$c" in *:*) continue ;; esac
    other_cidrs="$other_cidrs $c"
  done
done

iptables -w -t filter -N ARTEX_STRIX_SANDBOX_FWD 2>/dev/null || true
iptables -w -t filter -F ARTEX_STRIX_SANDBOX_FWD
iptables -w -t filter -A ARTEX_STRIX_SANDBOX_FWD -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
iptables -w -t filter -A ARTEX_STRIX_SANDBOX_FWD -d 169.254.169.254/32 -j REJECT --reject-with icmp-port-unreachable
for c in $other_cidrs; do
  [ "$c" = "$subnet" ] && continue
  # 172.18.0.0/16 is this network; other_cidrs excludes it by construction.
  iptables -w -t filter -A ARTEX_STRIX_SANDBOX_FWD -d "$c" -j REJECT --reject-with icmp-port-unreachable
done
# Internet/public destinations fall through to Docker's normal forwarding. Add
# one final RETURN so the jump never accidentally rejects valid public traffic.
iptables -w -t filter -A ARTEX_STRIX_SANDBOX_FWD -j RETURN
if ! iptables -w -t filter -C DOCKER-USER -s "$subnet" -j ARTEX_STRIX_SANDBOX_FWD 2>/dev/null; then
  iptables -w -t filter -I DOCKER-USER 1 -s "$subnet" -j ARTEX_STRIX_SANDBOX_FWD
fi

iptables -w -t filter -N ARTEX_STRIX_SANDBOX_INPUT 2>/dev/null || true
iptables -w -t filter -F ARTEX_STRIX_SANDBOX_INPUT
iptables -w -t filter -A ARTEX_STRIX_SANDBOX_INPUT -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
iptables -w -t filter -A ARTEX_STRIX_SANDBOX_INPUT -j REJECT --reject-with icmp-port-unreachable
if ! iptables -w -t filter -C INPUT -i "$iface" -j ARTEX_STRIX_SANDBOX_INPUT 2>/dev/null; then
  iptables -w -t filter -I INPUT 1 -i "$iface" -j ARTEX_STRIX_SANDBOX_INPUT
fi
echo "strix sandbox firewall applied: subnet=$subnet bridge=$iface blocked_docker_cidrs=$(echo $other_cidrs)"
