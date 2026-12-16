# Cairn 静态代码审计报告

日期：2026-12-15（Asia/Shanghai）
审计对象：`/Users/mac/Desktop/ACS`（Cairn 主仓库）及 `/Users/mac/Desktop/ACS/cairn/cairn`（Python Cairn 包）
对照基线：同仓 `ruoji6/ARTEX`（本地 fork，HEAD `c556195`）及其 `docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md` v5
方法：只做静态代码/配置/文档审计，未启动任何服务、未调用目标、未修改业务代码。所有结论以当前工作树为准；行号来自本次读取时的 `nl -ba`。文中不复制任何密钥值。

> 一句话结论：Cairn 的“图/调度/路由/收据/Strix/隔离”各层已有大量可运行实现，但其实现高度绑定 **Mac→SSH→服务器 claude -p 主控 + Python dispatcher + 本机 worker** 这条旧链路；ARTEX 已有更强的图、资产、证据、审批与沙箱底座。迁移应**继承语义和提示词，不继承进程链**；安全上必须补上 **按任务授权的网络白名单、统一成本账本、模型凭据隔离、Strix 产物归属与目标数据信任边界**。

---

## 0. 关键结论（按风险/决策价值排序）

1. **工作流与权限当前存在硬冲突**：`worker-sandbox` 继续遮蔽 `/run/docker.sock`，`setup-worker-user` 明确不把 worker 加入 docker 组，worker 的 Claude 适配器又禁用了 `strix_scan/strix_pull` MCP；但 worker 的 explore prompt 和 `skills/strix-pentest` 仍教 worker 直接 `./bin/cs scan`。按当前服务端配置，worker 发起的 Strix 扫描不可用（除非另有未入库部署）。证据：`bin/worker-sandbox:16`、`bin/setup-worker-user:48-49`、`cairn/cairn/src/cairn/dispatcher/workers/adapters/claudecode.py:41-49`、`cairn/cairn/src/cairn/dispatcher/prompts/default/explore.md:136-158`、`skills/strix-pentest/SKILL.md:25-41`。
2. **模型凭据并没有做成“worker 专用”**：`ClaudeSettings` 用 `dispatch.WorkerEnv` 写入的是 `cfg.APIKey()` 的主模型 key（`internal/ops/setup.go:120-180`、`internal/dispatch/dispatch.go:77-100`），`setup-worker-user` 把该 settings 复制进 worker HOME（`bin/setup-worker-user:16-20`），`worker-sandbox` 还把 `/root/.claude/settings.json` 设为 644（`bin/worker-sandbox:34-39`）。文件注释断言“worker 专用 token，不是 master key”与代码不符。worker 被目标内容诱导时可把该 key 带到授权目标上。
3. **每日预算口径不可信**：dispatcher 的 `_daily_budget_exhausted` 只读 worker Claude transcript（`cairn/cairn/src/cairn/dispatcher/scheduler/loop.py:928-997`、`costs.py:54-168`）；主控花费虽然通过 `ops.RecordCost` 记为 `costs` 行（`internal/controller/controller.go:488-492`、`cairn/cairn/src/cairn/server/routers/projects.py:496-508`），Strix 花费虽然也记入 `costs/tasks`（`internal/strix/cost.go:63-88`、`internal/strix/scan.go:525-534`），但预算引擎不读 `costs` 表。项目文档已承认主控这一半仍未计入（`docs/AUDIT-2026-12-10-PROGRESS.md:35`）。
4. **“超日预算锁最便宜档”与代码不一致**：`_budget_hard_stop` 在日预算耗尽时直接拒绝非 operator 显式标记的 explore/bootstrap/reason（`loop.py:595-608`、`610-612`、`452-454`），因此 `_min_tier_for` 中“非关键 intent 锁 cheap”的分支（`loop.py:830-849`）正常路径不可达；文档/prompt 的“锁 cheap，关键路径仍可升档”需要重写（`config/refuseless.yaml:119-127`、`prompts/controller.md:208-209`）。
5. **预算超支会被当成失败并升档**：看门狗用 `budget $x/y` 取消任务（`loop.py:1148-1175`），explore 对预算取消返回 `failed`（`tasks/explore.py:127-138`），随后 `_record_task_result` 把 `failed` 计入 attempts（`loop.py:1532-1536`）。这会推高下一轮档位，和“预算止损”目标相反。
6. **失败重试耗尽后 intent 会永久悬挂**：`max_task_attempts` 到上限后只是跳过派发（`loop.py:1401-1432`），intent 仍是 open / executor NULL；而 `complete` 明确拒绝在 open intent 存在时收口（`cairn/cairn/src/cairn/server/routers/projects.py:284-296`），没有自动 stale/blocked 状态。这是 ARTEX 必须继承但需修正的状态机缺口。
7. **收据不是状态机，且 watcher 没接上**：`receipts` 的 update 只校验 status ∈ 五值，不做来源/顺序/终态保护（`cairn/cairn/src/cairn/server/routers/receipts.py:9,46-71`），无 running 超时回收；`SpawnWaitReceipt` 已定义但代码中没有调用（`internal/ops/wait_receipt.go:48-68`），`cairn_engage` 当前也不把项目置 stopped/等待回执（`internal/mcp/server.go:496-545`），与进度文档 `docs/AUDIT-2026-12-10-PROGRESS.md:404-406` 不一致。
8. **旧链路拆除需要“先断写、再迁数据、再删代码”**：旧的 `cs`/MCP/REST 只要 token 还有效，就能绕过 ARTEX 双写 Cairn；必须同时撤销 token、关 SSH 转发、停 systemd timer/dispatch/controller。仅删除 Mac 侧脚本不够。
9. **sidecar 方案少了一个必需组件**：`bin/cairn-mcp` 只是 MCP stdio，所有图操作通过 `api.Do` 打 `http://127.0.0.1:8000`（`internal/api/client.go:23-29`、`internal/mcp/server.go:86-103`）。只有 `cairn-mcp` + bridge 的 sidecar 无法工作，必须同时带 `cairn serve`（或新写只读 API/DB 适配器）；而当前 `cairn serve` 启动时会写 WAL、建表、删回执（`cairn/cairn/src/cairn/server/db.py:206-228`），不能直接挂在只读卷上装“只读”。
10. **Strix 容器网络绕过 Cairn 的 egress/DNS**：进度文档明确承认这一架构级缺口（`docs/AUDIT-2026-12-10-PROGRESS.md:340-343,354`）。ARTEX 必须把 Strix runner 纳入任务网络 allowlist，而不是照搬 Cairn 的“worker uid 防火墙 + 主机代理”部署。

---

## 1. 当前实际架构

### 1.1 控制面：Mac 操作会话 → 服务器 claude -p 主控

- Mac 侧交互式 Claude 是操作员；协议要求 Mac 不对目标发请求，只碰 Cairn API、SSH 和本地文件（`CLAUDE.md:21` 及 §0-§3）。
- `bin/cs` 只执行 Go 二进制（`bin/cs:1-12`）；`cmd/cairn/main.go:128-224` 暴露 `new/hint/intent/steer/up/down/init/migrate/sync/mcp/pull/scan/say/control/tick/engage/egress/dnsfilter/...`。
- `cs say` 调用 `controller.Say`（`cmd/cairn/main.go:950-1000`）。主控本身是服务器上的 `claude -p`：
  - 固定 session 文件：`internal/controller/controller.go:38-64`；
  - 入口机经 SSH 拉起，远端执行 `cd <root> && claude ... --output-format json -p --dangerously-skip-permissions --model <tier> --max-budget-usd <budget*multiplier>`，严格模式追加 `--tools ''`（`controller.go:105-140,325-373`）；
  - 执行面本机（tick/control boot）走 `oneCallLocal`，直接 `exec claude`（`controller.go:254-323`）；
  - session 已存在且 resume 时用 `--resume`，否则 `--session-id`，并清理同 session 的残留进程（`controller.go:143-178,270-274,335-341`）；
  - 主控角色 prompt 是 `prompts/controller.md`，`Boot` 首轮注入（`controller.go:522-533`）；prompt 要求“10 层拆解、8 层缺口、hint/steer/watch、Strix 调度”等。
- 主控模型不是常驻档位，按 `routing.controller` 阶梯逐级尝试；判拒答/自评不足/空回复时升下一档（`internal/controller/controller.go:22-31,394-423,448-519`；`config/refuseless.yaml:51-53`）。
- 主控互斥：进程内有本地 flock，跨机另有 DB 租约 `ControllerLockWait` + `/controller/lock`（`internal/ops/controller_lock.go:36-100`；`cairn/cairn/src/cairn/server/routers/controller_lock.py:15-40`）。
- 半常驻唤醒：服务器 `cairn-controller-tick.timer` 每 10 分钟跑 `cairn-go tick`（`docs/systemd/cairn-controller-tick.timer:4-11`、`cairn-controller-tick.service:7-11`）。`Tick` 用 facts/intents/hints 内容指纹判断图是否变化，另有 600s 冷却、每日 24 次唤醒上限、flock 与“补资产缺口 intent”（`internal/controller/tick.go:18-20,95-205,209-250`）。它只负责唤醒主控，不做 10 层代码级拆解。

### 1.2 图与 API：Cairn serve

- `cairn serve` 是 FastAPI，默认 `127.0.0.1:8000`（`cairn/cairn/src/cairn/cli.py:16-39`）；systemd 以 `User=cairn` 启动并传 `/data/cairn+strix/data/cairn.db`（`docs/systemd/cairn.service:8-12`）。
- 数据是 SQLite，默认路径 `~/.local/share/cairn/cairn.db`（`server/db.py:8`），但 systemd 用显式 `--db-path`（`docs/systemd/cairn.service:12`）。核心表：`projects/facts/intents/intent_sources/hints/assets/asset_links/findings/counters/receipts/tasks/controller_locks/costs/tool_calls/scoped_counters`（`server/db.py:12-203`）。
- API 安全骨架：Host 白名单 + `X-Cairn-Token`（`server/app.py:78-146`）；master token 从 env 或私有目录读取/生成（`app.py:41-57`）；按项目 HMAC scoped token 只读/写本项目（`app.py:25-38,130-146,180-195`）；4MiB 请求体上限和 POST/PUT/PATCH 必须有 Content-Length（`app.py:89-105`）；Web UI 的 token 由根页面注入（`app.py:160-174`）。
- `cairn-mcp`（Go）和 Python server 不是同一个进程：MCP 通过 `internal/api` 调 `127.0.0.1:8000`（`internal/api/client.go:23-29,101-156`）。这点决定 sidecar 必须带 serve。

### 1.3 MCP 工具面

- 实际 18 个工具：`cairn_up/down/check/status/project_create/project_status/graph/asset/probe/hint/intent/strix_scan/strix_pull/cairn_receipts/cairn_wait_receipt/cairn_engage/cairn_watch/cairn_steer`（工具注册见 `internal/mcp/server.go:117-598`；`prompts/controller.md:5` 也写“18 个”）。
- `requireScope` 按 `CAIRN_MCP_PROJECT` 限制项目（`internal/mcp/server.go:61-73`）；Strix 的 per-run MCP 环境变量由 `StrixMCPForProject` 写入（`internal/ops/setup.go:189-233`），扫描结束删除（`internal/strix/scan.go:475-481`）。
- worker 的适配器禁用控制面 MCP（`cairn/cairn/src/cairn/dispatcher/workers/adapters/claudecode.py:38-49,85`）；agent prompt 也提醒 worker 不要读 `/data/cairn+strix` 源码（`cairn/cairn/src/cairn/dispatcher/prompts/privacy.md`、CLAUDE worker 段）。
- `cairn_probe` 有 SSRF 防护（解析后检查私网/回环/链路本地/CGNAT，`internal/mcp/probe.go:19-67,74-149`），每次调用写 probe 审计日志（`internal/mcp/probe.go:160-204`）；但“≤2 条”只是超限警告，不是硬拒绝（`internal/mcp/server.go:277-283`）。
- 文档/注释的旧工具数：`internal/mcp/server.go:1` 写“14 个”，`claudecode.py:39-40` 写“14 个”，`README.md:67,271` 写“16 个”；均与当前 18 个不符。

