# ARTEX 服务器装机与运行手册（Ubuntu 24.04，主机服务 + Docker runners）

> 适用范围：本手册对应 2026-12-23 的线上部署形态。线上当时为
> `0.3.49-dev.e53637b`（包含 Claude runner 自动 resume 热修、对话工具免 task_scope
> 拦截热修），上一个公开 Release 为 `v0.3.48`。不同 release 的精确版本号请以
> `git rev-parse HEAD` / `/api/version` 为准。
>
> 这是**主机二进制 + Docker runner** 的部署，不是仓库根目录默认的 `docker-compose.yml`
> 全容器部署。默认 Compose 部署见根目录 README；本手册记录当前线上实际拓扑、所有依赖、
> 要上传的组件、网络/防火墙与升级检查。

## 0. 拓扑一览

```
浏览器 → Mac SSH 隧道 127.0.0.1:8787 → 服务器 127.0.0.1:8787 artex
                                              │
                  ┌───────────────────────────┼──────────────────────────┐
                  │                           │                          │
          PostgreSQL 127.0.0.1:5432      Claude runner 127.0.0.1:8791   runner networks
                  │                           │
        Docker sandbox 172.30.0.0/16   artex-claude-internal 172.19.0.0/16
                  │
        透明网关 172.30.0.1:8788 / artex-tun0 (TUN gVisor) → 按 task_scope 出站
        Strix sandbox 也加入 172.30.0.0/16 并走该网关
```

- 外部入口只有 SSH（本机为 `26948/tcp`）；`8787` 不应直接暴露公网。HTTP 访问用 SSH 本地转发
  或同等的私有入口。
- 主机：Ubuntu 24.04.5 LTS x86_64、4 vCPU、8 GiB RAM；`/dev/sda1` 约 48 GiB，给 Docker
  镜像、数据与备份预留 ≥30 GiB。
- 当前固定网络（改动它们时必须同步 `/etc/artex/artex.env` / `/opt/artex-runners/.env`）：

| 网络 | 网段 | 网关 | internal | 容器 / 固定地址 |
|---|---|---:|---|---|---|
| `artex-sandbox` | 172.30.0.0/16 | 172.30.0.1 | 否 | 每个 task/chat 的 `artex-sbx-*` 沙箱；`STRIX_SANDBOX_NETWORK=artex-sandbox` |
| `artex-claude-internal` | Docker 自动 | — | 否 | `claude-runner=172.19.0.2`（创建时固定/当前地址；不要依赖公网端口） |
| `artex-strix-internal` | 172.31.250.0/24 | 172.31.250.1 | 是 | `docker-socket-proxy-strix=.2`、`strix-runner=.3` |
| `artex-strix-egress` | Docker 自动 | — | 否 | 只给 Strix runner 做 LLM/DNS 出站 |
| `artex-cairn-internal` | 172.31.251.0/24 | 172.31.251.1 | 是 | `cairn-sidecar=.2` |
| `strix-sandbox`（旧/备用） | 172.18.0.0/16 | 172.18.0.1 | 否 | 当前不再供 `strix-runner` 使用；隔离防火墙仍可选 |

## 1. 主机依赖（全部已在这台机器验证）

```bash
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y \
  docker.io docker-compose-v2 postgresql-16 postgresql-client-16 \
  python3 python3.12-venv iptables iproute2 \
  curl jq ca-certificates openssh-server
```

- 已验证版本：Docker 29.1.3 / Docker Compose 2.40.3 / PostgreSQL 16.16 / Python 3.12.3 /
  iptables 1.8.10 / iproute2 6.1 / OpenSSH 9.6p1。
- 必须已有：`/dev/net/tun`、`net.ipv4.ip_forward=1`、iptables NAT/mangle、Docker bridge 网络。
  透明网关需要 root 和 `CAP_NET_ADMIN`；本机由 root systemd 单元运行。
- `ufw` 当前未启用；依赖 Docker 的 `DOCKER-USER` 链与本文的 host firewall units。
  **同时还要在云厂商安全组只放行 SSH**，不要把 8787/8788/5432/8000/18899 暴露公网。
