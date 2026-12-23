# Host runners stack (`/opt/artex-runners`)

This Compose project runs isolated runner containers next to a host-installed ARTEX:

- `docker-socket-proxy-strix` — authenticated, read-only-ish Docker API proxy for Strix;
- `strix-runner` — Strix MCP server, on `artex-strix-internal` (172.31.250.3) + `artex-strix-egress`;
- `claude-runner` — Claude Code CLI runner, on `artex-claude-internal` + host loopback `127.0.0.1:8791`;
- `cairn-sidecar` — read-only old snapshot server, on `artex-cairn-internal` (172.31.251.2).

Set real values in `/opt/artex-runners/.env` (root:root, 0600) from `deploy/host/env/runners.env.example`.
Do not copy the real `.env` into git.

```bash
cd /opt/artex-runners
docker compose up -d docker-socket-proxy-strix strix-runner claude-runner cairn-sidecar
```

The server's current `STRIX_SANDBOX_NETWORK` is `artex-sandbox` (not the old
`strix-sandbox` network) so the transparent gateway attributes and scopes Strix
sandbox traffic through the same task policy. `strix-sandbox` remains only for
legacy/fallback; the `artex-strix-sandbox-firewall` unit applies host isolation
to it if it is used.

The `cairn-sidecar` is read-only and needs the exported snapshot at
`/opt/artex-runners/data/cairn/cairn.db`. It is independent from the legacy
Cairn dispatcher under `/data/cairn+strix`.