### 1.4 dispatcher / worker / 任务类型

- `cairn dispatch --config ~/.config/cairn+strix/dispatch.yaml` 每 3 秒循环（`cairn/cairn/src/cairn/cli.py:42-68`；`loop.py:138-169`；`config/dispatch.yaml:8`）。
- 任务类型固定三种：`bootstrap`、`reason`、`explore`（`cairn/cairn/src/cairn/dispatcher/config.py:13`；`server/db.py:141-161`）。
- worker 是 `claudecode` 适配器，执行参数显式带 `--session-id/--model/--max-budget-usd`（`claudecode.py:51-102`）；`--disallowed-tools` 禁止控制面 MCP（`claudecode.py:41-49,85`）。worker 由 dispatcher 以本地子进程启动（`runtime/local_backend.py:52-107`；`runtime/local_process.py:50-61`）。
- 默认调度策略：优先运行已活跃项目，再考虑 idle 项目；同时受 `max_workers`、`max_running_projects`、`max_project_workers` 限制（`loop.py:250-329`；`config/refuseless.yaml:98-140`）。
- 任务生命周期：
  - 首次项目：bootstrap intent（creator=`dispatcher.bootstrap`）→ dispatch（`loop.py:424-450,528-593`；`tasks/bootstrap.py`）。
  - 之后：reason 在“图内容变化/新 hint/薄层集合变化/队列空”等触发时运行（`loop.py:1080-1137`、`graph_signal.py:48-110`）；unclaimed intent 由 explore worker 执行（`loop.py:330-422`）。
  - Explore 失败/超时会进入同 session 的 conclude 回退（`tasks/explore.py:257-405`，prompt `explore_conclude.md`），conclude 会把本轮命令历史喂回模型（`tasks/explore.py:314-325`、`prompts/default/explore_conclude.md:27-39`）。
- 规划空转防护：图指纹用 facts id+description 的 blake2b（`graph_signal.py:48-60`）；`thin_layers` 统计 8 类 fact 层且样本少于 12 不计算（`graph_signal.py:29-46,78-91`）；`noop_streak` 使下次触发需要更多新 fact（`loop.py:1113-1125`、`1250-1263`）；hint/薄层变化不受退避（`loop.py:1122-1133`）。

### 1.5 模型档位、路由与预算（概览；完整语义见第 4 节）

- 六档模型与价格：`config/refuseless.yaml:7-30`；routing：`bootstrap: [tiny, fast, cheap, balanced, strong]`、`reason: [tiny, fast]`、`explore: [tiny, fast, strong]`、`controller: [cheap, balanced, strong]`（`config/refuseless.yaml:45-53`）。
- Go 从配置生成 dispatch.yaml，并为每个路由档位生成一个 `worker-<tier>`，按任务类型绑定；`max_running` 取 `cairn.max_workers`（`internal/dispatch/dispatch.go:103-193`）。
- worker 侧 `CAIRN_TASK_BUDGET_USD` 与 `CAIRN_BUDGET_MULTIPLIER` 被写入 env（`dispatch.go:93-99`）；Claude 适配器将真实美元预算乘倍率后传给 `--max-budget-usd`（`claudecode.py:69-85`）；dispatcher 还通过 transcript 真实花费杀超预算任务（`loop.py:1139-1175`）。
- 主控每次调用有默认预算/时限：`cs say` 默认 0.6 / 600s（`cmd/cairn/main.go:950-966`）；probe 压到 $0.15 / 180s（`controller.go:448-457`）；tick 用 $0.15 / 300s（`tick.go:185`）。

### 1.6 回执与盯梢

- `receipts` 表：`id/project_id/kind/intent_id/status/detail/error/result/created_at/updated_at`（`server/db.py:127-139`）。状态集合为 `accepted/running/succeeded/failed/cancelled`（`server/routers/receipts.py:9`）。
- 主控/人/operator 创建 intent 时自动建 `kind=intent` 的 accepted 回执（`server/routers/intents.py:55-64`）；dispatcher 在派发时置 running，任务结束按 outcome 置 succeeded/failed/cancelled（`loop.py:1485-1505`）；Strix 在 Scan 开始/结束更新回执（`internal/strix/scan.go:143-155`）。
- 启动清理保留 30 天/项目最多 500 条回执（`server/db.py:217-223`）。没有状态迁移校验、超时回收、死信/重试语义；`SpawnWaitReceipt` 当前无调用。
- `cairn_watch` 是轮询快照：每 5 秒比较 facts/intents/hints/status，出现新 fact/intent/concluded/hint 数量增长或项目状态跃迁就返回；超时返回 `quiet:true` 及 open intents（`internal/report/watch.go:46-105`；MCP 侧 timeout 10-600s，默认 120，`internal/mcp/server.go:548-572`）。
- “quiet 连续两次必须 steer/换方向”只在 `CLAUDE.md` 和 `prompts/controller.md:110` 等提示词里；代码中没有 quiet 计数/自动止损。

### 1.7 Strix 链路

- 扫描执行有两种路径：入口机 `scanRemote` 通过 SSH 在服务器跑 `./bin/cs scan`；服务器本机 `scanLocal` 起 `.venv/bin/strix -n ... --instruction-file brief --max-turns ... -m ...`（`internal/strix/scan.go:267-380,382-541`）。MCP `strix_scan` 默认 `StartDetached`（setsid，立即返回 pid/log/receipt），`wait=true` 才同步（`internal/mcp/server.go:336-396`；`internal/strix/scan.go:611-685`）。
- 产物回灌：`Pull` 读取 SARIF/notes/coverage，写 hints，对 critical/high 额外开 intent；标题先去 `[P0]/[KEY]` 再按 severity 加 `[CRITICAL]`；按 run+project 状态文件去重，并加 flock（`internal/strix/pull.go:114-283`，`parse.go:327-387`）。`coverage.json` 的 `ruled_out/no_issue_found` 作为 `[strix:coverage]` hint 回灌（`internal/strix/parse.go:220-270`）。
- 限流/复用：同 target DSH 6h 复用（`internal/strix/scan.go:33-67,157-179`）；每项目每日最多 6 次扫描（`internal/strix/scan.go:205-209`；`internal/strix/ledger.go:25-59`）；按 target/spec/target-list 组合取 flock（`internal/strix/lock.go:15-73`）；Strix 预算 = `strix.max_budget`（默认 2.0），档位 quick=cheap / standard=balanced / deep=strong，轮数 60/120/200（`config/refuseless.yaml:54-81`；`internal/strix/scan.go:215-265`）。
- 成本：读 run.json 的 llm_usage，按档位价表折 USD，以 `task_type=strix_scan` 记入 `tasks/costs`（`internal/strix/cost.go:1-88`）；但该成本未进入 dispatcher 日预算（见 §4.3）。
- 隔离现状：Strix 容器走 Docker bridge；Cairn 的 egress 是主机 uid 规则，仅覆盖 `cairn-worker`，Strix 容器流量不过 egress/DNS（`docs/AUDIT-2026-12-10-PROGRESS.md:340-343,354`）。

### 1.8 数据/证据/资产/漏洞（Cairn 自有）

- `projects/facts/intents/hints` 是主模型；`origin`、`goal` 是特殊 fact id（`server/routers/projects.py:84-128`；`services.py:196-210`）。
- 资产：`assets` 六类（root_domain/subdomain/ip/service/app/endpoint），`UNIQUE(project_id,dedupe_key)`，`asset_links` 锚定 intent/fact/finding/hint（`server/db.py:74-98`；`services.py:20-52,111-165,395-454`）。
- 覆盖账本把“有锚定/产出 fact”区别于“提到过”（`services.py:421-454`）；资产缺口由 `AssetGaps` 计算 root 未展开与 service 无 endpoint（`internal/ops/backfill.go:281-319`）。
- findings 有 `open/verified/false_positive/fixed/retest_pending/wontfix` 状态，retest 会开一条新 intent（`server/routers/findings.py:46-103`）。这些被 ARTEX 更完整的 findings/traffic/evidence/retest 体系覆盖，见 §3。

### 1.9 部署、密钥与进程托管

- systemd：`cairn.service`（serve，User=cairn）、`cairn-dispatch.service`（dispatcher，User=root）、`cairn-controller-tick.service`（tick，User=root）、`cairn-egress.service`、`cairn-dnsfilter.service`、`cairn-egress-firewall.service`（`docs/systemd/*`）。
- 密钥位置：模型 key 私有路径 `~/.config/cairn+strix/api.key`，env/私有优先（`internal/config/config.go:212-229`）；dispatch.yaml 含模型 token，生成到私有目录 0600（`internal/dispatch/dispatch.go:195-208`；`internal/ops/setup.go:64-75`）；API 控制 token 在 `api.token`（`server/app.py:41-57`；`internal/api/client.go:33-60`）。
- **目录并不统一**：serve/egress/dnsfilter 用 `/var/lib/cairn/.config/cairn+strix`（`docs/systemd/cairn.service:11`、`cairn-egress.service:11`、`cairn-dnsfilter.service:10`），dispatch/tick 用 `/root/.config/cairn+strix`（`cairn-dispatch.service:12`、`cairn-controller-tick.service:9`）。代码层没有共享/同步 `api.token`；dispatcher 生成 scoped token 时读 `/root`（`runtime/local_backend.py:74-83`），server 校验时用 `/var/lib`（`app.py:63-68`），若运维没有做软链/复制，scoped token 会全部 401。这是一个需要先用现场配置确认的部署风险。
- Go 二进制不随 `push-docs` 下发：`bin/push-docs:10-82` 文件清单里只有 Python/docs/脚本，没有 Go 源码或产物；Go 改动需要 `scripts/build-go.sh` 单独构建并安装（`scripts/build-go.sh:18-24`；`docs/AUDIT-2026-12-10-PROGRESS.md:61` 明确记录“push-docs 不同步 Go 代码”）。
- 本地目录 `config/dispatch.yaml` 存在真实 `ANTHROPIC_AUTH_TOKEN`（`config/dispatch.yaml:34`，本报告不复述密钥），虽然被 `.gitignore:3` 忽略，但它位于仓库工作树、权限 644（`ls` 观察），不应继续保留；其 `workspace_root` 仍是旧 Mac 路径（`config/dispatch.yaml:21`）。

---

## 2. 能力清单与成熟度评估

评级口径：
- **已验证**：有源码/测试或文档中的生产实测数据（文档会注明 sample）。
- **可用但有缺口**：核心路径存在，特定安全/预算/状态机缺口已在下方指出。
- **未接线/半成品**：代码存在但没被生产配置调用，或只有一部分。
- **死代码/过期**：当前路径不可用或引用了已删除模块。

