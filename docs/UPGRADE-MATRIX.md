# ARTEX 升级/回滚矩阵与硬化基线（T6.1）

本文是部署与升级的权威操作矩阵，补充 [ARCHITECTURE.md](./ARCHITECTURE.md) 的
T6.1 收敛记录。所有版本升级都应先备份，再验证，再保留可回滚路径。

## 1. 部署边界

- **控制面（`artex`）仅支持单实例**。Engine、scheduler、worker pool 与触发器水位
  都在进程内；同一 PostgreSQL 数据库只允许一个控制面进程。启动时获取 PostgreSQL
  会话 advisory lock `7337741012`，第二个实例会直接拒绝启动（日志
  `[instance] refuse to start`）。
- PostgreSQL 重启或锁连接断开时，控制面会关闭自身，避免旧实例继续运行并与新实例
  重叠。**不要**通过增加 `artex` 副本数实现扩容或高可用；HA 需要另行实现 leader
  选举、任务级租约与水位 CAS。
- `cairn-import`、`cairn-retire`、一次性 CLI 与 `cairn-sidecar` 不是控制面实例，
  不受该实例锁限制。`cairn-sidecar` 仅在 `cairn-migrate` profile 中按需启动。
- 不可信的工具执行只应发生在独立 `sandbox` 镜像；控制面与 sidecar 不执行目标
  侧命令。`gateway` 需要 `CAP_NET_ADMIN`/iptables，因此保留 root；它不承载任务
  代码或 ARTEX 密钥。

## 2. 版本来源与升级路径

| 组件 | 版本来源 | 升级方式 | 回滚方式 |
|---|---|---|---|
| Go 控制面二进制 | `go.mod` 的 Go 指令（当前 1.26.12）+ `go.mod` 依赖锁定 | 页面一键更新、手动替换 `artex`，或 `update.sh --upgrade` | `artex.old`/升级标记自动回滚；`update.sh --rollback <snapshot>`；或恢复导入前备份 |
| 前端静态资源 | 随控制面二进制内嵌（`server/webui/dist`） | 随控制面二进制升级 | 随二进制回滚 |
| PostgreSQL schema | `db/migrations/NNNN_*.sql` + `schema_migrations(version,name,checksum)` | 启动时按版本自动应用未执行迁移 | 迁移不回滚；恢复升级前数据库备份 |
| 内置 skills | 构建时嵌入二进制的 `skills/` | 启动时同步到 `skill_dir`（见第 4 节） | 二进制回滚或手动调整；用户修改保留 |
| 控制面镜像 | `Dockerfile`（Debian bookworm-slim） | `./update.sh --upgrade --tag vX.Y.Z` / Compose | `update.sh --rollback` |
| 透明网关镜像 | `Dockerfile.gateway` | 随正式 Release 的 `-gateway` 镜像 | 与对应版本 tag 一起回滚 |
| 沙箱执行镜像 | `Dockerfile.sandbox` | 随正式 Release 的 `-sandbox` 镜像 | 与对应版本 tag 一起回滚 |
| Claude CLI runner | `Dockerfile.claude-runner` + `deploy/claude/versions.json`（固定 CLI 版本） | 随正式 Release 发布镜像；自定义版本按 `deploy/claude/README.md` 构建 | 回退到上一镜像 tag |
| Strix runner | `Dockerfile.strix-runner` + `deploy/strix/versions.json`（固定 Strix commit） | 随正式 Release 发布镜像；自定义版本按 `deploy/strix/README.md` 构建 | 回退到上一镜像 tag |
| Cairn sidecar | `Dockerfile.cairn-sidecar` | 镜像随正式 Release 发布；仅迁移期按 `deploy/cairn/README.md` 启动 | 退役后不启动；证据与快照保留 |
| Strix Kali/AD 工具镜像 | `deploy/strix/kali/Dockerfile`（固定基础镜像 digest） | 按 README 在服务器构建 | 保留旧镜像 tag |
| 备份格式 | `server/system_backup.go` 的 `manifest.json` | 与应用一起升级 | 用升级前的 ARTEX 备份恢复 |
| 自更新签名 | `ARTEX_UPDATE_SIGNING_PUBLIC_KEY` 编译时注入 | 发布流程用 `SHA256SUMS.sig` 签名 | 回退二进制时同样使用旧的签名公钥 |

