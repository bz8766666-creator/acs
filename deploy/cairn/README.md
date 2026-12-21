# Cairn 只读 snapshot sidecar（T5.1）与迁移/退役（T5.2/T5.3）

`cairn-sidecar` 是 ARTEX 的只读 Cairn 迁移适配器，不依赖 Cairn Python 服务：

- `export`：对旧 Cairn SQLite 做一致性快照（`VACUUM INTO`），只读源库，输出单文件
  snapshot + `.sha256`；
- `verify`：校验 snapshot 的 sha256 与表计数；
- `serve`：以 `mode=ro&immutable=1` + `PRAGMA query_only=ON` 打开 snapshot，暴露只读
  MCP 工具 `cairn_snapshot` / `cairn_stats` / `cairn_list` 和只读 REST
  `GET /api/snapshot`、`/api/projects`、`/api/projects/{id}/{table}`；
- 不暴露任何写 API，MCP 只有只读查询工具；没有 ARTEX DB/PG/JWT/master key、无 Docker
  socket、无公网端口；独立 `cairn-internal`（internal）网络。

## 1. 导出快照

```bash
cd /data/acs
# 构建 sidecar 二进制（服务器 Go 容器；或直接用 CI 产物）
docker run --rm -v /data/acs:/src \
  -v /data/acs/.gomodcache:/go/pkg/mod -v /data/acs/.gocache:/root/.cache/go-build \
  -w /src -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 \
  golang:1.26.12-bookworm go build -trimpath -o /src/dist/amd64/cairn-sidecar ./cmd/cairn-sidecar

# 对旧 Cairn 数据库导出只读快照（旧库路径按实际替换；源库只读）
./dist/amd64/cairn-sidecar export \
  --src /path/to/old/cairn.db \
  --out data/cairn/cairn.db
./dist/amd64/cairn-sidecar verify --snapshot data/cairn/cairn.db
```

`export` 不会修改源库；输出目录需要可写。导出后确保 snapshot 文件对容器内 uid 10003
可读（默认 0644 即可）。迁移期需要 `CAIRN_MIGRATION_ENABLED=true`；此时
`scripts/deploy-lib.sh` 才会创建 `data/cairn/` 并生成 `CAIRN_SIDECAR_TOKEN`。默认
`CAIRN_MIGRATION_ENABLED=false`，正常升级/部署不会启动或供给 sidecar。

## 2. 构建并启动（仅迁移期）

官方 Release 会发布 Linux AMD64/ARM64 的 `ruoji6/cairn-sidecar` 镜像；以下手动构建步骤用于离线、使用其他镜像仓库或自定义版本。

sidecar 在 Compose 中属于 `cairn-migrate` profile，默认部署不会启动它。启用步骤：

```bash
# 在 .env 中设置 CAIRN_MIGRATION_ENABLED=true；若尚无 CAIRN_SIDECAR_TOKEN，
# 重新执行一次升级让 deploy-lib 生成（也可手工写入一个随机 token）。
./update.sh --upgrade
docker build -f Dockerfile.cairn-sidecar --build-arg TARGETARCH=amd64 -t ruoji6/cairn-sidecar:latest .
docker compose --profile cairn-migrate up -d cairn-sidecar
docker compose --profile cairn-migrate exec -T cairn-sidecar curl -fsS http://127.0.0.1:8792/healthz
```

`/healthz` 返回 `read_only:true`、`snapshot_available`、表计数与 snapshot sha256。
snapshot 缺失时 sidecar 仍可启动，但 `/api/*` 与 MCP 查询返回 503 / 错误，等导出后
重启即可。

## 3. 只读校验

```bash
TOKEN=$(grep -E '^CAIRN_SIDECAR_TOKEN=' .env | cut -d= -f2-)
docker compose --profile cairn-migrate exec -T cairn-sidecar sh -c \
  'curl -fsS -H "X-Cairn-Token: $CAIRN_SIDECAR_TOKEN" http://127.0.0.1:8792/api/snapshot'
```

- snapshot 文件以只读 bind mount 挂入（`./data/cairn:/data/cairn:ro`）；
- sidecar 进程内打开连接使用 `mode=ro&immutable=1` + `PRAGMA query_only=ON`；
- 不写 WAL/SHM/journal，不在快照目录产生文件；
- 断连/重启 sidecar 不影响 ARTEX 控制面（T5.1 仅提供只读数据面）。

## 4. T5.2 导入（cairn-import）

`cairn-import` 随 ARTEX 发布包/镜像提供，作为一次性命令运行；正常启动 ARTEX 不会
触发导入。它只读旧 snapshot，不写旧库或 sidecar。使用 sidecar 模式前，按第 2 节以
`cairn-migrate` profile 启动 sidecar；也可改用 `--snapshot` 直接读 snapshot 文件。

### 4.1 先 dry-run

旧证据目录需只读挂载到容器（路径按实际旧数据位置替换）：

```bash
docker compose run --rm --entrypoint /app/cairn-import \
  -v /path/to/old/cairn+strix:/legacy:ro \
  artex \
  --evidence-root /legacy \
  --strix-runs-dir /legacy/runs \
  --dry-run --report /app/data/cairn-import-dry-run.json
```

- `--sidecar-url`/`--sidecar-token` 默认读取容器内已有的 `CAIRN_SIDECAR_URL`/
  `CAIRN_SIDECAR_TOKEN`，不要把 token 写在命令行里；非 compose 环境再显式传参。