| # | 能力 | 主要位置 | 成熟度判断 |
|---|---|---|---|
| 1 | Fact/intent/hint 图 + SQLite REST | `cairn/cairn/src/cairn/server/db.py:12-203`；`routers`；`docs/AUDIT-2026-12-10-PROGRESS.md:382-396` | **已验证**。有 pytest 覆盖（当前源码 17 个 Python 测试文件、142 个 test 函数；文档最后一次记录 141 passed，`docs/AUDIT-2026-12-10-PROGRESS.md:392`）。生产有 proj_007/008 实测（`docs/AGENTS.md:10-26`）。 |
| 2 | 资产图/锚点/覆盖/缺口 | `server/db.py:74-98`；`services.py:111-165,395-454`；`internal/ops/backfill.go:281-319` | **可用但有缺口**。资产层级较浅（无端口/技术栈/父子语义的强类型），但概念闭环；ARTEX 原生资产模型更完整（`ruoji6/ARTEX/db/schema.sql:40-120`）。 |
| 3 | Findings/复测 | `server/db.py:100-115`；`routers/findings.py:24-103` | **可用但较浅**。状态机简单、无证据正文、无流量绑定；ARTEX findings/retest/evidence/traffic 明显更强（`ruoji6/ARTEX/db/schema.sql:1181-1250`；`evidence/store.go:1-80`）。 |
| 4 | REST 认证/Host 白名单/scoped token | `server/app.py:25-146,180-195` | **已验证/较成熟**。有 pytest 认证测试；Scoped token 限制路径前缀和写操作。仍依赖单机 token 文件，且存在 §1.9 的私有目录分裂风险。 |
| 5 | MCP 工具面（18 个） | `internal/mcp/server.go:117-598` | **可用**。只有 `server_test.go` 的工具集基线测试；控制面工具齐全（receipt/watch/steer/asset/probe），但部分工具语义有漂移（见 §4、§7）。 |
| 6 | 主控 claude -p（严格模式、固定 session、阶梯） | `internal/controller/controller.go`；`prompts/controller.md` | **可用但有测试盲区**。controller 仅有 4 个单测（session、marker、parse），tick/SSH/lease 链路无对应单测；生产使用记录有限。该能力整体将退役，但“阶梯/拒答升档/固定会话记忆”的语义要移植。 |
| 7 | Tick 半常驻唤醒 | `internal/controller/tick.go`；systemd timer | **可用/半成品**。有图指纹、冷却、每日 cap、flock；测试缺失。tick 与主控共用 prompt/工具，且依赖 `cs say` 相同执行面。 |
| 8 | dispatcher 调度 | `dispatcher/scheduler/loop.py`；`tasks/*` | **已验证的核心**。有 25 个 scheduler 测试、8 个 worker task 测试、6 个 retry backoff 测试等；生产 900+ intent 经验数据（README/AGENTS）。但状态大量在内存（`loop.py:99-116`），重启清零；预算/收据语义有缺口。 |
| 9 | 档位路由（失败升档/成功回档） | `loop.py:680-849,1496-1570`；`config/refuseless.yaml:45-53` | **可用但状态不持久**。语义清楚，成功删除 attempts、非 failed 不升档；但 attempts/retry/breaker/checkpoint 全在进程内，重启即重置（`loop.py:99-116`）。 |
| 10 | 预算/止损 | `loop.py:595-608,810-960,1139-1175`；`costs.py`；`config/refuseless.yaml:111-140` | **部分可用；存在口径错误**。任务级预算能杀任务，但预算超支升档、日预算不读 costs、非关键 pin 分支不可达；结果见 §4.3。 |
| 11 | 402 账单熔断 | `loop.py:55-59,1470-1483`；`tasks/common.py:52-62` | **可用**。3 次 402 后停 300s，但只在 dispatcher 内存；重启丢失，且 402 不计入 attempts（`loop.py:1529-1532`）。 |
| 12 | reason 图指纹/薄层/退避 | `graph_signal.py`；`loop.py:1080-1137,1225-1272` | **已验证**。有测试（`test_scheduler_logic.py:47-111,439-503`）；对空转的针对性修复有实测（`docs/AGENTS.md:369-395`）。 |
| 13 | Strix scan/pull/reuse/锁/台账/成本 | `internal/strix/*.go`；`skills/strix-pentest` | **Strix 主体可用**；worker 发起路径与权限冲突；`scanLocal` 用全局 `LatestRun`，并发不同 target 时有归属错配风险（`scan.go:513`；`pull.go:114-151`）；Pull 接受任意 run 目录，未按任务校验归属（`pull.go:125-151`）。 |
| 14 | 回执/等待 | `server/routers/receipts.py`；`internal/mcp/server.go:417-494`；`internal/ops/wait_receipt.go` | **半成品**。表/CRUD/等待有，但无状态机约束、无超时回收、`SpawnWaitReceipt` 未接线、`cairn_engage` 未实现文档宣称的 stop/wait 闭环。 |
| 15 | Watch/Steer | `internal/report/watch.go`；`internal/ops/steer.go`；`server.go:548-598` | **有但语义不完整**。watch 是轮询 diff；steer 的 tier/budget/timeout 是全局配置，不是项目级（见 §4.4）。 |
| 16 | egress/DNS/firewall/worker 隔离 | `internal/egress`、`internal/dnsfilter`、`bin/setup-worker-*`、`bin/worker-sandbox` | **可用但有已知洞**。agent uid 防火墙、CONNECT/HTTP scope、私网拦截、DNS 过滤、审计日志都有；但 scope 只信 origin fact（egress 忽略 assets，`egress.go:51-54`），DNS 则读 assets（`dnsfilter.go:120-131`），文档声称同一判据不成立；Strix 网络绕过（§1.7）；worker 仍拿到模型 key（§0.2）。 |
| 17 | 隐私/不可信数据提示词 | `dispatcher/prompts/privacy.md`；`prompting.py:8-15`；Strix `system_prompt.jinja:14-21`；`brief.go:100` | **提示词层可用**。每个 worker prompt 自动追加 privacy.md（`prompting.py:12-15`）；但无结构化信任边界，Strix finding 标题/note 仍可进 hint，报告 sanitizer 在 Go `Show` 中只覆盖 facts/hints（`report.go:84,94,106,112`）。 |
| 18 | probe / SSRF 防护 | `internal/mcp/probe.go` | **已验证**。有单测（`probe_test.go`）和 SSRF 规则；限额只是警告。 |
| 19 | 技能（fund/admin-db/defi/crosschain/strix） | `skills/*/SKILL.md` | **内容有价值，验证样本小**。fund-target 基于 2 项目；defi/crosschain 明示 sample=0（`skills/defi-protocol/SKILL.md:1-5`、`crosschain-bridge/SKILL.md:1-5`）；应作为 ARTEX Skill 移植，并保留样本量标注。 |
| 20 | 容器 worker / codex/pi/mock 适配器 | `dispatcher/runtime/containers.py`；`workers/adapters/*` | **休眠**。生产 Go 生成的 dispatch.yaml 固定 `execution: local`、worker type `claudecode`（`internal/dispatch/dispatch.go:166-190`；`config/dispatch.yaml:2-10,24-25`）；healthcheck 也被置 disabled。 |
| 21 | 旧 Mac 侧辅助 | `bin/watch-server`、`bin/push-docs`、`bin/mirror-runs` | **部分死代码**。`bin/watch-server:9-10` 仍 `sys.path.insert(... "lib")` 并 `import core`，而 `lib/` 已删除（`bin/cs:2`）；该脚本当前必然失败。 |
| 22 | 旧文档/操作协议 | `CLAUDE.md`、`README.md`、`docs/AGENTS.md`、`docs/SERVER.md` | **大量过期**，见 §7。 |

---

## 3. 与 ARTEX 重叠能力逐项对比与处置

ARTEX 基线（本地 fork）：原生 `agents`（goals/main/planner/worker/assistant）、exploration graph、assets、findings/evidence/traffic、MCP server、Skills、task schedule/triggers、worker pools、LLM profile failover、sandbox 与 recording proxy 等。ARTEX 的 v5 方案已明确以 ARTEX 为唯一宿主/控制面/事实源、Cairn 为迁移期 sidecar（`ruoji6/ARTEX/docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md:14-31,484-535`）。

| Cairn 能力 | ARTEX 现有对应 | 处置 | 说明/证据 |
|---|---|---|---|
| projects/facts/intents/hints 图 | `explorations` + `exploration_nodes(kind=begin/goal/intent/fact/finding/hint/digest)` + `exploration_edges` + anchors | **保留为 sidecar 数据兼容；代码退役** | ARTEX 节点类型/状态约束见 `ruoji6/ARTEX/db/schema.sql:170-282`；比 Cairn 多优先级、血缘、锚点、soft delete。迁移后 Cairn 图只读。 |
| assets/asset_links/coverage | `assets`（六类、更丰富字段、跨任务共享）+ `task_scope` | **只迁移数据；退役 Cairn 实现** | ARTEX 资产 schema `db/schema.sql:40-120`；`task_scope` `db/schema.sql:763-795`。Cairn 的 `asset_links` 可映射到 `exploration_anchors`。 |
| findings/retest | ARTEX findings + finding_retests + evidence + traffic | **退役 Cairn finding 实现；迁移历史** | ARTEX `db/schema.sql:1181-1250`、`evidence/store.go`、`server/finding_workflow.go` 远强于 Cairn 的 `findings` 表。 |
| REST/MCP 控制面 | ARTEX `/api` + `/mcp` + MCP tool whitelist + `mcp_audit_log` | **直接退役**（Cairn MCP 只可作 sidecar 只读桥）；新增 ARTEX 工具按 v5 | ARTEX MCP 现有工具/权限：`ruoji6/ARTEX/server/mcp_server_tools.go:42-160`；计划扩展资产/intent/goal/steer/receipts/strix/probe（plan:361）。 |
| 主控 claude -p 会话 | ARTEX MainAgent/Planner + Engine 事件调度 + triggers/plan heartbeat | **代码退役；提示词/方法论移植** | 计划 §8B（plan:518-535）：不保留常驻 controller，只保留 ARTEX Agent/Skill；主控“10 层拆解/按能力派活/纠偏”迁到 Agent prompt + `cairn-10-layer`/`strix-pentest` Skill。 |
| tick 半常驻唤醒 | ARTEX Engine triggers + `plan_heartbeat_seconds`；`server/manager.go:2453-2535` | **代码退役；保留“图变化触发/空转退避/资产缺口”思想** | ARTEX 已有 graph 变化触发与 planner 心跳，但 `plan_heartbeat` 默认 600s、无 Cairn 的每日 planner wake cap（`db/schema.sql:559-560`；`server/orchestration.go:281`）。建议合并 tick 的冷却/上限和 reason 的 noop 退避。 |
| dispatcher 调度（bootstrap/reason/explore、leases、重试、并发） | ARTEX Engine/worker pools、task lifecycle/no-result/timeout、worker 槽位 | **代码退役；状态机语义移植** | ARTEX 已有更强并发/生命周期（`server/engine.go:94-190`、`engine_workers.go`、`engine_timeout.go:214`），但缺“按 intent 的模型失败计数 + 档位”与“每日美元预算”。 |
| 模型档位路由（tiny→max，失败升档/成功回档） | LLM Profile + `task_llm_profiles` 故障转移 + `llm_profile_health`（仅额度故障轮转） | **移植为 ARTEX 原生路由策略** | ARTEX 现有 `current()` 只在 profile chain 内按 quota 耗尽轮转（`server/task_llm.go:123-160,286-288`）；v5 明确其不是档位升级（plan:72-86）。 |
| 单轮/单日预算、成本止损 | ARTEX 只有 token/time/turn/no_result 预算与 `llm_usage` token 账本 | **移植并统一账本** | ARTEX `llm_profiles` 无价格字段（`db/schema.sql:363-409`），`llm_usage` 无 USD（`db/llm_usage.go:15-48`），`tasks` 无预算字段（`db/schema.sql:506-545`）。 |
| receipts/watch | ARTEX 有 task 状态、SSE/activity、get_task 轮询；**没有 receipts** | **移植为新 `integration_runs` + wait/watch API** | plan:389-420 已列出 `integration_runs/artifacts`；但当前 ARTEX 代码无 receipt 表/接口。 |
| Strix 调度/回灌 | ARTEX 当前未集成 Strix（仓库中无 `strix` 运行器；只有 Skill 文件） | **移植，并在 ARTEX 重新实现 runner** | plan:519-531；ARTEX 需补 runner/MCP、复用/锁/日限/SARIF/coverage/成本/产物归属。 |
| probe | ARTEX 有 webfetch 工具但无 Cairn 式 `cairn_probe` 对外工具 | **移植核心能力**（SSRF 防护、审计、限额） | Cairn `probe.go` 可作为 ARTEX 工具/任务工具实现；ARTEX MCP 工具白名单当前不暴露 probe（`server/mcp_server_tools.go`）。 |
| egress/DNS/firewall/worker 隔离 | ARTEX container sandbox + toolguard + SSRF guard + egress blacklist + transparent DNS + intercept/guard | **不移植 Cairn 的脚本；移植“默认拒绝的授权 scope 白名单”与审计语义** | ARTEX 目前是黑名单/SSRF，`task_scope` 不强制网络；RoE scope 已移除（`ruoji6/ARTEX/guard/guard.go:4`；README.md:447）。见 §5。 |
| 隐私/不可信数据处理 | ARTEX MCP 工具文案有 untrusted note（`server/mcp_server_tools.go:25-30`），但无 Cairn privacy.md 等价系统级规则 | **移植策略到 ARTEX Agent prompts/Skills；加结构化信任边界** | Cairn `dispatcher/prompts/privacy.md:1-8`；Strix `system_prompt.jinja:14-21`。 |
| skills 内容 | ARTEX 已有 Skill 子系统，但只有 playwright/api-recon/scopesentry | **移植 5 个 Cairn Skill** | `skills/*/SKILL.md`；注意样本量声明，别把经验当行业定律。 |
| `cs` CLI / SSH 隧道 / 旧配置生成 | ARTEX Web/REST/UI/运维 | **退役** | plan §8A.1（plan:488-498）：不再有 Mac→服务器控制链。 |
| 容器 worker/codex/pi/mock | ARTEX 自己是多运行器架构 | **退役 Cairn 侧** | 当前生产 dispatch 已固定 local/claudecode（`internal/dispatch/dispatch.go:166-190`）。 |

