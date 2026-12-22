# Strix runner / Kali 基础（T3.1/T3.2）

固定版本事实见 `versions.json`：

- Strix 源码 commit：`394a652971850271bb838fd6e3976199bc7415ef`（v1.8.1）
- 沙箱基础镜像：`ghcr.io/usestrix/strix-sandbox@sha256:3f1bf575...`
- 派生 Kali 镜像：`cairn/strix-kali@sha256:7d290ac1...`（构建日期 2026-12-13）
- `uv.lock`: 本地补丁版本哈希 `f829e3df...`；上游 commit 哈希 `b3281d0f...`

## 安全补丁

- `0001-cli-honor-strix-disable-proxy.patch`：让 `STRIX_DISABLE_PROXY=1` 真正以库级
  `proxy=False` 传给 `run_strix_scan`，不再只是设置一个未被读取的环境变量。
- `0002-disable-host-gateway-by-default.patch`：Strix 不再默认注入
  `host.docker.internal -> host-gateway`；只有显式 `STRIX_ALLOW_HOST_GATEWAY=1` 才注入。
  本部署保持关闭。

T3.1 runner 进程固定设置：

- `STRIX_TELEMETRY=0`
- `STRIX_NO_UPDATE_CHECK=1`
- `STRIX_DISABLE_PROXY=1`
- `STRIX_ALLOW_HOST_GATEWAY=0`

## T3.2 接入

- `strix_scan/status/pull/cancel/runs` 已由 runner 实现；ARTEX `/mcp` 转发并做任务 scope、
  6h 复用、目标锁、每日 ledger、成本与候选去重；
- runner 镜像在构建时从固定 commit 安装 Strix CLI，并应用上述安全补丁；`STRIX_CLI`
  指向 `/opt/strix/.venv/bin/strix`；
- runner 内部启动仅监听 loopback 的 Docker 认证代理，把
  `STRIX_DOCKER_PROXY_TOKEN` 注入到达的 Docker 请求；Strix 子进程只拿到
  `DOCKER_HOST=tcp://127.0.0.1:2376`，不把 token 放进参数或 env；
- `strix_pull` 导入：SARIF / vulnerabilities 候选写 `pending`（T2.4 source/dedup），
  coverage 写 `strix_coverage`，run 成本写 `llm_usage(engine=strix)`；
- `strix-pentest` skill 已加入，并默认对 `auto` / `pentest` / `worker` 可见。

可选部署级模型 env：`STRIX_LLM`、`STRIX_LLM_API_KEY`、`STRIX_LLM_API_BASE`。不要把
ARTEX master/PG 密钥放进 runner；当前使用显式 runner 模型 env，后续可替换为短期 profile
注入。

可按扫描模式分别指定模型：`STRIX_LLM_QUICK`、`STRIX_LLM_STANDARD`、`STRIX_LLM_DEEP`。
未设置时回退到 `STRIX_LLM`；API key/base 仍由 runner 共享。

派生 Kali 镜像不包含主密钥；runner 只持有自己的 `STRIX_RUNNER_TOKEN` 与
`STRIX_DOCKER_PROXY_TOKEN`，不接收 ARTEX 的 `ARTEX_DOCKER_PROXY_TOKEN`、PG DSN 或
ARTEX LLM profile key。

## 部署（服务器）

官方 Release 会发布 Linux AMD64/ARM64 的 `ruoji6/strix-runner` 镜像；以下手动构建步骤用于离线、使用其他镜像仓库或自定义 Strix 版本。

```bash
# 1) 构建 runner 二进制（服务器 Go 容器，不把 Go 工具链放进运行时镜像）
cd /data/acs
docker run --rm -v /data/acs:/src \
  -v /data/acs/.gomodcache:/go/pkg/mod -v /data/acs/.gocache:/root/.cache/go-build \
  -w /src -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 \
  golang:1.26.12-bookworm go build -trimpath -o /src/dist/amd64/strix-runner ./cmd/strix-runner

# 2) 构建独立 runner/proxy 镜像（含固定 commit Strix CLI）+ 准备 host job root
docker build -f Dockerfile.strix-runner --build-arg TARGETARCH=amd64 -t ruoji6/strix-runner:latest .
install -d -o 10001 -g 10001 data/strix/jobs

# 3) 补齐 .env（scripts/deploy-lib.sh 会在 install/update 时自动生成）
#    STRIX_RUNNER_TOKEN / STRIX_DOCKER_PROXY_TOKEN 必须与 ARTEX token 不同
# 重新创建 artex 以挂入 strix-internal 网络并拿到 STRIX_RUNNER_URL/TOKEN
docker compose up -d docker-socket-proxy-strix strix-runner artex
```

验证时只使用容器内部地址，不发布 runner 端口：

```bash
docker compose exec -T strix-runner curl -fsS http://127.0.0.1:8790/healthz
docker compose exec -T strix-runner sh -c \
  'curl -fsS -H "X-Strix-Runner-Token: $STRIX_RUNNER_TOKEN" \
   -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}" \
   http://127.0.0.1:8790/mcp'
```

T3.2 镜像构建后，ARTEX 通过 `strix-internal` 内网调用 runner；不要把 runner 端口发布到公网。
真实扫描前还需要按任务要求配置 `STRIX_LLM*` 或后续 profile broker。