- 也可改用 `--snapshot /legacy/cairn.db`（需把 snapshot 文件只读挂入，且可用
  `--expect-sha256` 显式锁定哈希）。两者不能同时给。
- dry-run 会读取全部表并按 snapshot 的 sha256/行数校验；报告写入 stdout
  （JSON，同时可 `--report` 落文件），证据缺失/未验证在 `evidence` 计数中体现。
- `--strix-runs-dir` 指向旧 Strix runs 根（其子目录/自身含 run.json）；旧项目由 run
  目录内的 `.cairn-pushed-<pid>.json` 决定，没有标记时用 `--strix-default-project`。
- 证据复制目标默认 `<data>/cairn-import/evidence`（只读 dry-run 不会创建文件夹）；
  `--evidence-dir -` 可关闭复制（此时证据记为 unverified）。

### 4.2 apply 与校验

去掉 `--dry-run` 重跑同一命令即可；建议保留 `--report` 存档。apply 先做完整行数
预检再逐 project 事务写入，重跑时已映射 project 会跳过；证据按 sha256 内容寻址复制，
重复文件只复用不翻倍。可加 `--fail-on-missing-evidence`（缺失时退出码 2）。

导入后检查：

```bash
# 本次执行记录（cairn_import_runs）
docker compose exec -T postgres psql -U "${POSTGRES_USER:-artex}" -d "${POSTGRES_DB:-artex}" \
  -c 'SELECT id, mode, status, source_hash, counts, error FROM cairn_import_runs ORDER BY id DESC LIMIT 5'
# 旧 id 到新对象映射 / 证据记录
docker compose exec -T postgres psql -U "${POSTGRES_USER:-artex}" -d "${POSTGRES_DB:-artex}" \
  -c 'SELECT entity, count(*) FROM cairn_id_map GROUP BY 1 ORDER BY 1'
```

`cairn-import` 的旧数据范围与边界（哪些表不导入、状态映射、task 一律 paused、不自动
生成 `task_scope`）见 `docs/ARCHITECTURE.md` §12.19。要恢复某个导入的 active/stopped
任务，先在 ARTEX 里人工确认并补齐 `task_scope` 再 unpause（T1.2 仍 fail-closed）。
T5.3 退役旧服务前，确认 `cairn_evidence` 中 `status=ok` 且文件已落入 ARTEX
`data/cairn-import/evidence`（或由备份带走）。证据缺失/未验证不会阻止 project 落库；
已映射 project 重跑不会重新解析证据，因此应先 dry-run 确认证据根。确需重导时从导入前
备份恢复，或完整清理该旧项目产生的 task/finding/asset/映射/证据记录后再跑（只删一条
映射会留下孤儿数据）。

## 5. T5.3 迁移校验与退役

发布镜像/包已包含只读校验命令 `cairn-retire` 和主机侧脚本 `scripts/retire-cairn.sh`。
先执行只读检查（不会改服务/配置）：

```bash
./scripts/retire-cairn.sh --check
# 如需核对旧 Strix runs 是否全部导入：
./scripts/retire-cairn.sh --check --strix-runs-dir /path/to/old/strix_runs
```

检查内容：snapshot sha256 与最近成功 apply 导入记录一致、无 running 导入、每个旧
project 都有存活的导入 task、旧 finding 证据引用都有记录且 `cairn_evidence` 文件
存在并校验 sha256；提供 `--strix-runs-dir` 时还会核对每个旧 Strix run 的
`strix_run` 映射及产物证据。报告落在 `data/cairn/retire/`。证据缺失可用
`--allow-missing-evidence` 显式降级为告警；存储文件缺失/损坏始终失败。

确认通过后执行退役（会先创建部署回滚快照，确认提示可用 `--yes` 跳过）：

```bash
./scripts/retire-cairn.sh --apply
```

`--apply` 会：

- 用现有部署快照机制创建 `cairn-retire` 快照（镜像、compose/.env、PG dump）；
- 停止/移除 `cairn-migrate` profile 的 `cairn-sidecar` 容器，保留 `data/cairn` 快照；
- 设置 `CAIRN_MIGRATION_ENABLED=false` 并删除 `.env` 中的 `CAIRN_SIDECAR_TOKEN`；
- 停止/禁用已知旧 systemd 单元（`cairn.service`、dispatch/controller-tick/egress/
  dnsfilter/firewall），移除旧 `cairn-*` 容器与旧 `api.token` 文件；
- 复核旧端口（8000/8899/5353）、旧容器、sidecar 容器与旧 token 文件。

回滚：

- 部署回滚：`./update.sh --rollback <cairn-retire 快照 id>`（恢复退役前镜像/compose/
  `.env`/PG）；
- 迁移数据回滚：恢复导入前的 ARTEX 备份（部署快照里的 PG dump 是导入后的状态）；
- 旧 Cairn 数据快照与迁移证据不删除；如需回滚到旧控制面，仍应遵守“单写控制面”，只在
  离线审计/恢复场景使用。

需人工收尾的项目：旧 systemd unit 文件本身、`/data/cairn+strix/dispatch.yaml` 等旧
配置（脚本只检查不删除）、Mac 侧旧 LaunchAgent/SSH 配置/CLI，以及模型 provider 侧
旧 API key 轮换。旧 `ACS` 源码目录仅作迁移参考，不再作为控制入口。