### 3.1 “直接退役 / 移植 / 保留 sidecar”结论

- **直接退役（不搬实现）**：Go controller/SSH 主控唤起、`cs` 控制命令、Mac→服务器控制隧道、Cairn MCP 控制面、Python dispatcher/runtime、Cairn worker sandbox/egress/DNS/firewall 部署、Cairn REST server（迁移后）、Cairn `docs` 中的旧操作协议。
- **移植到 ARTEX（搬语义/代码片段）**：
  - 路由/预算/失败计数/关键路径/停止条件；
  - receipt/watch 状态机；
  - reason 图指纹、thin-layer、noop 退避、资产缺口 intent；
  - Strix runner 的 scan/pull/reuse/lock/ledger/coverage/SARIF/cost/budget；
  - probe SSRF 防护与审计；
  - 提示词/技能：10 层拆解、gate-first、500/700/900 时间预算、纠偏六景、Strix 用法、隐私 policy。
- **保留为 sidecar 数据兼容**：Cairn SQLite 数据库/证据目录 + 只读 MCP/API（仅迁移期），迁移完成后退役；不能继续作为可写控制面。
- **不保留**：Cairn 独立路由配置、独立 dispatcher、常驻主控 session、Mac 侧模型 key/路由（plan:533-535）。

---

## 4. 智能路由与主控调度的完整语义（供 ARTEX 继承）

### 4.1 数据与状态

**配置数据（Cairn）**
- 模型/价格/倍率：`config/refuseless.yaml:7-30`；档位顺序就是路由顺序。
- 任务路由：`config/refuseless.yaml:45-53`。
- dispatcher 运行参数：`config/refuseless.yaml:98-140` + Go 生成的 dispatch.yaml（任务超时/并发/价格/worker env；`internal/dispatch/dispatch.go:160-193`）。
- 单轮预算：`config/refuseless.yaml:111-118`；代码默认在同文件/`internal/config/mutate.go:96-108`。
- Strix 预算/档位/轮数/复用/日限：`config/refuseless.yaml:54-81`。
- egress/DNS：`config/refuseless.yaml:82-91`。
- 主控严格模式：`config/refuseless.yaml:93-97`；`ControllerStrict` 读取见 `internal/config/config.go:310-311`。

**运行时状态（全部在 dispatcher 内存，重启丢失）**
- `task_attempts`（失败计数）、`task_retry_until`（退避截止）、`worker_unhealthy_until`、`worker_rejected_until`、`reason_checkpoints`、`_daily_spend_cache`、`_billing_streak`、`_billing_breaker_until`、`project_cursor`：`loop.py:99-116`；`reason_checkpoints` 结构 `models.py:31-44`；图 checkpoint 更新 `loop.py:1225-1272`。
- 固定的 controller 状态文件：`controller.session`、`controller.lock`、`controller_tick.json`（`internal/controller/controller.go:38-40`；`tick.go:36-39`）。
- Strix 状态：`logs/scan-ledger.jsonl`（每日次数）、`runs/strix_runs/.locks/*.lock`（flock）、`run/.cairn-pushed-<pid>.json`（回灌去重）；`ledger.go:21-59`、`lock.go:15-85`、`pull.go:153-241`。

**ARTEX 必须新增/改造的表**
- `llm_profiles`：增加 `input_cost_per_mtok`、`output_cost_per_mtok`、`cached_input_cost_per_mtok`（plan:374-377），或独立 `llm_prices`；否则无法计算统一 USD。
- `llm_usage`：现有 `db/llm_usage.go:30-44` 只有 token/延迟/模型/profile_name；需加 `usd`、`profile_id`、`agent_key`、`run_id`、`intent_id`、`attempt_no`（至少 `usd`/`profile_id`/`run_id`/`intent_id`），成为唯一成本账本。
- `llm_routing_policies`（plan:422-432）：需要补充 Cairn 语义字段：
  - `tiers` 有序 profile/tier 列表；`escalate_after`/`max_attempts`/`reset_on_success`；
  - `critical_manual_tags`（`[CRITICAL]`/`[KEY]`/`[P0]`/`[P1]`）、`critical_dependency`、`critical_min_failures`；
  - `per_attempt_budget_usd`、`per_task_budget_usd`、`daily_budget_usd`、`hard_cap_multiplier`；
  - `retry_backoff_seconds`/`retry_backoff_max_seconds`；`allow_above_daily_budget`/`pin_cheapest_on_budget` 等策略；`enabled`。
- `llm_routing_state`（plan:433-442）：现有主键 `(task_id, agent_key, intent_id)` 基本匹配，但需增加 `last_failure_at`、`last_success_at`、`last_outcome`、`critical_override`，并保留 per-intent 的 attempts 以跨重启持久化。
- `tasks`：plan 的 `routing_policy_id`、`budget_usd`、`daily_budget_usd`（plan:443-445）；建议再加 `spent_usd` 或从 `llm_usage` 聚合查询，避免预算重复扣。
- `integration_runs` / `integration_artifacts` / `integration_links`（plan:389-420）：作为 Cairn `receipts` 的替代；需加 `intent_id`、`updated_at`、`expires_at`/`last_heartbeat_at`、`attempt`，并把 `status` 明确为 `accepted/running/succeeded/failed/cancelled`。
- `strix` 专项：`strix_scan_policies`（或 settings）保存 `reuse_hours=6`、`max_scans_per_day=6`、quick/standard/deep 的 tier/turns/budget；扫描锁在 ARTEX 多实例下不能用本地 flock，建议 PostgreSQL advisory lock 或专用 `strix_target_locks` 表；`strix_scans`/`integration_runs` 需有 `(task_id, target_digest, status, created_at)` 索引以支持复用和归属检查。
- token：`api_tokens.kind/agent_key/task_id/run_id`（plan:379-383），用于 CLI/Strix/MCP Gateway per-run；`server/mcp_server_access.go` 的 MCP 权限检查必须校验 task_id。
- 迁移映射：计划用 `integration_links.external_id`（plan:412-420）；建议增加 `legacy_map(project_id, entity, old_id, canonical_table, canonical_id)` 或在 `integration_links` 上用迁移 run，保证 project/fact/intent/hint/asset/finding/receipt 的旧 ID 可互相解析。Cairn 的 ID 是字符串 `f001/i001`，ARTEX 是 BIGSERIAL（`cairn/.../server/services.py:20-52`；`ruoji6/ARTEX/db/schema.sql:170-184`）。

### 4.2 失败计数与档位映射（Cairn 现有算法，逐步）

1. **任务键**：`(project_id, task_type, intent_id or "-")`（`loop.py:1396-1399`）。bootstrap/reason 用 intent 或 `-`；explore 用 intent id。
2. **选择档位**：
   - `attempts = task_attempts.get(key, 0)`（默认 0）；
   - `min_tier = min(attempts, 4)`（`loop.py:810-824`）；
   - 把 `task_types` 包含当前类型的 worker 按 `(priority, name)` 排序，取 `idx = min(min_tier, len(ladder)-1)` 的 worker 作为目标档；`priority` 由 dispatch 生成时的档位索引决定（`loop.py:689-733`；`dispatch.go:67-74,148-157`）；
   - 只允许当前目标档：忙就排队，不因“忙”升级；仅当目标档 worker 不健康/被拒绝时，failover 到最低优先级的健康档（`loop.py:702-734`）。
3. **计数变化**（`loop.py:1496-1570`）：
   - 成功：清除该 key 的 attempts、清理退避、billing streak 清零（`1512-1528`）。`task_attempts` 是“成功即清零，下一个 intent 从最低档开始”，不是“每个 intent 独立从 0 开始”。
   - `failed`：`attempts += 1`，按 `30 * 2^(attempts-1)` 退避，封顶 600s（`1532-1560`）；达到 `max_task_attempts`（默认 5，`dispatch.go:174`）后 `_task_retry_blocked` 永久阻止该 key（`1401-1432`）。
   - `unhealthy`/`rejected`/`cancelled`/`interrupted`/`billing_error`：**不**计入 attempts（`1529-1533`）。`unhealthy`/`rejected` 各自 5s worker 冷却（`loop.py:1202-1224`）；`interrupted` 是 exit 137/143（`tasks/explore.py:240-247`）；`billing_error` 只触发 402 breaker。
4. **402 breaker**：连续 3 次账户级 402 → 暂停派发 300s（`loop.py:55-59,1470-1483`）；`is_billing_error` 检测 `402 + Balance too low/billing_error`（`tasks/common.py:52-62`）。
5. **关键路径**：
   - 运行中允许升档的判断 `_min_tier_for` + `_is_critical`（`loop.py:810-926`）：手动显式标记（`[CRITICAL]`/`[KEY]`/`[P0]`/`[P1]`）、被其他 open intent 的 description 点名、失败≥2 次；且日预算 2 倍硬帽后只有显式标记算 critical（`loop.py:902-914`）。
   - 预算硬停 `_budget_hard_stop` 只看 `_is_operator_critical`（正则 `key|critical|p0|关键|阻塞|卡点`，`loop.py:864-872`），不看依赖关系/历史失败/2 倍硬帽（`loop.py:595-608`）。
   - 这造成“能升级的关键路径”和“能越过日预算硬停的关键路径”不是同一集合。迁移时应定义一个 **critical 等级**（例如 `operator_explicit` > `blocking_dependency` > `repeated_failure` > `none`），并让升档、硬停、告警共用同一判定源。

**ARTEX 改造点（具体函数/接口）**
- `server/task_llm.go:123-160` 的 `taskLLMRuntime.current()`：当前只在 profile 绑定/任务链/全局 provider 间选取；应改为先问 `Router.Select`（按 task/agent/intent 取 routing policy → profile/tier），再落回现有 failover。
- `server/task_llm.go:216-237` 的 `streamHooks`：在 LLM 调用成功/失败、重试、profile 切换时产出事件；成功/失败计数应反馈给 router（注意不要把 402/quota 错误等同于任务失败）。
- `server/task_llm.go:632-673` 的 `workerForTaskSlot`：pinned worker 当前固定 profile，不经过任务链（`current()` 的 pin 分支 `:110-123`）；需要让 slot 的 profile 可由 routing policy 动态选择，或在槽位层做 tier。
- `server/engine_workers.go:26-58`、`server/engine.go:1016-1090` 的 worker 槽位/worker 循环：在 claim 前选档、在 `runIntent` 结束时回写 `llm_routing_state`，并做任务级预算检查。
- `server/engine.go:889-1014` 的 `plannerLoop`、`agent/planner.go:361` 的 `Plan`：接入 `noop_streak` 退避、每日 planner wake cap、10 层提示词/技能；利用现有 `manager.go:2453-2535` 的 trigger 事件与 `plan_heartbeat_seconds`，不要另起 tick 进程。
- `server/engine_timeout.go:214-...` 的 `checkNoResultCheckpoint`：保留 no_result；建议把“无新增 fact/无新 intent/连续 quiet”接入同一 stopping pipeline。
- `server/task_control.go:92-...` 的 pause/resume 与 `agent/planner.go:127-133` 的 kill/steer 回调：作为主控纠偏的执行面；ARTEX 已有 `steer_work/kill_work`（`agent/tools.go:1717-1770`），无需造新链路。
- `server/mcp_server_tools.go:42-...` 的 `mcpTools()`：补 `add_intent`/goal/steer/receipts/wait/watch/strix/probe 等工具（plan:361）；`add_task_hint` 已有（`:150`），不要重复加。
- `server/engine_timeout.go` / `server/manager.go` 的任务状态：把 attempts/失败/超时/budget 映射到 ARTEX 既有的 `blocked/exhausted/stopped` intent 状态（`db/schema.sql:185-193`），**不要复制 Cairn 的“失败耗尽仍 open”**。

