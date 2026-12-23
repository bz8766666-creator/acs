# Host-installed ARTEX deployment (server overlay)

This directory mirrors the server-side files that are **not** part of the normal
Docker Compose deployment. The authoritative end-to-end procedure is
[`docs/SERVER-INSTALL.md`](../../docs/SERVER-INSTALL.md).

Current live shape (2026-12-23):

- host-installed control plane `/opt/artex/artex` + `/opt/artex/start.sh`, PostgreSQL on loopback;
- host-installed transparent gateway `/opt/artex-gateway/artex-gateway`;
- Docker runner stack under `/opt/artex-runners` (Claude runner, Strix runner + Docker API proxy, Cairn sidecar);
- task sandboxes on the `artex-sandbox` Docker network (172.30.0.0/16), all internet traffic through the gateway;
- host firewall/egress units installed under `/etc/systemd/system`.

Files:

- `systemd/` — unit files copied from the server; install only after reviewing paths/tokens.
- `env/*.example` — templates with `CHANGE_ME_*` placeholders. Never commit real env files or keys.
- `runners/docker-compose.yml` + `runners/strix-versions.json` — server runner stack (same as `/opt/artex-runners`; deploy default network is `artex-sandbox`).
- `legacy-cairn/` — optional old-Cairn rollback units and the MCP SSE bridge patch. This path bypasses task_scope/sandbox; see its README.

The three firewall scripts under `scripts/` are the source copies of the files in
`/usr/local/bin/`; their SHA-256 in the live install matches the repository.