> `release.yml` 当前自动构建并发布控制面、透明网关、沙箱镜像；runner/sidecar
> 镜像按各自 README 构建，不在该发布任务内自动出镜像。因此这些镜像升级时，应在
> 构建机上额外执行第 6 节的镜像扫描，并记录所用 tag。

## 3. 升级前检查

1. 记录当前版本：`GET /api/version`、当前镜像 tag。
2. 备份：页面「下载备份」（加密备份由 `keys/secrets.key` 解锁；备份不包含
   `keys/` 与 `jwt.key`），并另外备份 `keys/`、`.env`、Compose 文件与 PostgreSQL
   数据卷/导出。
3. 暂停或等待运行中的任务结束；不要在任务运行中升级。
4. 确认 `go.mod`/镜像 tag 来自正式 Release；检查 Release 是否同时提供
   `SHA256SUMS`、`SHA256SUMS.sig`（验证签名后）与目标平台 zip。
5. 保留上一版镜像 tag；Docker 部署不要使用 `latest` 作为唯一回滚点。

## 4. 升级与验证

### 4.1 二进制/页面一键更新

1. 页面更新或发布包更新会先验证 `SHA256SUMS`；如果当前二进制内置了更新公钥，
   还会验证 `SHA256SUMS.sig` 的 Ed25519 签名。
2. 新二进制经 `-h` 冒烟后暂存为 `artex.new`；重启后由 `start.sh`/`start.bat`
   换装。
3. 启动后检查：
   - `/api/health` 返回 `{"ok":true}`，`/api/version` 为新版本；
   - 日志包含 `[instance] singleton lock acquired`（不能出现第二个控制面）；
   - 日志包含内置技能同步摘要；`data/builtin-skills.json` 存在；
   - `schema_migrations` 新增预期版本，且无迁移失败；
   - `/api/update/check` 的 `update_signed` 与当前构建预期一致。
4. 人工覆盖二进制前确认 `artex`、`skills/`、`config.json`、`data/` 的权限；
   新程序目录必须可写（页面更新需要暂存/换装）。

### 4.2 Docker/Compose

1. 更新前保留当前 `.env` 中的 `ARTEX_TAG` 与镜像 tag。
2. 推荐使用 `./update.sh --upgrade --tag vX.Y.Z`；它会先创建部署快照，再改写
   `ARTEX_TAG`、重建控制面，并在健康检查失败时回滚到快照。
3. 手工 Compose 更新时先停止旧控制面，再启动新控制面；不要同时运行两个
   `artex` 容器。确认 PostgreSQL 卷、`./data`、`./keys`、`./skills` 仍挂载到
   原目录。
4. 验证健康、版本、迁移、技能同步与单实例锁。透明网关、沙箱与 runner 镜像
   应与控制面使用同一兼容版本或按各自 README 的升级顺序更新。

### 4.3 自更新签名配置（维护者）

首次启用签名或轮换密钥：

```bash
# 本地生成；stdout 会包含 private_key，务必在受控终端执行并妥善保管。
umask 077
go run ./cmd/release-sign -generate > /tmp/artex-release-keys.txt
# 把 private_key 存入 CI secret、public_key 存入 repository variable 后删除该文件。
```

- GitHub Actions 中设置 **secret** `ARTEX_RELEASE_SIGNING_KEY`（base64 的
  32 字节 Ed25519 seed 或 64 字节私钥）。
- 设置 **variable** `ARTEX_UPDATE_SIGNING_PUBLIC_KEY`（base64 的 32 字节公钥）。
- `release.yml` 的 `prepare` 任务缺失任一配置会失败；`binaries` 会把公钥编译
  进正式程序；`release` 任务生成 `SHA256SUMS.sig` 并随 Release 上传。