- 主机装 `artex` 系统用户，并加入 `docker` 组（它通过 `unix:///var/run/docker.sock` 管理
  sandbox；这是当前架构的已接受边界）：
  ```bash
  useradd --system --user-group --home-dir /opt/artex --shell /usr/sbin/nologin artex
  usermod -aG docker artex
  ```
- 构建机（Mac，不在服务器运行期依赖里）需要：Go 1.27.x、Node 22 / npm、`git`、`gh`、`ssh`、
  `scp`、`unzip`、`shasum`。前端按 `web/package-lock.json` 用 `npm ci` 构建。
- 可选旧 Cairn 回滚链还需要 `/opt/cairn-node`（Node 22.24.0 二进制）、
  `@anthropic-ai/claude-code@2.1.98`、Python 3.12 venv 与 Node 的 `claude`；见第 8 节。
  这不是默认部署的前提。

## 2. 要上传的组件（文件清单）

仓库内可复现的主机文件在 `deploy/host/`；**真实 `.env`、密钥、数据库、runner 数据不进仓库**。

| 组件 | 来源 | 服务器路径 / 备注 |
|---|---|---|
| 控制面 `artex` | Release `artex-<ver>-linux-amd64.zip` 内的 `artex`（本机 hotfix 从 `cmd/artex` 源码构建） | `/opt/artex/artex`，`artex:artex 0755` |
| 启动器 `start.sh` | 同 Release ZIP | `/opt/artex/start.sh`，`artex:artex 0755`；`ExecStart` 调它 |
| 透明网关 `artex-gateway` | `go build ./cmd/artex-gateway`（见 3.1） | `/opt/artex-gateway/artex-gateway`，root 0755 |
| 任务沙箱镜像 | `Dockerfile.sandbox` 或 GHCR `ghcr.io/bz8766666-creator/artex-sandbox:<tag>` | tag `ruoji6/artex-sandbox:local`，约 1.34 GB |
| Claude runner 镜像 | `Dockerfile.claude-runner` 或 GHCR `.../claude-runner` | tag `artex/claude-runner:local`，≈672 MB；内含 `/usr/local/bin/claude` 2.1.98 |
| Strix runner 镜像 | `Dockerfile.strix-runner` 或 GHCR `.../strix-runner` | tag `artex/strix-runner:local`，≈887 MB；兼作 socket proxy |
| Cairn sidecar 镜像 | `Dockerfile.cairn-sidecar` 或 GHCR `.../cairn-sidecar` | tag `artex/cairn-sidecar:local`，≈189 MB；只读旧快照 |
| Strix Kali 镜像 | `deploy/strix/build-kali.sh` / `deploy/strix/kali` | tag `cairn/strix-kali:2026-12-13-local`，≈6.32 GB |
| Runner compose | `deploy/host/runners/docker-compose.yml` | `/opt/artex-runners/docker-compose.yml` |
| Strix manifest | `deploy/host/runners/strix-versions.json`（指向本地 Kali tag） | `/opt/artex-runners/strix-versions.json` |
| 防火墙脚本 | `scripts/artex-sandbox-firewall.sh`、`scripts/artex-claude-egress.sh`、`scripts/artex-strix-sandbox-firewall.sh` | `/usr/local/bin/` 同名，root 0755；当前线上哈希与仓库一致 |
| systemd 主机单元 | `deploy/host/systemd/` | `/etc/systemd/system/`；见第 5 节 |
| 环境配置（secret） | `deploy/host/env/*.example` 生成真实文件 | `/etc/artex/*.env`、`/opt/artex-runners/.env`，root 0600（见 4） |
| 主密钥 / JWT key | 新装随机 32 字节；迁移时带旧文件 | `/opt/artex/secrets.key`、`/opt/artex/jwt.key`，`artex:artex 0600` |
| 技能库 | Release 自带内置 skills + 从备份恢复；当前线上 1616 个、458 MB | `/opt/artex/skills`，`artex:artex` |
| 数据库 | PostgreSQL dump 或全新数据库（启动自动跑迁移） | `127.0.0.1:5432/artex`，当前约 55 MB |
| 旧 Cairn（可选） | 旧 ACS 源码归档、快照、Node、Claude CLI | `/data/cairn+strix`、`/opt/cairn-node`、`/root/.config/cairn+strix`；见第 8 节 |

