# Claude CLI runner / 隔离执行面（T4.1）

固定事实见 `versions.json`：

- CLI 包：`@anthropic-ai/claude-code@2.1.98`
- 基础镜像：`node:22-bookworm-slim`
- runner 镜像：`ruoji6/claude-runner:latest`

## 边界

- 独立 `claude-runner` 服务；不挂 ARTEX data、PG DSN、JWT key、ARTEX Docker proxy
  token，也不挂宿主 docker.sock。
- 每个 run 使用独立 job 目录，包含 `workspace/`、`artifacts/`、`home/`；
  CLI 的 cwd 固定为本次 workspace，stdout/stderr 写在本 run 目录。
- 只接受 `format=anthropic` 的 profile；其他格式显式拒绝，不自动转换。
- CLI API key 只存在于本次 run 的子进程 env（`ANTHROPIC_AUTH_TOKEN`），
  不进 `job.json`/`request.json`；`request.json`/`prompt.txt`/`mcp.json` 使用 0600/0640。
- runner 启动时校验 `claude --version` 必须匹配 `versions.json` 的固定版本。
- 可选 `allowed_tools` / `disallowed_tools` / `mcp_config` / `strict_mcp_config` /
  `session_id` / `resume` / `max_budget_usd` / `max_turns` / `permission_mode`；
  `skip_permissions` 默认关闭。
- T4.1 仅提供 runner/执行面；`claude_code` 工具和 `runtime=claudecode` 在 T4.2 接入。

## 构建

官方 Release 会发布 Linux AMD64/ARM64 的 `ruoji6/claude-runner` 镜像；只有在离线、使用其他镜像仓库或需要自定义 CLI/版本时，才需要按以下步骤自行构建。

```bash
cd /data/acs
docker run --rm -v /data/acs:/src \
  -v /data/acs/.gomodcache:/go/pkg/mod -v /data/acs/.gocache:/root/.cache/go-build \
  -w /src -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 \
  golang:1.26.12-bookworm go build -trimpath -o /src/dist/amd64/claude-runner ./cmd/claude-runner
docker build -f Dockerfile.claude-runner --build-arg TARGETARCH=amd64 -t ruoji6/claude-runner:latest .
install -d -o 10002 -g 10002 data/claude/jobs
docker compose up -d claude-runner
```

验证：

```bash
docker compose exec -T claude-runner curl -fsS http://127.0.0.1:8791/healthz
docker compose exec -T claude-runner claude --version
```

T4.2 再把 ARTEX 接入 `claude-internal` 并签发短时 run token；不要把 runner 端口发布到公网。

## T4.2 接入

- ARTEX 通过 `claude-internal` 网络访问 `claude-runner`；
- `runtime=claudecode`：Planner/Worker/MainAgent/Chat/Goals 走 Claude CLI；
- `claude_code` host 工具：原生 Agent 委托代码/长推理；
- 只接受 Anthropic Profile；每次 run 签发短时 `agent_run` token + 每 run MCP 配置 +
  `--strict-mcp-config` + `--allowedTools`；使用 `record_fact/add_task_finding/list_facts/
  insert_assets` 等 ARTEX MCP 工具读写任务；
- session 通过 `claude_sessions` 保存并在下一次运行时 `--resume`；
- usage 写 `llm_usage(engine=claudecode)`，取消会调用 `claude_cancel`。

要求 / 前置：

- `/api/mcp-server/settings` 必须启用 MCP server（`enabled=true`），并允许
  `claude-runner` 所在内网来源（白名单为空时默认允许）；
- 至少配置一个 Anthropic 格式的 LLM Profile，并绑定到要使用的 Agent/任务或设为全局激活；
- `CLAUDE_RUNNER_TOKEN` 在 artex 和 claude-runner 两侧一致。

已知限制：

- CLI 的网络出站尚未强制经过 ARTEX gateway/scope；当前依赖容器网络隔离、短时 token、
  MCP 工具白名单与 `--dangerously-skip-permissions` 默认关闭。
- Claude CLI 的 `--max-budget-usd` 使用 CLI 自己的价表；ARTEX 账本按 Profile 价格计算。