- 未内置公钥的历史/开发构建仍只校验 `SHA256SUMS`；从旧构建切到首个签名构建时，
  需要先手动安装或沿用旧更新链路。之后所有更新都必须有有效签名。
- 签名覆盖 `SHA256SUMS` 的**精确字节**；不要手工编辑已签名清单。

## 5. 回滚

| 场景 | 方法 | 注意 |
|---|---|---|
| 二进制升级失败/启动连续失败 | `artex.old` + `artex.upgrade.json` 标记自动回滚；页面「回滚」 | 数据库迁移不回退 |
| Docker 部署 | `./update.sh --rollback <snapshot-id>`（默认快照由 `--upgrade` 创建） | 使用 `--restore-db` 才会同时恢复快照中的 PostgreSQL dump；快照保留旧 Compose/.env/镜像信息 |
| 数据损坏/迁移失败 | 停止控制面，恢复升级前 PostgreSQL 备份与 `./data`/`./keys` | 不要在运行中恢复；恢复后确认 `keys/` 可解锁加密备份/密钥 |
| 技能升级错误 | 回退二进制；未修改的内置技能会随旧二进制同步回旧版 | 用户修改过的技能不会被覆盖；可手工调整 `skill_dir` 或删除后重启重装 |
| 迁移快照/Cairn | `retire-cairn.sh --apply` 创建的 `cairn-retire` 快照用 `./update.sh --rollback <id>` | 数据级回滚需导入前 ARTEX 备份；退役不删除旧快照/证据 |

## 6. 依赖、镜像与发布硬化

- **Go 依赖**：CI 运行 `govulncheck ./...`；当前基线为
  `go 1.26.12`，扫描无已知漏洞。依赖升级后须重新运行。
- **文件系统/依赖扫描**：CI 以 Trivy `fs --scanners vuln` 扫描 `go.mod`、npm
  lockfile 等；High/Critical 且已有修复的漏洞会阻断 CI。Dependabot 每周检查
  Go、web 与 Docker，月度检查技能脚本 npm、Strix Kali Docker 与 GitHub Actions。
- **npm**：`web` 与 `skills/api-recon/scripts` 当前完整 `npm audit` 为 0；
  `shadcn` 仅用于构建期 Tailwind 资源，已放到 web 的 devDependencies。
- **镜像**：正式 Docker 构建阶段执行 `apt-get upgrade -y`（运行时镜像），
  发布工作流构建并用 Trivy 扫描控制面、网关、沙箱、Claude runner、Strix runner
  与 Cairn sidecar 六类镜像；网关/沙箱/runner/cairn 在推送架构镜像后、多架构发布前
  扫描，Critical（`ignore-unfixed`）会阻止后续 `docker-publish`/Release。每个架构
  镜像还生成 CycloneDX SBOM（`artex-*.cdx.json`、`artex-gateway-*.cdx.json`、
  `artex-sandbox-*.cdx.json`、`claude-runner-*.cdx.json`、`strix-runner-*.cdx.json`、
  `cairn-sidecar-*.cdx.json`），由 `release` 随 GitHub Release 发布。自定义
  runner/cairn 镜像仍可在构建机执行：
  ```bash
  trivy image --scanners vuln --severity CRITICAL --ignore-unfixed IMAGE:TAG
  ```
- **基础镜像**：Dockerfile 的构建基础镜像（debian/node/python/golang）固定到
  多架构 OCI digest；`deploy/strix/kali` 的 `BASE` 仍由构建参数传 digest，
  runner/cairn 的版本事实记录在各自 `versions.json`。Dockerfile 的 `apt-get`
  层必须保留 `rm -rf /var/lib/apt/lists/*`；发现 High/Critical 修复版本时先更新
  基础镜像 digest 或 apt 包，再重新发布。