### 2.1 上传前在 Mac 上构建

当前控制面（尤其是 `claude_code` 的 session 热修）不一定已经进入公开 Release，按源码构建：

```bash
cd <REPO>                       # /Users/mac/Desktop/ACS/ruoji6/ARTEX
export PATH=/tmp/node-v22.13.0-darwin-arm64/bin:$PATH   # 本机 Node 22
(cd web && npm ci && npm run build:static)
rm -rf server/webui/dist && cp -R web/out server/webui/dist

SHA=$(git rev-parse --short HEAD)
PUB=$(gh variable get ARTEX_UPDATE_SIGNING_PUBLIC_KEY --repo bz8766666-creator/acs)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags embedui \
  -ldflags "-s -w -buildid= -X main.version=0.3.49-dev.${SHA} \
    -X github.com/Autumn-27/artex/selfupdate.releaseSigningPublicKey=${PUB}" \
  -o /tmp/artex-linux-amd64 ./cmd/artex

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -buildid=" -o /tmp/artex-gateway-linux-amd64 ./cmd/artex-gateway
```

正式发布时 `./build.sh --target linux/amd64`（或 GitHub Release workflow）会产出带版本的
`artex-<ver>-linux-amd64.zip`、`SHA256SUMS` 与 `SHA256SUMS.sig`。下载 Release 后必须先校验：

```bash
gh release download <tag> --repo bz8766666-creator/acs --pattern 'SHA256SUMS*' --pattern 'artex-*-linux-amd64.zip'
shasum -a 256 -c SHA256SUMS
# 用 ARTEX_UPDATE_SIGNING_PUBLIC_KEY（base64 Ed25519）验 SHA256SUMS.sig；线上 v0.3.48 的签名已实测验 true。
```

runner 镜像若本地构建（服务器是 amd64，建议在服务器或 amd64 builder 上做）：

```bash
for n in claude-runner strix-runner cairn-sidecar; do
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -buildid=" \
    -o "dist/amd64/${n}" "./cmd/${n}"
done
docker build -f Dockerfile.sandbox -t ruoji6/artex-sandbox:local .
docker build -f Dockerfile.claude-runner --build-arg TARGETARCH=amd64 -t artex/claude-runner:local .
docker build -f Dockerfile.strix-runner  --build-arg TARGETARCH=amd64 -t artex/strix-runner:local .
docker build -f Dockerfile.cairn-sidecar --build-arg TARGETARCH=amd64 -t artex/cairn-sidecar:local .
STRIX_KALI_TAG=cairn/strix-kali:2026-12-13-local ./deploy/strix/build-kali.sh
```

也可以直接拉 GHCR 发布镜像再 `docker tag` 成上述本地名；必须保证 `<tag>` 一致且至少包含
当前控制面的安全修复。不要在公网直接 `docker load` 不认识来源的 tar。

## 3. PostgreSQL

```bash
sudo -u postgres createuser artex
sudo -u postgres createdb -O artex artex
sudo -u postgres psql -c "\password artex"     # 交互式设置；不要写进 shell 历史
# ARTEX_PG_DSN=postgres://artex:<password>@127.0.0.1:5432/artex?sslmode=disable
```

- 监听保持 `127.0.0.1:5432`，不要把 PG 开公网。
- `artex` 启动时自动应用 `db/migrations/NNNN_*.sql`（记录在 `schema_migrations`）；不要手动建表。
- 当前线上数据库约 55 MB，备份目录如 `/root/artex-db-before-*.dump`（`pg_dump -Fc`）。
  大变更前先 `pg_dump -Fc -d artex -f /root/artex-db-before-<change>.dump`，chmod 600。

## 4. 目录、密钥与配置

```bash
install -d -o artex -g artex -m 0750 /opt/artex /opt/artex/data /opt/artex/skills
install -d -o root -g root -m 0755 /opt/artex-gateway /opt/artex-runners /etc/artex
# /etc/artex 当前为 root:root 0750，文件 root:root 0600
# 全新安装：生成 32 字节原始密钥；迁移已有数据必须拷贝旧密钥，不能重新生成
head -c 32 /dev/urandom > /opt/artex/secrets.key
head -c 32 /dev/urandom > /opt/artex/jwt.key
chown artex:artex /opt/artex/secrets.key /opt/artex/jwt.key; chmod 600 /opt/artex/secrets.key /opt/artex/jwt.key
```