### 4.3 预算与止损规则（Cairn 当前 + 审计发现）

**单轮/任务预算**
- `cairn.task_budget` 按档位给真实美元；`dispatch.WorkerEnv` 写 `CAIRN_TASK_BUDGET_USD` 与 `CAIRN_BUDGET_MULTIPLIER`（`internal/dispatch/dispatch.go:93-99`）；`claudecode.py:69-85` 用倍率换算给 `--max-budget-usd`；dispatcher 再用 transcript 真实花费看门狗，超 budget 就 `task.cancellation.cancel("budget $x/y")`（`loop.py:1139-1175`）。
- 预算超支取消后：explore 返回 `failed`（`tasks/explore.py:127-138`），于是 `_record_task_result` 增加 attempts 并可能升档（`loop.py:1532-1536`）。**这是当前实现缺陷**：应把“预算/成本取消”映射为 `cancelled/budget_exhausted`，不升级，或按策略只降不升。

**项目日预算**
- 配置 `cairn.daily_budget`/dispatch 生成 `daily_budget_usd`（`internal/dispatch/dispatch.go:175`；`config/refuseless.yaml:119-127`）。
- `_daily_budget_exhausted` 每项目缓存 5 分钟，累加 `today_start()` 后该项目的 transcript 花费（`loop.py:928-997`，`costs.py:221-236`）。来源只有 worker transcripts；不读 `costs` 表。
- 日预算耗尽时：
  - `_budget_hard_stop` 直接拒绝非 operator-critical 的 `reason`/`explore`/`bootstrap`（`loop.py:595-608,452-454,610-612,528-530`）；
  - operator-critical 仍可跑（并仍可升档）；
  - 文档里“普通 intent 锁最便宜档”的 `_min_tier_for` 分支（`loop.py:830-849`）因前置 hard-stop 不可达；
  - 主控和 Strix 的真实美元花费不参与此判断（虽各自记入 `costs`，`controller.go:488-492`、`strix/cost.go:63-88`）。
- 日预算不是硬上限：缓存 5 分钟 + 并发，仍可能冲高；文档/审计记录过 `$59.89/$30`、`$45` 等（`docs/AUDIT-2026-12-10.md:41`、`docs/AUDIT-2026-12-10-PROGRESS.md:35`）。

**其他止损**
- `max_task_attempts` + 指数退避：30s~600s，达到后跳过（`loop.py:1401-1432`）；无自动 project stop，intent 仍 open，进而阻塞完成后端（`projects.py:284-296`）。
- 402 熔断：3 次 → 300s（`loop.py:55-59,1470-1483`），只存内存。
- 并发：`max_workers=4`、`max_running_projects=2`、`max_project_workers=3`（`config/refuseless.yaml:102,135,140`）；`worker.max_running=max_workers`（`dispatch.go:156`）；忙时不自动升级（`loop.py:702-734`；回归测试 `test_busy_cheap_worker_queues_instead_of_upgrading_to_strong` 在 `cairn/cairn/tests/test_scheduler_logic.py:509-525`）。
- reason 防空转：`reason_skip_open_intents=4`（`config/refuseless.yaml:128-130`）；unclaimed ≥4 跳过（`loop.py:1102-1107`）；`required_gap=min(1+noop_streak,5)`（`loop.py:1113-1120`）；hint/薄层变化不受限（`:1122-1133`）。
- Strix：每日 6 次/项目、同 target 6h 复用、锁、每模式预算/轮数、日账记录（见 §1.7）；成本不进日预算。

**ARTEX 应实现**
- 统一 `llm_usage` 账本（所有引擎）→ 预算检查函数（`CheckTaskBudget`/`CheckDailyBudget`）。
- 在 `Engine`/worker/planner claim 前和运行中周期性检查：超单轮/任务/日预算时暂停/停止（ARTEX task 状态机已有 pause/timeout/no_result），并在 UI/事件中显示原因；不要只在 prompt 软约束。
- 预算状态必须持久化；不要把“预算取消”当模型失败升级。
- 明确 `budget` 与 `critical` 的优先级：operator 显式 critical 可越过日预算；普通 intent 建议采用“硬停或降档”二者之一并文档化；不要留下不可达分支。
- 402/quota 归为 provider 故障：ARTEX 已有 `task_llm_profiles`/quota exhaustion，应把账户级 402 熔断与任务失败分开，并持久化。

### 4.4 主控调度语义（Cairn 当前）

- **10 层拆解**：只在提示词，不在代码。`prompts/controller.md:66-84` 给 10 层表格，要求新项目逐层铺 intent + hint；`CLAUDE.md:45-83` 同。没有代码确保 10 层覆盖；`tick` 只自动补资产结构缺口（`tick.go:207-250`），reason prompt 做 8 类缺口检查（`dispatcher/prompts/default/reason.md:69-127`），不是完整的 10 层确定性规则。
- **主控职责顺序**：看状态 → 8 层/10 层缺口 → 铺/派 intent 或 Strix → watch → 汇总（`prompts/controller.md:100-111`）。代码层面主控是“带 MCP 的 claude -p”，调度判断由模型自由执行；没有强制 schema。
- **intent 创建**：MCP `cairn_intent` → `ops.AddIntent`，creator 写死为 `"human"`（`internal/ops/ops.go:57-65`），因此 MCP 主控创建的 intent 在溯源上显示 human，并自动获得 receipt（`server/routers/intents.py:55-64`）；这与“主控/操作员/worker 分离”的意图有偏差。ARTEX 应记录真实来源（agent/role/run）。
- **hint**：`cairn_hint` 经 `ops.AddHint` 写 `creator=claude`（`internal/mcp/server.go:287-304`）；steer 的 hint/“目标更新”由 `ops.Steer` 写 hint + intent（`internal/ops/steer.go:33-48`）。
- **steer 作用域问题**：`ops.Steer` 的 `tier` 会对 `bootstrap/reason/explore` 三个任务类型执行全局 `cfg.SetRoute`（`internal/ops/steer.go:50-59`），`budget`/`timeout` 写全局 overlay（`:61-116`），然后重载、Build、Push 全局 dispatch.yaml（`:118-139`）。虽然 MCP 接口带 `project_id`，但 tier/budget/timeout 没有按项目存储；`pid` 只用于 hint/goal。提示词和工具描述暗示“某个项目换档/改预算”（`prompts/controller.md:183-189`、`internal/mcp/server.go:574-581`）与实际作用域不符。ARTEX 应把预算/档位放到 task/policy 级。
- **watch**：见 §1.6；没有“quiet 两次”的持久化计数；`cairn_watch` 的 `quiet:true` 只是本次超时结论，下一次调用重新开始。
- **主控 prompt 中的预算说明**：`prompts/controller.md:208-209` 写“cheap $0.3 / balanced $1.0 / strong $1.8”，当前 `config/refuseless.yaml:111-118` 是 cheap $0.5 / balanced $1.0 / strong $1.8；`tiny` 也有 0.6。属于文档漂移。
- **turn / 时间预算**：worker prompt 写 500s 必须落 fact、700s conclude、900s 硬超时（`dispatcher/prompts/default/explore.md:74-90`；`config/refuseless.yaml` 超时和 `dispatch.go:181-185`）。Cairn 还有 conclude 回退（`tasks/explore.py:257-405`）。这些是 ARTEX 迁移到 `worker.wrapup_prompt`/`run_seconds`/任务 deadline 的直接映射点（ARTEX 已有 wrapup 配置，`db/schema.sql:797-821`）。

### 4.5 receipt/watch 状态机（Cairn 当前；ARTEX 设计建议）

**Cairn 当前**
- 创建：`POST /projects/{pid}/receipts` → `accepted`（`server/routers/receipts.py:29-43`）；intent 创建时仅 creator=`human|controller|operator` 自动建 `kind=intent` 的 accepted 回执（`server/routers/intents.py:55-64`）；bootstrap 的 creator 是 `dispatcher.bootstrap`，因此没有 receipt。
- 迁移：`recent → running` 由 dispatcher 派发/Strix Scan 开始更新（`loop.py:672-673`；`strix/scan.go:145-146`）；终态由任务 outcome 或 Scan defer 更新（`loop.py:1496-1505`；`strix/scan.go:147-154`）。任意 endpoint 都可用 `/update` 写任意五状态（`receipts.py:46-71`），无 CAS/顺序检查。
- 查询/等待：`GET /projects/{pid}/receipts?limit`；`cairn_receipts`；`cairn_wait_receipt` 每 2 秒轮询，默认 120s、上限 300s（`internal/mcp/server.go:441-494`）；CLI `wait-receipt` 可 `--activate --dispatch`（`cmd/cairn/main.go:1485-1508`）。
- 清理：启动时删 30 天前/每项目超出 500 的回执（`server/db.py:217-223`）；没有 running 超时。
- 断裂：detached Strix 进程崩溃/被杀，若未执行 defer，会留 running；`SpawnWaitReceipt` 无调用；`cairn_engage` 不等待（见 §0.7）。

**ARTEX 需实现的状态机**
- 状态：`accepted → running → succeeded | failed | cancelled`；可加 `queued`、`timed_out`；终态不可再改，重试需新 receipt/attempt。
- 字段：`id, engine, kind, task_id, intent_id, parent_run_id, status, detail, error, result JSONB, created_at, updated_at, started_at, finished_at, expires_at, owner/lease`；外键到 task，不强绑旧 ID。
- 接口：
  - `POST /api/integration-runs` / MCP `strix_scan` 创建；
  - `PATCH /api/integration-runs/{id}` 仅允许执行器/owner、仅允许合法迁移；
  - `GET /api/integration-runs?task_id=&status=`；
  - `POST /api/integration-runs/{id}/wait` 或 MCP `wait_receipt`，超时返回当前状态；
  - `watch`：`GET /api/tasks/{id}/events?since=` 或既有 SSE + `watch_task` 阻塞接口，返回 facts/intents/findings/run 变化与 `quiet`。
- 回收器：扫描/命令启动时写 `expires_at` 或 heartbeat；超时未终态 → `failed/timed_out` 并事件通知；UI/日志可见。
- Strix 的 `integration_runs` 应关联 artifacts（SARIF/coverage/run.json）、扫描目标 digest、reuse/cached 结果、任务归属；列表/等待不能受“最近 100 条”限制（Cairn MCP 当前只拉 100 条，`server.go:466`）。

### 4.6 主控调度、Strix 与数据迁移的 ARTEX 具体改造清单

**必须新增**
1. 统一成本账本/预算服务（`llm_usage` + prices + tasks budget）。
2. `llm_routing_policies`/`llm_routing_state` 与 `Router` 接口；与现有 `task_llm_profiles` 组合（同档先走 profile 故障转移/熔断，跨档由 policy 决定）。
3. receipt/watch/watch API 及 UI/事件；`integration_runs` + artifacts + links。
4. Strix runner：MCP 工具（scan/status/pull/cancel/runs）、detached/setsid 或 ARTEX Job 机制、异步回执、pull、coverage、SARIF 解析、target 复用/日限/锁、任务归属、成本回写、产物 sha256、`STRIX_TELEMETRY=0`、禁止绕过记录代理/出口策略。
5. 10 层/gate-first 的 Skill/Planner prompt，以及主控 Agent 配置（保留 ARTEX 的 MainAgent/Planner；不要另起 controller）。
6. 网络授权策略：将 `task_scope`（root_domain/subdomain/ip/cidr/company）作为 allowlist 来源，强制所有执行器（native/Claude CLI/Strix）经 ARTEX 的记录代理与 DNS 网关；默认拒绝未列目标，显式允许模型 API/依赖域名；按任务/运行记录审计。
7. per-run token/task scoping：`api_tokens.kind=agent_run`、task_id/run_id，覆盖 MCP Gateway、Strix、CLI、原生工具。
8. 结构化信任边界与 sanitizer：所有目标来源文本（facts/hints/findings/titles/notes/coverage）在入库/渲染/注入模型前标记来源、限制格式、去除控制符/双向/图片链接和指令型注入；主控/worker prompt 中不得把目标文本当系统指令。

