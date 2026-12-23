# Legacy Cairn autonomous stack (explicit, unsafe rollback)

This directory records the old-Cairn capability restored on 2026-12-23 at the
user's explicit request after they accepted the security regression.

**It bypasses ARTEX task_scope, Docker sandbox and the egress gateway.** It runs
legacy Python Cairn as root in local-worker mode: a Claude Code CLI worker in
the host `cairn-dispatch` service can execute Bash and reach the network
directly. Do not expose it to unknown/unauthorised targets and do not treat it
as part of the hardened default deployment.

Components on the server:

- `/data/cairn+strix` — archived Python source from the old ACS repo + rebuilt `.venv`;
- `/opt/cairn-node` — Node 22.24.0 + `@anthropic-ai/claude-code@2.1.98` (old worker CLI);
- `/root/.config/cairn+strix` — `api.key`, `dispatch.yaml`, `api.token`, `systemd` marker (root 0700);
- `/data/cairn+strix/data/cairn.db` — old Cairn snapshot, all 199 old projects set to `stopped`;
- `systemd/cairn.service` (`127.0.0.1:8000`), `systemd/cairn-dispatch.service` (local worker dispatcher),
  `systemd/cairn-mcp-http.service` (`127.0.0.1:18899/sse`). Install those units only for this rollback;
- ARTEX MCP row name **`CairnLegacy`** (id 18 on this server), transport `sse`,
  URL `http://127.0.0.1:18899/sse`, visibility only for Auto.

The MCP SSE bridge is a local one-line source patch to the archived old repo
(`0001-cairn-mcp-sse-http.patch`): `cairn-go mcp-server` serves SSE when
`CAIRN_MCP_HTTP_ADDR` is set, otherwise it remains a stdio server. Rebuild:

```bash
cd /Users/mac/Desktop/ACS   # archived old ACS/Cairn source, not the ARTEX repo
patch -p1 < .../deploy/host/legacy-cairn/0001-cairn-mcp-sse-http.patch
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /tmp/cairn-go ./cmd/cairn
```

The old Python env needs Python 3.12 + `python3.12-venv`; install
`/data/cairn+strix/cairn/cairn` editable in `/data/cairn+strix/.venv`. `cairn-go init`
generates `/root/.config/cairn+strix/{api.key,dispatch.yaml}` and the old Claude
settings. `cairn-go check` on the live host reports `manager=systemd`.

Safety action taken during setup: all 199 legacy projects were set from `active`
to `stopped`, so the dispatcher does not auto-scan the old dataset. Create a new
project through `mcp__CairnLegacy__cairn_project_create` and then call
`mcp__CairnLegacy__cairn_up` with `{"dispatch": true}`. `cairn_engage` is not the
recommended path unless `mode=off` (its default tries to call the old Strix CLI,
which is not installed in this rollback).

## Model routing (aligned with ARTEX, 2026-12-23 17:51)

ARTEX's effective route at this time is the LLM pool chain: active
`qwen4-35b-abliterated` → `deepseek-v4.1-flash-abliterated-fast` →
`deepseek-v4.1-flash-abliterated` (`llm_pool_enabled=true`, no routing policy).

The old Cairn `config/refuseless.yaml` now lists only those three profiles, and
its `routing` for `bootstrap` / `reason` / `explore` / `controller` is
`[tiny, fast, cheap]`. `cairn-go init --print` regenerated
`/root/.config/cairn+strix/dispatch.yaml` as three tiers:
`worker-tiny` (priority 0, Qwen), `worker-fast` (1, DeepSeek fast),
`worker-cheap` (2, DeepSeek). Old Cairn escalates tiers after a failed attempt;
ARTEX's pool switches on provider failure/cooldown. The model order is the same,
the failover trigger is not identical.

The old Cairn `strix` tiers are also aligned: `default_tier=tiny` (quick, Qwen),
`standard_tier=fast` (DeepSeek fast), `deep_tier=cheap` (DeepSeek). This mirrors
ARTEX's `/opt/artex-runners/.env` `STRIX_LLM_QUICK/STANDARD/DEEP` values.

`/root/.claude/settings.json` now maps opus/default to Qwen, sonnet to DeepSeek
fast and haiku to DeepSeek. Claude CLI itself has no automatic cross-model
failover; old-Cairn workers get the three-tier ladder from dispatch.yaml.

GLM/Kimi mappings were removed from the active old-Cairn config after the
unexpected $34.35 legacy GLM spend discovered on 2026-12-23. `proj_200` was
paused at 17:44 because the daily budget was exceeded and remains stopped.
The dispatcher only reads `dispatch.yaml` at startup; only restart it after
`cairn-go init --print` while no project is active.