- `secrets.key` 用于 LLM API key / MCP env 等静态加密；`jwt.key` 用于登录态。它们都不进仓库、
  不进普通备份；丢了加密数据无法恢复。当前 `secrets.key`/`jwt.key` 都是 32 字节、0600。
- 从模板生成真实配置（**不要在仓库里写真实值**）：
  ```bash
  install -m 600 deploy/host/env/artex.env.example /etc/artex/artex.env
  install -m 600 deploy/host/env/gateway.env.example /etc/artex/gateway.env
  install -m 600 deploy/host/env/claude-egress.env.example /etc/artex/claude-egress.env
  install -m 600 deploy/host/env/runners.env.example /opt/artex-runners/.env
  ```
  替换所有 `CHANGE_ME_*`；`ARTEX_GATEWAY_TOKEN` 在 `artex.env` 与 `gateway.env` 必须相同；
  `STRIX_RUNNER_TOKEN` / `CLAUDE_RUNNER_TOKEN` / `CAIRN_SIDECAR_TOKEN` 在两侧必须相同；
  `DOCKER_GID=$(getent group docker | cut -d: -f3)`。用 `openssl rand -hex 32` 生成独立 token。
- `ARTEX_SANDBOX_TRANSPARENT=true` 是当前线上值；`ARTEX_SANDBOX_PROXY_URL=http://172.30.0.1:8788`
  是沙箱到透明网关的录制代理口。`ARTEX_DOCKER_HOST=unix:///var/run/docker.sock`。
- `STRIX_LLM_API_KEY`（Refuseless）和 `STRIX_LLM_*` 只在 `/opt/artex-runners/.env`，不要写进仓库。
  ARTEX 的模型 profile 在 PostgreSQL `llm_profiles` 中（密文存 `api_key`）。

## 5. 启动顺序、Docker 网络与系统服务

```bash
# 1) 任务沙箱网络（Go 代码会在启动时按名称/网段校验）
docker network create --driver bridge \
  --subnet 172.30.0.0/16 --gateway 172.30.0.1 \
  --opt com.docker.network.bridge.enable_icc=false artex-sandbox

# 2) runner compose 会创建 artex-{claude,strix,cairn}-internal / artex-strix-egress 网络
cp deploy/host/runners/docker-compose.yml /opt/artex-runners/
cp deploy/host/runners/strix-versions.json /opt/artex-runners/
cd /opt/artex-runners && docker compose up -d \
  docker-socket-proxy-strix strix-runner claude-runner cairn-sidecar

# 3) 安装控制面、启动脚本和主机网关二进制
install -o artex -g artex -m 0755 /tmp/artex-linux-amd64 /opt/artex/artex
install -o artex -g artex -m 0755 <release>/start.sh /opt/artex/start.sh
install -o root -g root -m 0755 /tmp/artex-gateway-linux-amd64 /opt/artex-gateway/artex-gateway
install -o root -g root -m 0755 scripts/artex-sandbox-firewall.sh scripts/artex-claude-egress.sh scripts/artex-strix-sandbox-firewall.sh /usr/local/bin/

# 4) 安装 systemd 单元，按宿主文件执行
install -m 0644 deploy/host/systemd/*.service deploy/host/systemd/*.timer /etc/systemd/system/
install -d /etc/systemd/system/artex.service.d
install -m 0644 deploy/host/systemd/artex.service.d/proxy-bind.conf /etc/systemd/system/artex.service.d/
systemctl daemon-reload
systemctl enable --now artex.service artex-gateway.service \
  artex-sandbox-firewall.service artex-claude-egress.service artex-claude-egress.timer \
  artex-strix-sandbox-firewall.service artex-strix-sandbox-firewall.timer
```