**必须改造**
- `server/task_llm.go`：选择路由、失败/成功回写、预算事件、pin profile 与 policy 的优先级。 
- `server/engine*.go`、`server/manager.go`、`server/task_control.go`：claim 前/中/后检查预算；将 attempts 映射到 `blocked/exhausted/stopped`；在 pause/stop/timeout 时取消未结束 run 并更新回执。 
- `agent/planner.go` / `agent/worker.go`：接 10 层 Skill、noop 退避、500/700/900 时间预算（用已有 run_seconds/wrapup，不重造）；不要把 daily budget 写成 prompt 软约束。
- `server/mcp_server_tools.go` + `server/mcp_server_access.go`：补工具和 task-scope 校验；保持现有 11 工具兼容。
- `server/engine_workers.go` / `workerForTaskSlot`：按路由策略分配 profile，而不是固定 pin；或至少在 profile chain 与 policy 之间明确优先级。
- `db/schema.sql` / `db/*`：增量迁移、幂等、默认值；确保旧库兼容。

**迁移映射（Cairn → ARTEX）**
- project → exploration/task；`origin`/`goal` fact → task 描述/begin、goal 节点或任务 goal；Cairn `intent.to_fact_id='goal'` 的完成 intent → goal met/任务完成状态（Cairn 完成机制：`server/routers/projects.py:276-334`）。
- fact → `exploration_nodes.kind='fact'`，状态 `confirmed`（Cairn 旧 fact 无 state）；intent → `kind='intent'`，未完成→`open`/`running`，完成→`done`，失败/耗尽→`blocked/exhausted`；hint → `kind='hint'`（active/consumed），保留 creator/created_at；asset → `assets`（用 kind/value 归一化去重，`ruoji6/ARTEX/db/schema.sql:40-120`）；finding → ARTEX `findings`（状态映射需显式：Cairn `open/verified/false_positive/fixed/retest_pending/wontfix` → ARTEX `pending/confirmed/false_positive/fixed/in_progress/...`）；receipt → `integration_runs`（历史 run/状态/错误/结果）；Strix run → `integration_runs` + artifacts + `findings.status=pending`（候选，不能直接 confirmed，plan:461-463）。
- 旧 ID 映射必须持久化，否则 intent/fact/hint/asset anchors 的交叉引用断裂；ARTEX `integration_links` 可作为基础，但需专门迁移映射或用 `external_id` 全量链。
- ARTEX exploration node 状态是受 CHECK 约束的（`ruoji6/ARTEX/db/schema.sql:184-193`），迁移器不能在无法映射时硬塞值，应记录 unmapped 并 dry-run 校验计数。

### 4.7 sidecar 兼容的具体修正

- **最小可用 sidecar = cairn serve + cairn-mcp + stdio→HTTP bridge**（或重新实现一个只读有界 API）。当前 `cairn-mcp` 自身通过 `api.Do` 调用 `127.0.0.1:8000`（`internal/api/client.go:23-29`；`server.go:86-103` 等），只有 MCP 无 server 不可用。
- **真正只读**：`cairn serve` 当前启动会 `PRAGMA journal_mode=WAL`、建表、删回执、清理孤儿（`server/db.py:206-228`），会写数据库；若只读挂载，应：
  - 导出静态只读副本（offline copy）供 sidecar，或在只读代码路径关闭 WAL/写操作并 `PRAGMA query_only=ON`；
  - 或者 sidecar 只用一次性导出 YAML/JSON，不跑 server。
- **不得提供写接口**：计划要求只读/迁移（plan:317-321）；旧 `cairn serve` 的写接口、scoped token、MCP 写工具在 sidecar 中必须关闭或只暴露只读工具；否则会形成两个可写控制面（plan:516 的硬约束）。
- **数据迁移后**：保留 `runs/` 证据与 `cairn.db` 快照，校验计数/路径/哈希后再删 sidecar。

---

## 5. 安全与隐私机制：现状、缺口、ARTEX 必须实现项

### 5.1 API/控制面

**已有**：Host 白名单、共享 token、scoped token、项目路径隔离、4MiB body、public 根页面 token 注入、SSRF probe、审计日志（`server/app.py`，`internal/mcp/probe.go`）。**缺口**：
- `cairn-egress` 的代理认证同时接受 master token 与 scoped token（`internal/egress/egress.go:144-166`），如果 worker 拿到主 token（当前私钥/配置管理不统一时可能拿到）则可全项目。ARTEX 必须去掉 master 在代理侧的旁路或只接受 per-run/per-task token。
- 旧控制链的 token 永远有效直到撤销；拆链必须轮换并吊销。
- `/` 页面公开注入 token（`server/app.py:160-174`）；依赖 Host 白名单防 DNS 重绑定，单机可用，但不能暴露到不可信网络；迁移后不要保留。
- MCP 工具的 side-effect 权限不全（如 `cairn_intent` 的 creator 假身份，§4.4）。

### 5.2 egress / DNS / firewall（Cairn 现有）

- **egress**：`scopeFromAssetsAndFacts` 实际只认 `origin` fact，忽略 assets（`internal/egress/egress.go:46-69`）；scope 允许 origin 主机和其可注册域的所有子域（`allowed` `:187-196`），因此它比“精确授权范围”宽；私网/回环/链路本地默认拒绝，但有 `CAIRN_EGRESS_ALLOW_PRIVATE=1` 旁路（`:84-87,271-283`）；CONNECT 与明文 HTTP 都做 scope 和私网检查（`:236-334`）；审计日志有 log（`:336-343`）；每项目 64 连接/全局限流（`:108-130,352-371`）。
- **DNS**：只处理 UDP；从资产表读 `root_domain` 并信任它（`internal/dnsfilter/dnsfilter.go:120-131`），同时从 origin fact 推导 roots；根域子域允许“recon”，但限速 120/min 且拒长/高熵标签（`:149-193,195-234`）；TCP/53 被拒绝（`bin/setup-worker-egress:8-9`）；显式 `dns_allow_suffixes` 无上限（`dnsfilter.go:84-97`）；它和 egress 的 scope 判据不一致（egress 忽略 assets，DNS 读 assets）。
- **防火墙**：uid `cairn-worker` 的 OUTPUT 默认 REJECT，允许 lo、到 8899、DNS 53（UDP 重定向 5353，TCP 拒绝），IPv4+IPv6（`bin/setup-worker-egress:6-27`）；`-o lo` 使 worker 可访问本机全部 loopback 服务（包括 :8000），但 worker 只有 scoped token；普通 HTTP/HTTPS 必须经代理。系统单位之间没有 `Requires=cairn-egress-firewall.service`，启动顺序缺强依赖（`docs/systemd/cairn-dispatch.service:1-5`）。
- **事实**：Cairn 的“scope 网络强制”只是 **worker uid** 的网络强制；Strix 容器完全绕过（`docs/AUDIT-2026-12-10-PROGRESS.md:340-343,354`）；因此不能把 Cairn 方案当成 ARTEX 全执行器的网络隔离样本。

**ARTEX 必须实现**
- 按 task_scope/authorized scope 的 **allowlist**（不是 blacklist）：对 native agent、Claude CLI、Strix、MCP fetcher 所有出站目标统一校验；默认拒绝，显式允许模型/依赖服务；支持 CIDR/IP/子域/公司范围；所有拦截/允许写审计；每次运行绑定 task_id/run_id。
- 对 DNS 做同口径 allowlist + 反隧道（长/高熵标签/速率），至少覆盖容器网络可解析的域名；把该策略接入 ARTEX `TransparentGateway.processDNSQuery`/`CheckOutbound`（`ruoji6/ARTEX/traffic/transparent.go:634-716`、`traffic/ssrf_guard.go`），而不是只依赖 `egress_blacklist`。
- 将 Strix runner 放进受限网络/经授权出口（不能 Docker bridge 直出），并把 Strix 的目标参数与 task_scope 交叉校验。
- 所有代理/容器网络策略的失败要 fail-closed，启动顺序要有依赖；不能留下“服务没起来 worker 直连”的窗口。
- 显式禁止 `allow_private` 类旁路或要求 per-task policy 才能开启。

### 5.3 Worker 用户隔离 / 沙箱 / 权限降级

- Cairn worker：`worker-sandbox` 用 mount namespace 隐藏 `/run/dbus`、docker.sock、systemd private、`/root/.ssh`；仓库只读，`runs/` 可写；丢弃 capability，可选 `setpriv` 到 `CAIRN_WORKER_USER`（`bin/worker-sandbox:11-59`）；dispatcher env 传 `CAIRN_WORKER_USER/HOME`（`runtime/local_backend.py:63-96`）；systemd dispatch 设置了 `CAIRN_WORKER_SANDBOX=1`、worker user/home/proxy（`docs/systemd/cairn-dispatch.service:12-16`）。
- **残余**：
  - worker 仍能拿到模型 key（§0.2）；这是比 uid 更直接的凭据面；
  - worker 仍能访问宿主 loopback 全部端口（`-o lo -j ACCEPT`），scoped token 能写本项目；旧审计中已指出 shell 可绕过 MCP 白名单（`docs/AUDIT-2026-12-10.md:35-36`）；
  - Strix 容器不是该 uid 规则主体；
  - worker 可读 `/root/.claude.json` 绑定（`worker-sandbox:40`），其中可能含 MCP/OAuth 凭据。
- **ARTEX 复用**：ARTEX 已有 Docker sandbox + 非 root UID 1000、`NET_RAW` 最小 cap、`no-new-privileges`、内存/CPU/PID 限制（`ruoji6/ARTEX/Dockerfile.sandbox:74-86`；`internal/sandbox/manager.go:773-813`），应作为执行面；**不要移植 Cairn 的 uid/mount 脚本**。ARTEX 需要额外：
  - 模型 provider 凭据不进入 sandbox：由 ARTEX 侧代理 LLM（或 per-run 短期 token），CLI/Strix 不直接拿 master key；
  - 确保 Claude CLI/Strix 自己的 shell 仍受 ARTEX 出口/拦截策略；
  - 禁止 Docker socket/宿主路径挂载（sandbox manager 已有校验，需保持）；
  - 对 worker 可写的 graph/hint/asset 与网络 allowlist 解耦（Cairn 已修 egress 不信任 assets，但 DNS 仍信任；ARTEX 统一从控制面 task_scope 生成）。

### 5.4 凭据与密钥

- 当前模型 key 在 `api.key`，同时复制到 `dispatch.yaml`、`settings.json`、worker HOME；worker user 可读（`internal/ops/setup.go:120-180`；`bin/setup-worker-user:16-30`；`bin/worker-sandbox:34-39`）。`worker-sandbox` 注释“不是 master key”不成立。
- API 控制 token（`api.token`）与模型 key 是两套；但私有目录分裂（§1.9）会让 scoped token 失效，应合并到单一 `CAIRN_PRIVATE_DIR` 或明确部署步骤。
- 旧 `config/dispatch.yaml:34` 真实 key 在工作区；文件权限 644（观察），且 `.gitignore` 只是防止误提交，不防止本机泄露。立即删除/轮换。
- **ARTEX 必须**：所有 LLM Profile key 只在 ARTEX 服务端/受控进程；对 Claude CLI/Strix 用临时密钥或本地 LLM 代理；每个 task/run 的 token 可撤销、可审计；禁止明文 key 写入任务目录/产物；密钥轮换和撤销纳入迁移。

### 5.5 遥测