- **Actions**：全部 GitHub Actions 固定到当前 major 的 release commit（保留
  `# vX.Y.Z` 注释），由 Dependabot 跟踪升级；新增 Trivy action 已固定到 commit。
- **构建/测试**：CI 覆盖 `go vet`、actionlint 与
  `scripts/verify_supply_chain.py`（Actions commit、Dockerfile base digest、
  Strix versions digest）、`govulncheck`、Trivy 依赖扫描、Go
  已知良好集、部署/升级/回滚脚本测试、17 个前端测试文件（138 项）、`npm audit`、
  前端静态构建、技能脚本依赖安装/审计/语法检查与 Python 测试、Compose 校验，
  以及全部 Go 包。Go 包分为两个独立任务：
  `go-tests-server`（`./server`）与 `go-tests-other`（其余全部包），各自使用
  全新的 PostgreSQL 数据库；原因是 `server.New` 会恢复数据库中的持久化任务并
  启动运行时循环，共享测试库会让其他包遗留的任务夹具污染 server 测试。不要把
  这两个任务合并回同一个数据库。完整 Go 测试需要真实 PostgreSQL；无
  `ARTEX_PG_DSN` 时相关测试按既有逻辑 skip。

## 7. 安全基线

- 控制面是单实例部署；启动锁阻止第二个实例。不要通过缩放 systemd 单元做水平扩容。
- Auto 平台工具（创建/修改 skill、自定义工具、MCP，删除全局资产）默认进入人工
  审批：拦截规则 `[内置] Auto 平台工具需人工审批`，300s 未决定按拒绝处理。可在
  “系统 → 拦截规则”查看或调整；停用或放宽会降低对 prompt injection 的防护。
- 内置公钥的自更新构建只接受带有效 `SHA256SUMS.sig` 的 Release；签名私钥只放
  GitHub Actions secret，不能进入源码、日志或镜像。
- 备份包含数据库和数据目录，但不含 `keys/`（JWT 签名密钥与加密主密钥）；备份与
  keys 应分开保护，恢复时两者必须配套。备份本身由 `secrets.key` 加密。
- 内置技能同步保留用户修改；`data/builtin-skills.json` 记录内置哈希，API 返回
  每个 skill 的内容哈希。
- CI 阻断项包括 `go vet`、actionlint/供应链 pin 校验、`govulncheck`、Trivy
  HIGH/CRITICAL 依赖扫描、全部 Go
  测试（server 与其余包分库）、前端测试/构建/`npm audit`、技能脚本审计/测试、
  部署脚本测试与 Compose 校验；发布镜像扫描 Critical（`ignore-unfixed`）。
- 不可信命令只在非 root 的 sandbox 镜像执行；控制面与网关保留 root 的原因见各自
  Dockerfile，变更权限模型前需重新评审。

## 8. 已知限制

- 控制面没有 HA/多实例；不要水平扩容。PostgreSQL、gateway、sandbox 的升级与
  控制面保持版本匹配。
- 数据库迁移是单向的；二进制回滚不会反向执行迁移，必须使用升级前备份。
- `release.yml` 的镜像扫描门槛目前为 Critical（`ignore-unfixed`）；High 级别
  作为报告保留，应按升级矩阵在后续发布前处理。
- 自更新签名只对内置了公钥的构建生效；旧构建的首次切换需要人工/旧链路完成。
  轮换公钥前必须确保客户端与签名私钥同时切换。
- 本机旧 Cairn 控制链已退役；旧服务器不存在时，无法在仓库内替代现场验收。
- GitHub Actions 与 Dockerfile 构建基础镜像已固定到 commit/多架构 digest，由
  Dependabot 跟踪升级；但 Compose 使用的运行镜像（Postgres、控制面/网关/沙箱发布
  镜像、runner 标签）仍按 tag 部署。发布 workflow 已为每个架构生成 CycloneDX SBOM
  并随 Release 发布；运行镜像按 digest 部署、来源证明与镜像签名仍属于后续供应链
  加固项。