顺序依赖：`docker.service`（以及持久化的 `artex-sandbox` 网络）→ `artex-sandbox-firewall.service`
（`Before=artex.service`）→ `artex.service` → `artex-gateway.service`（`After=artex.service`）。
`artex-claude-egress.timer` / `artex-strix-sandbox-firewall.timer` 每 10 分钟刷新 DNS/规则。
不要启用 `strix-sandbox` 的防火墙 timer 除非你还使用旧独立 Strix 沙箱网络。
`cairn.service` / `cairn-dispatch.service` / `cairn-mcp-http.service` 是独立旧 Cairn 回滚单元，
不在默认 `enable` 列表里；见第 8 节。

**注意**：`artex.service` 基础单元默认 `-proxy 127.0.0.1:8788`；线上用
`artex.service.d/proxy-bind.conf` 替成 `-proxy 172.30.0.1:8788`。没有这个 drop-in 时，
沙箱将无法访问 recording proxy（7788 只有容器网关可见）。这是 v0.3.40+ 的关键线上修复。

## 6. 防火墙 / 出站 scope（当前线上已启用）

1. `artex-sandbox-firewall.service`（`scripts/artex-sandbox-firewall.sh`）：
   - 找出 `artex-sandbox` 的 `br-<id>`；`INPUT` 阻断沙箱到 8787；
   - `DOCKER-USER` 阻断元数据 169.254.169.254、内部 compose 网络和直连绕过；
   - 传入 `ARTEX_SANDBOX_TRANSPARENT=false`（unit 中实际值）；透明网关的 iptables 规则由
     `artex-gateway.service` 自己安装（`ARTEX_GATEWAY_MODE=tun`、`ARTEX_GATEWAY_APPLY_IPTABLES=true`）。
   - 当前可见链：`ARTEX_GW_FWD`、`ARTEX_GW_INPUT`、`ARTEX_GW_NAT`、`ARTEX_GW_MANGLE`、
     `ARTEX_CLAUDE_EGRESS`、`ARTEX_CLAUDE_INPUT`、`ARTEX_STRIX_SANDBOX_FWD/INPUT`。
   - 网关会创建 `artex-tun0`、`ip rule` 优先级 218（`iif br-<sandbox>` → table 218）、
     `172.30.0.1:8788` MITM、`:15001/:15002/:15053`（TCP/UDP/DNS）。不要手动 flush。
2. `artex-claude-egress.service + timer`：`scripts/artex-claude-egress.sh` 解析
   `api.refuseless.com api.anthropic.com` 的 IPv4，仅放行其 TCP 80/443 与沙箱到宿主 8787；
   其他 FORWARD 与 INPUT 一概 REJECT。域名解析变化由 10 分钟 timer 刷新，解析失败时链为空=拒绝。
3. `artex-strix-sandbox-firewall.service + timer`：只对仍使用独立 `strix-sandbox` 网络（非当前
   `artex-sandbox` 主路径）的旧部署做宿主/其他 Docker 网络/元数据隔离。
4. 当前 Strix sandbox 已被迁到 `artex-sandbox`，其容器带 `strix-run-id` label；server 将 label
   映射到 `strix_scans.task_id` 并注入 gateway policy（`server/strix_egress.go`）。验证：
   ```bash
   iptables -S | grep -E 'ARTEX_(GW|CLAUDE|STRIX)'
   ip rule; ip link show artex-tun0
   # 临时 label 容器出现、请求 /api/internal/gateway/policy 见 container_ips；测试后删除。
   ```
   如果 `docker network inspect artex-sandbox` 的 bridge id 变了，三个脚本在重启/定时器时会重新
   计算；不要把 `br-...` 写死在配置里。

## 7. 运行检查（按顺序）