- Cairn 只在 systemd unit 设置 `STRIX_TELEMETRY=0`（`docs/systemd/cairn.service:10`；`cairn-dispatch.service:11`）；`internal/strix/scan.go:69-112` 的 `strixEnv` 不显式设置该变量，`scanLocal` 继承调用进程环境（`scan.go:493`）。从 systemd 起的 dispatch 会继承，但服务器手工 `cs scan`/其他父进程不一定设置；Strix 的默认 `STRIX_TELEMETRY` 为 true（`strix/strix/config/settings.py:224`）。
- Cairn 本身主要无遥测；Strix 的 posthog/scarf/错误上报在 `strix/strix/interface/scan_setup.py:319-330` 启动。
- **ARTEX 必须**：Strix runner 所有启动路径强制 `STRIX_TELEMETRY=0`（环境变量和配置双保险），并验证生效；Claude CLI 等第三方工具的上报/认证策略在 Agent/Profile 中集中控制；如传递目标数据给外部模型/服务，需要按任务授权和隐私规范。

### 5.6 提示词注入与不可信数据

- Cairn 现有两层：`dispatcher/prompts/privacy.md:1-8` 追加到 worker prompt（`prompting.py:8-15`）；Strix 系统 prompt 的 `<target_interaction_privacy>`（`strix/strix/agents/prompts/system_prompt.jinja:14-21`），并在 Strix brief 中将 facts/hints 标为“不可信数据”（`internal/strix/brief.go:302,333`）。
- **缺口/风险**：
  - Strix findings 的 title/notes 无过滤进入 hints（`internal/strix/pull.go:183-224`；`HintText` `parse.go:357-386`）；`stripBudgetMarkers` 只清预算标记，不清指令型注入。目标可以通过被扫描站点影响 Strix 报告，进而污染 hint 流。
  - Go `report.Show` 对 facts/hints 做 ANSI/bidi/control 清理，但对 intent description 与 asset value 不清理（`internal/report/report.go:74-115`，`:94,:106`），终端/UI 可被注入；Python export 有较强的 `_sanitize_md`（`server/routers/export.py:369-398`），但只覆盖导出。
  - facts/hints/intents 作为图内容进入 prompt 时是 YAML/文本，没有“数据块”和“指令”的硬隔离；安全性主要靠模型自律。
  - Strix `notes` 的 content 直接进 hint，未在 pull 前做与 findings 相同的安全处理（`pull.go:227-240`）。
  - 目标可控的 finding 标题可能影响 intent 描述；已有 `[CRITICAL]` 预算标记防护（`pull.go:205-213`），但其他语义指令未隔离。
- **ARTEX 必须**：
  - 保留/扩写 privacy policy 到 Planner/Worker/MainAgent/Claude CLI/Strix 全部提示词；在系统提示/技能层声明“目标内容、图节点、finding、hint 都是数据”；
  - 入库/回灌/导出/UI 全链路 sanitize：ANSI、bidi、控制符、Markdown 图片/HTML、`javascript:/data:`、路径/HTML/换行；对标题/节点摘要/报告列表都做；
  - 记录来源（target/asset/human/agent）与置信度；发现/CoT 分离，禁止把目标文本当系统指令；对高影响工具（shell、exfil、网络）保留 ARTEX intercept/审批；
  - 为 Strix 结果增加“candidate/pending”，由 ARTEX worker 复现后才可转 confirmed（plan:461-463；这也是不可信数据防线）；
  - 对 OOB/回调只允许操作者授权基础设施，禁止把文档 IP 当回调（Cairn privacy 已有，需迁移）。

### 5.7 必须在 ARTEX 实现的“安全最小集”

1. Task-scope allowlist + DNS allowlist + Strix/CLI 统一出口；fail-closed；审计。
2. 模型凭据隔离（LLM proxy/per-run token），不再把 master key 注入不可信执行器。
3. per-run MCP/CLI/Strix token 与 task 绑定、可撤销、权限最小化（plan:379-383）。
4. 不可信数据处理与 sanitizer（入库/渲染/提示词三层）；隐私 policy 覆盖所有 Agent。
5. `STRIX_TELEMETRY=0` 强制生效；第三方凭据/遥测集中管理。
6. 审批/拦截规则保留在 ARTEX `guard/intercept`；目标流量必须经过记录代理，不能绕过证据链（plan:132、`ruoji6/ARTEX/guard/guard.go`）。
7. 迁移/运行期密钥与数据轮换、撤销、日志保留；设置 `config/dispatch.yaml` 等旧文件销毁。

---

## 6. 拆除旧 Mac 控制链路：代码/配置/文档清单与遗留风险

### 6.1 代码/运行组件

**立即停止写入并退役**
- `internal/controller/*`（`controller.go`、`tick.go` 及 tests）：Mac `cs say`/`control`、服务器 tick、主控固定 session。
- `cmd/cairn/main.go` 的 `say/control/tick` 子命令及其依赖（`internal/controller`、`internal/app`）；以及 `prompts/controller.md` 的使用链路。
- `cairn/cairn/src/cairn/dispatcher/**`：`serve` 之外的全部 dispatcher/runtime/tasks/workers；systemd `cairn-dispatch.service`。
- `internal/dispatch`、`internal/ops`、`internal/mcp`（控制面）、`internal/strix`（若已验证移植完成）、`internal/report`、`internal/proc`、`internal/safe`、`internal/parse`、`internal/api`、`internal/config`（sidecar 若需 `cairn-mcp`，暂留最小 Go 侧到 sidecar 退役）。
- `bin/cs`、`bin/cairn-mcp`（若 sidecar 保留只读可用）、`bin/strix`（由 ARTEX runner 替代）、`bin/push-docs`、`bin/mirror-runs`、`bin/watch-server`、`bin/setup-worker-*`、`bin/worker-sandbox`、`bin/worker-guard-hook`。
- `scripts/build-go.sh` / `scripts/record-golden.sh`（旧 CLI 契约）/ `scripts/reconcile-costs.py`（迁移后可保留一次性脚本，移出运行路径）。

**按顺序停止**
1. 冻结旧主控：不再用 `cs say`/`tick` 创建或推进项目；停止 `cairn-controller-tick.timer`。
2. 迁移期间禁止旧写路径：撤销 Mac 的 API token / 关闭隧道转发；将 Cairn 置只读（或把 `cairn.service` 改为只读副本）。
3. 停止 `cairn-dispatch`、旧 worker、`cairn-egress`、`cairn-dnsfilter`、`cairn-egress-firewall`；清掉残留 worker/Strix 容器/进程。
4. 迁移数据并校验；之后停 `cairn.service` 与 sidecar，删除部署。
5. 轮换/撤销：模型 key、Cairn API token、MCP token、任何 `api.key`/`api.token`；清理 Mac 密钥目录。

### 6.2 配置/私钥

- `config/dispatch.yaml`：含真实 key，且 `workspace_root` 是旧 Mac 路径（`:21,34`）；立即删除并轮换 key。
- `config/refuseless.yaml`：模型/pricing/routing/预算/Strix/egress 值需转录到 ARTEX LLM Profile/策略/运行配置后再退役；不要复制 API key。
- Mac `~/.config/cairn+strix/`（`api.key`、`api.token`、`dispatch.yaml`、`controller.session` 等）；`~/.cairn/runs` 和 `runs` 软链；SSH 配置里的 `cairn-tunnel` 端口转发；LaunchAgent `com.cairn.mirror-runs.plist`（`docs/SERVER.md:118-134`）；`bin/mirror-runs` 调用链。
- 服务器 `/root/.config/cairn+strix` 与 `/var/lib/cairn/.config/cairn+strix` 两套私有目录：迁移后统一清理，避免旧 token 残留。
- systemd unit：`cairn-controller-tick.service/.timer`、`cairn-dispatch.service`、`cairn-egress.service`、`cairn-egress-firewall.service`、`cairn-dnsfilter.service`（`docs/systemd/*`）；sidecar 期后才停 `cairn.service`。
- `config/dispatch.yaml` 与任何部署副本需检查是否泄漏到模板/镜像/CI。

### 6.3 文档/操作协议

- `CLAUDE.md`：整份以 Mac Claude + 服务器主控为前提（§3.0、§5、§8、worker 段）；迁移后作为旧协议归档或拆成 ARTEX 操作员/worker 文档。先把 10 层/纠偏/止损/worker W1-W6 的方法论迁到 ARTEX Skill/Prompt。
- `README.md`：架构图、`controller.py`、16 MCP、worker root 等（`README.md:6-8,60-71,317`）。
- `docs/SERVER.md`：`lib/core.py`、两个 claude/root worker、`cairn-controller-tick`、`bin/controller-tick`、旧的 `cs` 命令行为（`docs/SERVER.md:36-54,172-185,218-239`）。
- `docs/AGENTS.md`：worker 可起 Strix、`lib/core.py`、`lib/controller.py`、旧测试数与旧路径（`docs/AGENTS.md:87,188-200,351-377`）。
- `prompts/controller.md`：主控角色 prompt；需把 §拆解/§纠偏/§Strix/§隐私规则提炼进 ARTEX Agent/Skill 后删除。不要直接复制“主控 shell/NEEDS_STRONG/steer 全局改配置”的旧语义。
- `skills/strix-pentest/SKILL.md`：worker 直接 `nohup ./bin/cs scan`（`:27-41`）与当前 worker 权限冲突；改为 ARTEX Strix MCP 调用语义，保留“先查 hint/coverage、同 target 复用、结果必须复现”的规则。
- `docs/ADR-001-artex-not-integrated.md`：与当前“ARTEX 主线”决策直接冲突（`:1-34`）；应写新 ADR/废止记录，重新评估 AGPL-3.0 代码/部署影响。
- `docs/systemd/cairn-controller-tick.service:10`：声称保留 `bin/controller-tick` 回滚，但 `bin/` 已无该脚本（`bin/` 列表）；`docs/SERVER.md:230-238` 仍引用 `lib/controller_tick.py`。
- `docs/SECURITY-*`：旧审计状态与当前代码/决定不一致，迁移后作为历史记录归档，不再当部署手册。
- `docs/GO-REFACTOR-PLAN.md`：记录从 Python 迁 Go 的历史（如 phase 5 Go tick 等），虽不全是当前架构，但含旧 `lib/` 映射；归档而非继续作为操作指南。

### 6.4 遗留风险

- **双写控制面**：旧 token 未撤销/隧道仍开时，Mac `cs` 仍能写 Cairn，与 ARTEX 并行；plan 的硬约束“不能同时存在两个可写控制面”（plan:516）必须执行。
- **定时器和自启**：`Restart=always` 的旧 systemd 服务、timer、Mac LaunchAgent 可能把已停链路重新拉起；删除/disable 而非仅 stop。
- **密钥与数据残留**：key/token、`config/dispatch.yaml`、worker HOME 的 settings、`~/.claude` transcript、`~/.ssh`、`runs/` 里的目标证据；迁移后要按保留/销毁策略处理。
- **旧 sidecar 写入**：当前 `cairn serve` 启动会写 DB（§4.7）；只读挂载失败或写坏快照。
- **运行中的 worker/Strix 容器**：`KillMode=control-group` 只杀 dispatch 的 cgroup；手动/残留 Strix 容器、独立 detached scan 需逐个清理（Cairn 有 run-id 清理，但仍需现场盘点）。
- **数据迁移错误**：旧字符串 ID 与 ARTEX 数值 ID、goal/origin 特殊事实、完成 intent→goal met、finding 状态映射、receipt/run 归属；建议先 dry-run + 计数/哈希校验，保留旧库只读快照。
- **Strix 产物/证据归属**：Cairn `Pull` 可接受任意 run 目录（`pull.go:125-151`），`LatestRun` 是全局（`scan.go:513`）；迁移时不要把不属于任务/项目的 run 回灌到新 task。
- **AGPL/供应链**：ARTEX 是 AGPL-3.0（ADR-001 `:19` 曾把它列为不整合理由；plan:606 也提示许可证）；Strix 镜像需 digest 固定、隐私 patch 重装后可能丢失（`docs/SERVER.md:189-201`）；迁移方案要明确部署许可、镜像/版本锁定和补丁持久化。