```bash
systemctl is-active artex artex-gateway artex-sandbox-firewall.service \
  artex-claude-egress.service artex-claude-egress.timer \
  artex-strix-sandbox-firewall.service artex-strix-sandbox-firewall.timer
docker ps --format '{{.Names}} {{.Status}}'   # claude-runner / strix-runner / socket-proxy / cairn healthy
curl -fsS http://127.0.0.1:8787/api/health        # {"ok":true}（仅 loopback / SSH 隧道）
docker inspect artex-runners-claude-runner-1 --format '{{.State.Health.Status}}'
docker inspect artex-runners-strix-runner-1 --format '{{.State.Health.Status}}'
docker inspect artex-runners-cairn-sidecar-1 --format '{{.State.Health.Status}}'

# 版本 / 更新 / 登录后检查（artex-admin-password 仅本机 root 读取，不进 git）
python3 - <<'PY'
import json,urllib.request
pw=open('/root/artex-admin-password').read().strip()
def req(m,p,b=None,t=None):
 h={}; b is None or h.update({'Content-Type':'application/json'}); t and h.update({'Authorization':'Bearer '+t})
 r=urllib.request.Request('http://127.0.0.1:8787'+p,data=None if b is None else json.dumps(b).encode(),headers=h,method=m)
 return json.loads(urllib.request.urlopen(r,timeout=30).read() or b'{}')
t=req('POST','/api/auth/login',{'username':'ARTEX','password':pw})['token']
print(req('GET','/api/version',t=t).get('version'))
print(req('GET','/api/update/check',t=t))
PY
```

- 新装空库的首次登录：在 8787 未暴露到公网的前提下打开 `/setup` 设置管理员密码（用户名固定
  `ARTEX`）。先完成 setup 再考虑任何对外访问；不要留下“未初始化但公网可达”的窗口。
  本机操作脚本把密码另外保存在 `/root/artex-admin-password`（0600），不是应用必需文件；
  不要打印或提交它。已有数据库恢复后沿用备份中的密码。
- `/api/update/check` 当前应为 `repo=bz8766666-creator/acs`、`update_signed=true`；已安装
  `v0.3.48` 时 `has_update=false`。`v0.3.49-dev` 为源码 hotfix 版本，不应把它当成公开 Release。
- `api/health` 为 200 不等于公网 8787 可达；本机直连 `relay...:8787` 在云安全组下应为超时/空回复。
- Skill 库当前 1616 个（2026-12-23 清理了 31 个精确重复；备份
  `/root/artex-skills-before-dedupe-20261223T075151Z.tar.gz`）。`/api/skills` 应全为唯一 name。
- `claude_code` 排障：看 `/opt/artex-runners/data/claude/jobs/run-*/stdout.jsonl` 与
  `claude_runs`。若看到 `No conversation found with session ID`，那是旧版 server 自动 resume 了
  另一个 job 的 session（runner 每个 run 有独立 HOME/workspace）。commit `1dca91b` 起不再自动
  resume 历史 session；成功结果才写 `claude_sessions`。`/workspace/.claude-bin` 是任务沙箱里的文件，
  runner 容器自己的 CLI 是 `/usr/local/bin/claude`，不要把两者混为一谈。

## 8. 可选：旧 Cairn 自主扫描回滚（不含在默认装机）

用户明确接受安全回归后，当前服务器还重建了旧 Cairn（**只应作为独立、授权的旧系统**）：

- `/data/cairn+strix`（旧源码 + venv），`/opt/cairn-node`（Node 22.24.0 + Claude Code 2.1.98），
  `/root/.config/cairn+strix`（`api.key`/`dispatch.yaml`/`api.token`/`systemd` 标记），
  `/data/cairn+strix/data/cairn.db`（旧快照；199 个旧 project 全部 `stopped`）。
- units：`deploy/host/legacy-cairn/systemd/cairn.service`、`cairn-dispatch.service`、
  `cairn-mcp-http.service`。启动后 `127.0.0.1:8000`（API）、`127.0.0.1:18899/sse`（MCP SSE）。
- 旧 `cairn-go` 源码加了 `CAIRN_MCP_HTTP_ADDR` 的 SSE 分支，patch 在
  `deploy/host/legacy-cairn/0001-cairn-mcp-sse-http.patch`；编译后的 `cairn-go` 放 `/usr/local/bin/`。
- 旧 Cairn 模型路由已于 2026-12-23 17:51 对齐 ARTEX 的三条 LLM profile：
  `config/refuseless.yaml` routing = `tiny(Qwen)→fast(DeepSeek-fast)→cheap(DeepSeek)`
  （bootstrap/reason/explore/controller）；`cairn-go init --print` 重新生成
  `worker-tiny`/`worker-fast`/`worker-cheap` 三档。旧 Strix 配置也改为
  `default_tier=tiny, standard_tier=fast, deep_tier=cheap`。不要再使用 GLM/Kimi。
  `proj_200` 因每日预算超限保持 stopped，恢复前先确认预算。
- ARTEX MCP 记录 **`CairnLegacy`**（SSE `http://127.0.0.1:18899/sse`）与 `Cairn`（只读快照
  sidecar，id 5）是两回事；`CairnLegacy` 的 18 个工具只授权给 Auto。
- **风险**：这条链路是旧 Python dispatcher 以 root 调本机 Claude CLI worker，不经过 ARTEX
  task_scope、Docker sandbox、透明网关；旧项目要主动 `cairn_project_create` 才会进入 dispatcher。
  不要给它未知/未授权目标。详见 `deploy/host/legacy-cairn/README.md`。

## 9. 备份 / 恢复 / 升级

- 变更前备份：`pg_dump -Fc -d artex` + `tar` `/opt/artex/data` + `/opt/artex/skills`（本次为
  `/root/artex-skills-before-dedupe-20261223T075151Z.tar.gz`，139 MB）；不要漏掉
  `/opt/artex/secrets.key`、`/opt/artex/jwt.key`（单独离线保管，不进普通备份包）。
- 升级控制面只换 `/opt/artex/artex` 并 `systemctl restart artex`，数据库迁移自动跑；升级前保留
  旧二进制（如 `/opt/artex/artex.before-*`）用于回滚。不要对同一 PostgreSQL 启动第二个 AR TEX。
- 正式版本通过 GitHub Release + Ed25519 签名；`selfupdate.Repo` 已固定为
  `bz8766666-creator/acs`（仓库公开）。本地 hotfix 不发 Release，不要误导 `/api/update/check`。
- Runner/Cairn 数据在 `/opt/artex-runners/data`；Cairn 快照另在
  `/opt/artex-imports/cairn-20261222/cairn.db`（SHA-256 `80cd39…a121673`）。

## 10. Mac 无终端访问（SSH 隧道）

- 目标：`http://127.0.0.1:8787/`。不要直接绑定公网 8787。
- 手动排查：`ssh -i ~/.ssh/artex-deploy-ed25519 -p 26948 -N -L 127.0.0.1:8787:127.0.0.1:8787 root@relay-us5.virvm.com`。
- 持久化：`~/Library/LaunchAgents/com.artex.webtunnel.plist` 使用 `/usr/bin/ssh -T -N -L ...`，
  `RunAtLoad + KeepAlive`（本机已验证 kill 后自动重连）；桌面 `ARTEX.webloc` 指向
  `http://127.0.0.1:8787/`。plist 含 `HOME` 绝对路径与 SSH 私钥路径，不提交 Git。

## 11. 已知边界 / 排障

- `ScopeSentry` MCP 仍日志“http 传输缺少 URL”，是空的旧配置，无工具；不影响主链。
- `cairn_service` 旧 read-only sidecar 和旧 Cairn `CairnLegacy` 同时存在时，Auto 可同时看到
  `mcp__Cairn__cairn_list`（只读快照）与 `mcp__CairnLegacy__cairn_*`（旧自主栈）；按名字区分。
- 不要把 `artex` 容器化与主机 service 混跑；本机 PostgreSQL 是本地服务，不是 Docker postgres。
- `docker network` 固定 IP 或 subnet 与 `/etc/artex/artex.env` 的 URL 必须一致；改前先读本手册第 0 节。
- 交互式 **对话/会话**（有 conversation id、没有 task）没有 task_scope 允许名单；其 Bash/WebFetch
  不再被 PreToolUse 的“当前调用未绑定任务”任务范围 hook 拦截。它仍运行在 conversation sandbox，
  WebFetch 仍走 recording proxy，gateway 的 SSRF/blacklist 规则仍生效；task-bound run 的严格
  task_scope 不变。此修复从 backend `e53637b` 起生效。不要把“对话”误当任务去要求 task_scope。
- 若服务起不来：先看 `journalctl -u artex -n 200`、`docker ps -a`、`docker logs <runner>`，
  再查 `/opt/artex/data` 权限、`secrets.key` 32 字节/0600、env 中 token 是否两侧一致。