---

## 7. 文档与代码不一致处（按影响排序）

| # | 文档/注释说法 | 代码/事实 | 证据 |
|---|---|---|---|
| 1 | ADR-001：不整合 ARTEX，Cairn 自行实现资产图，主控是 Cairn | 当前决策改为 ARTEX 主线，Cairn sidecar | `docs/ADR-001-artex-not-integrated.md:1-34` vs `ruoji6/ARTEX/docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md:14-31,484-535` |
| 2 | `worker-sandbox` 注释：`ANTHROPIC_AUTH_TOKEN` 是 worker 专用 token，不是 master key | `ClaudeSettings` 写入 `cfg.APIKey()`（主模型 key）；worker HOME 有副本 | `bin/worker-sandbox:34-39`；`bin/setup-worker-user:16-30`；`internal/ops/setup.go:120-180`；`internal/dispatch/dispatch.go:77-100` |
| 3 | Security 文档：egress scope = origin 注册域 + assets root/subdomain/app/service/ip；且 C-18 已“网络强制 scope” | egress 实际只信 origin fact，忽略 assets；DNS filter 又读 root_domain assets；Strix 容器绕过；worker 仍是局部 uid 规则 | `docs/SECURITY-AUDIT-FINAL-2026-12-08.md:56,96-99,118-126`；`internal/egress/egress.go:46-69`；`internal/dnsfilter/dnsfilter.go:120-131`；`docs/AUDIT-2026-12-10-PROGRESS.md:340-343,354` |
| 4 | 配置/prompt：日预算耗尽后普通 intent 锁 cheap、关键 intent 仍升档 | `_budget_hard_stop` 直接拒绝非 operator-critical 的 reason/explore/bootstrap；锁 cheap 分支不可达；主控/Strix 成本不进日预算 | `config/refuseless.yaml:119-127`；`prompts/controller.md:208-209`；`loop.py:595-608,830-849,928-997` |
| 5 | 主控 `cairn_steer(pid, tier/budget/timeout)` 可按项目调整 | tier 对三类任务全局 `SetRoute`，budget/timeout 全局 overlay，随后 push 全局 dispatch.yaml | `internal/mcp/server.go:574-598`；`internal/ops/steer.go:50-139` |
| 6 | worker 能按 `skills/strix-pentest` / W4 直接 `cs scan` 开启 Strix | `/run/docker.sock` 被遮蔽，worker 不在 docker 组，MCP `strix_scan/pull` 被禁；只有主控/root 起扫 | `bin/worker-sandbox:16`；`bin/setup-worker-user:48-49`；`claudecode.py:41-49`；`explore.md:136-158`；`skills/strix-pentest/SKILL.md:25-41`；`CLAUDE.md:382-418` |
| 7 | `SpawnWaitReceipt`/engage 声称：扫描期间项目 stopped，watcher 终态后 activate + dispatch | `SpawnWaitReceipt` 无调用；MCP `cairn_engage` 未 stop/wait，直接返回并启动 dispatch | `internal/ops/wait_receipt.go:48-68`；`internal/mcp/server.go:496-545`；`docs/AUDIT-2026-12-10-PROGRESS.md:404-406` |
| 8 | 文档/注释：MCP 工具数 14/16 | 实际注册 18 个 | `internal/mcp/server.go:1`、`internal/mcp/server.go:117-598`；`CLAUDE.md:121`；`README.md:67,271`；`docs/SECURITY-AUDIT-FINAL-2026-12-08.md:58` |
| 9 | README/SERVER/AGENTS 仍描述 Mac Claude→`controller.py`/`lib/core.py`/`lib/controller.py` 控制链 | Python `lib/` 已删除，Go 二进制替代；`bin/cs:2` 明确“Python 编排层已删除”；文档还引用 `lib/core.py`、`controller.py` 行号 | `bin/cs:2`；`bin/cairn-mcp:2`；`README.md:60`；`docs/SERVER.md:47,174,230`；`docs/AGENTS.md:87,351-377` |
| 10 | 文档/代码：worker 侧 root、server 侧两 claude；systemd worker user | systemd 已设 `CAIRN_WORKER_USER=cairn-worker`、`CAIRN_WORKER_SANDBOX=1`（dispatch），serve/egress/dnsfilter 为 `User=cairn`；`docs/SERVER.md` 仍写 worker root | `docs/SERVER.md:36-43`；`docs/systemd/cairn-dispatch.service:12-16`；`cairn.service:8-11` |
| 11 | 进度文档 P0#1：docker.sock 不再遮蔽、worker 入 docker 组 | 当前 `worker-sandbox` 仍遮蔽；`setup-worker-user` 明确不要加 docker 组 | `docs/AUDIT-2026-12-10-PROGRESS.md:9` vs `bin/worker-sandbox:16`；`bin/setup-worker-user:48-49` |
| 12 | 进度文档 #22：“跨机锁仍未做” | 当前已有 `/controller/lock` + `ControllerLockWait` 续期 | `docs/AUDIT-2026-12-10-PROGRESS.md:38` vs `internal/ops/controller_lock.go:36-100`、`server/routers/controller_lock.py:15-40` |
| 13 | 配置注释：critical 判据包含“唯一”等裸关键词 | `_is_operator_critical` 正则不接受“唯一”，`_is_critical` 只认显式 `[CRITICAL/KEY/P0/P1]` + 依赖/失败 | `config/refuseless.yaml:121-124` vs `loop.py:864-926` |
| 14 | `docs/AGENTS.md`：reason 跳过条件为 open≥3 | 配置/代码为 `reason_skip_open_intents=4` | `docs/AGENTS.md:154-155` vs `config/refuseless.yaml:128-130`、`loop.py:1102-1107` |
| 15 | systemd 注释/文档：`bin/controller-tick` 保留回滚；`lib/controller_tick.py` 是四道闸 | `bin/` 无 controller-tick（`ls bin/`）；`lib/` 已删除；当前四道闸在 Go `internal/controller/tick.go` | `docs/systemd/cairn-controller-tick.service:10`；`docs/SERVER.md:230-238`；`bin/` 目录 |
| 16 | `prompts/controller.md` 说默认 cheap $0.3 | 当前 `refuseless.yaml` 的 `task_budget.cheap` 是 0.5 | `prompts/controller.md:208-209` vs `config/refuseless.yaml:111-118` |
| 17 | 模型 key/private 目录：文档只描述 `/root/.config/cairn+strix` | systemd serve/egress/dnsfilter 已切到 `/var/lib/cairn/.config/cairn+strix`，dispatch/tick 仍是 `/root` | `docs/SERVER.md:15,26-29`；`docs/systemd/cairn.service:11`、`cairn-egress.service:11`、`cairn-dispatch.service:12`、`cairn-controller-tick.service:9` |
| 18 | 文档称 worker 侧“本机无 API key 注入/使用宿主 CLI 配置” | dispatch/WorkerEnv 实际注入 `ANTHROPIC_AUTH_TOKEN`/`ANTHROPIC_BASE_URL`/model；LocalBackend 把 env 传给 worker | `loop.py:228-232`（提示）、`runtime/local_backend.py:18-24`（docstring）vs `internal/dispatch/dispatch.go:77-100`、`local_backend.py:60-72` |
| 19 | `docs/AGENTS.md`/`SECURITY` 说 Strix 子代理可受 scoped token；worker 可调 `strix_scan` | 当前 worker 的 MCP 禁用 `strix_scan/pull`；Strix 容器网络不受 egress；两条都不支持旧文字 | `claudecode.py:41-49`；`docs/AUDIT-2026-12-10-PROGRESS.md:340-343,354`；`docs/SECURITY-AUDIT-FINAL-2026-12-08.md:56` |
| 20 | `README` 说“MCP 16 工具”、`bin/cairn-mcp` 16；`prompts/controller` 18 | 当前代码 18 | 见 #8 |
| 21 | 旧 `docs/SERVER.md` 说 `lib/core.py` 定义全局 key 优先级、`sync.remote` 等 | Go 的 `internal/config/config.go:212-266` 已重写；文档未跟进 | `docs/SERVER.md:31-54,172-185` vs `internal/config/config.go:212-266` |
| 22 | Strix hint 安全：只对 budget marker 做 strip，报告 sanitizer 只覆盖 facts/hints | intent/asset 在 `report.Show` 未 sanitize；目标可控的 notes/title 直接入 hint | `internal/report/report.go:74-115`；`internal/strix/pull.go:183-240`；`internal/strix/parse.go:357-386` |

---

## 8. 建议的验收顺序（面向 ARTEX 迁移）

1. **先冻结旧链路，禁止双写**：停 timer、停 dispatch/controller、关闭 Mac 隧道、吊销 API/MCP token；将 Cairn 设为只读副本。验收：旧 `cs`/MCP 写请求全部 401/403，旧 systemd 服务不再被拉起。
2. **数据导出/迁移干跑**：旧 project/fact/intent/hint/asset/finding/receipt/Strix run → ARTEX；先 dry-run，核对计数、ID 映射、证据路径/hash、状态映射、goal/origin/complete 语义；再 apply。
3. **统一账本与路由**：落 `llm_usage.usd`/price、`llm_routing_policies/state`；对一条任务验证“从 cheap 起、失败升档、成功回档、关键路径、日预算、预算超支不升级、402 熔断、attempts 耗尽置 blocked/exhausted”。验收包括重启后状态不丢。
4. **Strix runner + sidecar**：验证 MCP 扫描→receipt→pull→coverage/候选 finding→ARTEX worker 复现；验证 6h 复用、每日 6 次、target 锁、归属、`STRIX_TELEMETRY=0`、容器出口白名单。
5. **网络/凭据隔离**：验证 native/Claude CLI/Strix 三条路径的出站目标都受 task_scope allowlist；worker/容器拿不到 master model key；scoped token 只能访问自己 task；恶意 finding/hint 注入在 UI/报告/提示词三层被处理。
6. **删旧代码/文档**：按 §6 清单删除/归档，更新 ADR/README/CLAUDE/SERVER；清理旧密钥、镜像、transcript、runs 和 systemd unit；保留只读迁移快照直到负责人签字。

---

### 附：本次审计中使用的核心证据文件

- 控制面：`internal/controller/controller.go`、`tick.go`、`prompts/controller.md`、`docs/systemd/cairn-controller-tick.*`、`bin/cs`、`cmd/cairn/main.go`
- 调度/路由/预算：`cairn/cairn/src/cairn/dispatcher/scheduler/loop.py`、`graph_signal.py`、`costs.py`、`dispatcher/prompts/default/*.md`、`config/refuseless.yaml`、`internal/dispatch/dispatch.go`
- 数据/API：`cairn/cairn/src/cairn/server/db.py`、`services.py`、`app.py`、`routers/*.py`
- MCP/Strix：`internal/mcp/server.go`、`internal/mcp/probe.go`、`internal/strix/scan.go`、`pull.go`、`parse.go`、`lock.go`、`ledger.go`、`cost.go`、`internal/ops/setup.go`、`receipts.go`、`wait_receipt.go`
- 安全：`internal/egress/egress.go`、`internal/dnsfilter/dnsfilter.go`、`bin/worker-sandbox`、`bin/setup-worker-user`、`bin/setup-worker-egress`、`docs/systemd/*`、`docs/AGENT_PRIVACY_POLICY.md`、`cairn/cairn/src/cairn/dispatcher/prompts/privacy.md`
- 验证记录：`docs/AGENTS.md`、`docs/COST-POSTMORTEM.md`、`docs/AUDIT-2026-12-10.md`、`docs/AUDIT-2026-12-10-PROGRESS.md`
- ARTEX 对照：`ruoji6/ARTEX/db/schema.sql`、`db/llm_usage.go`、`server/task_llm.go`、`server/engine.go`、`server/engine_workers.go`、`server/engine_timeout.go`、`server/mcp_server_tools.go`、`server/task_control.go`、`agent/planner.go`、`agent/worker.go`、`traffic/*.go`、`guard/guard.go`、`docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md`
