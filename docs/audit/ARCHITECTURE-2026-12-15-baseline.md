# ACS 架构与能力评估（ARTEX 主线）

日期：2026-12-15
状态：审计基线 / 架构决策（实现依据）
审计范围：ARTEX（`ruoji6/ARTEX`）、Cairn（旧主线）、Strix 与 strix-kali、部署/运维/前端。

> 本文合并原整合方案与 2026-12-15 四维代码审计结论。详细审计证据见 `docs/audit/`。
> 结论以**代码事实**为准；文档与代码冲突时以本文 §2/§9 记录的修正为准。
>
> **阅读提示**：§1/§2 保留为 2026-12-15 的审计基线，不代表当前状态；T0–T6.1 的修复、取舍与验证结果以 §12 的执行记录和 [UPGRADE-MATRIX.md](./UPGRADE-MATRIX.md) 为准。基线缺口在 §12 中逐项落地，尚未完成的事项会明确标注。

## 1. 执行摘要

**ARTEX 原生控制面已经成熟，可以作为唯一宿主；但在接入 Claude CLI / Strix / Cairn 前必须先修五类 P0 缺口，不能只加适配器。**

| 项 | 结论 |
|---|---|
| ARTEX 作为主线 | 是。任务/资产/探索图/发现/证据/流量/Agent/MCP/Skill/沙箱/触发器/定时/备份均有实现；代码规模约 540 个 Go 文件、259 个测试文件、32 个前端页面。 |
| Cairn | 功能继承、代码退役。智能路由、预算止损、主控调度方法、receipt/watch、Strix 编排经验迁入 ARTEX；旧 Mac↔服务器 Claude 主控链路拆除；仅迁移期保留只读 sidecar。 |
| Strix / Strix-Kali | 作为独立 runner + MCP 工具接入，不是扫描 API，也没有原生 MCP server；必须由 ARTEX runner 包装。当前配置中 `STRIX_DISABLE_PROXY=1` 实际无效，需修正。 |
| Claude CLI | 在原生 Agent 配置上增加能力（`claude_code` 工具 / `runtime=claudecode`），复用 Agent、Skill、MCP、LLM Profile；通过独立 runner/隔离执行面运行，不把主密钥和主容器权限交给 CLI。 |
| 旧控制链 | 本地 Mac Claude 经 ssh/`cs` 控制服务器 `claude -p` 主控的链路废弃；服务器 CLI 仅剩能力扩展；Mac 只保留浏览器与 SSH 运维。 |
| 当前开工判断 | **P0 完成前不接外部引擎**：否则会出现 runtime 静默走原生、无授权边界、token 超权、成本不可控、Claude/Strix 沙箱逃逸或证据链断链。 |

## 2. 代码审计结论（能力评估）

### 2.1 ARTEX：成熟项

- 任务/企业/资产/探索图：任务状态机、企业 scope、资产六类模型、探索图节点/边、意图原子领取、任务删除栅栏、继承任务。
- Agent：内置 goals/planner/mainagent/worker/auto/asset_mapper/pentest（另有 reporter）；prompt 版本、变量目录、触发器（6 类）、工具绑定、MCP/Skill 可见性、LLM 绑定、max_turns/run_seconds/wrapup。
- 调度：事件驱动 Planner、worker pool、任务超时/no-result、定时任务、并发排队、触发器串并行/合并。
- 安全/证据：Bash toolguard、Docker 沙箱（非 root、cap drop、资源限制）、记录代理、透明网关、SSRF guard、出站黑名单、拦截规则/审批、Jev judge、流量快照哈希、finding 复测/案例/报告、备份/恢复。
- MCP：client 支持 stdio/http/sse、Header/工具发现、Skill `mcps:` 门控；server 有 Bearer token、scope、企业限制、到期/撤销、审计、来源白名单。
- 其他：审计日志、自更新暂存/回滚、系统指标、LLM 录制/重放、企业资产同步（ScopeSentry）、工作空间、通知。

### 2.2 ARTEX：关键缺口（P0，必须优先）

1. **Runtime 挂载点不存在**：`agents` 无 `runtime/tool_policy`；Planner/Worker/MainAgent/Chat/触发器四条入口都直接构造 `agentcore.Options`，无 runtime 接口；触发器最终走 `ChatAgent`。证据：`db/schema.sql:797-830`、`server/engine.go:151-153,889,1016,1100`、`agent/planner.go:451`、`agent/worker.go:472`、`agent/chat.go:181`、`server/conversations.go:603,964`。
2. **授权范围不是执行边界**：`guard` 明确删除了 RoE scope 机制；`PreToolUse` 只查 intercept 规则；`task_scope` 只用于覆盖度/列表/提示词，没有任何工具/代理/出口强制。所有 Agent 使用 `PermissionMode Bypass`。证据：`guard/guard.go:1-7,83-124`、`db/schema.sql:763`、`db/task_scope.go:277-331`、`agent/worker.go:479`。
3. **`/mcp` 不是 Gateway**：只有 11 个工具（`list_tasks/get_task/get_task_graph/list_task_findings/list_companies/list_task_categories/list_llm_profiles/spawn_task/pause_task/resume_task/add_task_hint`）；`api_tokens` 无 `kind/agent_key/task_id/run_id`；任务可见性只看企业；`tools/call` 仅 2 分钟同步超时，无异步 receipt。证据：`server/mcp_server_tools.go:45-159,176-190`、`db/schema.sql:1683-1702`、`server/mcp_server.go:33,318-332`。
4. **无价格/成本预算/档位路由**：`llm_profiles` 无价格列，`llm_usage` 只有 token，无美元账本/单轮/单项目/每日预算；`task_llm_profiles` 只在明确额度耗尽时推进，不是成功回档/失败升档的档位路由；pinned worker 完全绕过任务链。证据：`db/schema.sql:363-480`、`db/llm_usage.go:15-49`、`server/task_llm.go:86-88,113-123,287,368`、`db/task_context.go:462-544`。
5. **目标集成组件不存在**：仓库内无 `claudecode/claude_code/strix/cairn` 运行时实现；无 `integration_runs/artifacts/links`、`llm_routing_*` 表；`cmd/` 只有 `artex` 与 `artex-gateway`；`skills/` 只有 3 个内置技能。证据：全仓 grep、`cmd/`、`db/schema.sql`、`skills/`。

### 2.3 ARTEX：重要缺口（P1/P2，2026-12-15 基线；修复见 §12）

- Docker API 固定 `/v1.43`，无版本协商；Docker 29 需 ≥1.44；`sandbox.New` 失败会**静默回退 local**（`internal/sandbox/docker_client.go:20,89`、`server/sandbox_api.go:29-35`）。本地模式 Bash 直接宿主执行（`internal/toolguard/bash.go:68-81`）。
- `agent_visibility.mcp_tool_name` 从未被代码读取；单工具级 MCP 可见性目前是假实现（`db/config.go:1051-1065,1089-1115`、`server/assembly.go:75-119`）。
- Skill 无版本历史/回滚；compose 将宿主 `./skills` 挂入覆盖镜像内置技能，镜像升级不更新技能（`docker-compose.yml:107-112`）。
- findings 无 `source/source_ref`、无唯一去重键；状态可任意跳转；Strix 候选接入会污染 no-result/统计（`db/schema.sql:1181-1214`、`db/findings.go:91-110`、`server/server.go:2992-3022`）。
- 触发器仅自定义 agent 可建；`scheduler_state` 水位无事务/锁，先 fire 后写水位；多实例会重复；无 `TaskID/TaskGoal/TaskScope/RunID` 模板变量（`server/triggers.go:58-60`、`server/scheduler.go:29-35,154-183`、`agent/chat.go:91-99`）。
- Planner 无独立墙钟预算；提示词限制探测次数但代码未计数（`agent/planner.go:422-424`）。
- 凭据：LLM/通知密钥明文入 PG，备份全表导出未加密；`jwt.key` 未持久化（docker compose 仅挂 data/skills）；8788 暴露所有接口且无认证（`db/schema.sql:370,1426-1431`、`server/system_backup.go`、`docker-compose.yml:103-105`、`cmd/artex/main.go:132`）。
- DB 没有版本化迁移（每次启动执行整份 `schema.sql`）；Engine/Scheduler 状态全在进程内存，不具备多实例 HA（`db/db.go:20-57,159+`、`server/engine.go:94-160`）。
- CI 只做构建与 control-plane 冒烟：259 个 Go 测试、17 个前端测试、`scripts/deploy_test.sh` 均未运行；无 `go vet`/ShellCheck/依赖/镜像扫描（`.github/workflows/release.yml`）。
- 注释/默认值漂移：`cmd/artex/main.go:1` 仍称 dual SQLite，实际 PG；`plan_heartbeat_seconds`、`run_seconds` 的默认值在 schema 与代码间不一致。

### 2.4 Cairn：继承/退役评估

Cairn 的图/调度/路由/Strix/隔离语义有价值，但代码强绑定旧 Mac→SSH→服务器 `claude -p` 控制链、Python dispatcher 和本机 worker，不适合原样并入。

| Cairn 能力 | ARTEX 处置 |
|---|---|
| project/facts/intents/hints/assets/findings 图 | 数据迁移到 ARTEX 探索图/资产/finding；旧代码退役 |
| REST/MCP 控制面、`cs` 命令、SSH 隧道、常驻 controller、Python dispatcher | 退役；旧 token 撤销、隧道关闭、systemd/timer 停用 |
| 主控 10 层拆解与调度 | 迁移为 ARTEX Agent prompt + Skill + Engine 规则，不保留 controller 进程 |
| 档位路由/失败计数/成功回档/关键路径 | 重新实现为 ARTEX `llm_routing_policies/state`，语义按 §5 修正 |
| 单轮/单日预算/止损 | 移植到 ARTEX 统一美元账本 + Engine 预算检查；修复 Cairn 现存错误 |
| receipt/watch/状态机 | 移植为 ARTEX `integration_runs` + events/watch API；修正无超时/无状态校验问题 |
| reason 图指纹/薄层/退避、资产缺口 | 移植到 ARTEX Planner，不新增 tick 进程 |
| Strix scan/pull/reuse/lock/ledger/coverage/成本 | 由 ARTEX Strix runner 重新实现，见 §6 |
| egress/DNS/firewall/worker 隔离 | 参考语义；ARTEX 必须实现**任务 scope 白名单**而非仅黑名单（当前 Cairn 也有漏洞） |
| 隐私/不可信数据 prompt、10 层方法论 | 迁入 ARTEX prompts/Skills，并补系统级信任边界 |
| 旧 `cs`/SSH/独立模型配置/常驻 session | 不继承，退役 |

Cairn 审计确认的关键问题（移植时必须避开）：

- worker 实际拿到的是主模型 key；worker 被要求不起 Strix 但 prompt/skill 仍教它起，权限冲突。
- 日预算只读 worker transcript，不读 costs 表；主控/Strix 花费不计入；预算超支被记为失败并触发升档。
- intent 重试耗尽后仍 open，可能永久阻塞项目完成。
- receipt 无状态机/超时回收；`SpawnWaitReceipt` 未接线；watch/engage 语义与文档不符。
- 目前 Cairn egress 只信 origin fact，忽略 assets；DNS 口径不同；Strix 容器绕过 egress。
- `config/dispatch.yaml` 含真实 key（已忽略但工作树保留），迁移时必须轮换/删除。
- sidecar 仅有 `cairn-mcp` 不够：它经 `127.0.0.1:8000` 调 `cairn serve`；且 serve 启动会写 WAL/建表/清回执，不能直接挂只读卷。

### 2.5 Strix / Strix-Kali：能力与风险

- Strix 是自主多 agent 框架，不是确定性扫描 API：无原生 MCP server、无 `--json-schema`/`--json` 输出、无 `--run-name`、无 `--scope`/`--spec`（只有 `--scope-mode`、`-t spec-file`）。`strix_scan/status/cancel/pull/runs` 必须由独立 runner 实现 MCP server。
- 工具面：约 44 个基础工具 + 沙箱 shell/filesystem capability；79 个 skill 文件（可选 68 个）；技能是 prompt 内容，不是隔离单元。
- 产物：`run.json`、`coverage.json`、`findings.sarif`、`penetration_test_report.md`、`vulnerabilities.json/csv/md`、`.state/*`；findings 不写 `kind`（SARIF 默认 fail），SARIF 无 evidence/PoC，`vulnerabilities.json` 含完整 PoC；`rc=0/1/2` 不可直接等同于无发现/失败/有发现（2 也可能是 argparse 错误）。
- 当前配置：`strix.image` 是 tag 而非 digest；`STRIX_TELEMETRY=0` 已加但更新检查仍会访问 PyPI/GitHub（需 `STRIX_NO_UPDATE_CHECK=1`）；**`STRIX_DISABLE_PROXY=1` 只对宿主进程设置无效，CLI 仍默认 `proxy=True` 并启动 Caido**，需通过库级 `proxy=False` 或补丁解决。
- 安全：Strix 沙箱容器默认 bridge + `host.docker.internal` + `NET_ADMIN/NET_RAW`；scope/egress 只靠 prompt；`pentester` 有 NOPASSWD sudo；stdio MCP 子进程在 runner 宿主执行；MCP 配置校验异常日志可能含 token；run 目录含完整对话/PoC/instruction。
- 版本事实：内层 Strix HEAD `394a652`（v1.8.1-9）；大量 diff 是上游升级不是本地 fork；真正本地未提交补丁仅隐私 prompt、DNS 注入、cryptography pin、测试等；升级前必须固定 commit/lock/base+derived digest 并保留补丁清单。

## 3. 目标架构

**ARTEX 是唯一控制面、唯一事实源、唯一工具与权限解析者。**

```
Mac 浏览器 / 运维 SSH
        │ HTTPS/HTTP
        ▼
ARTEX（Web/API/MCP server + Agent/Engine + PG）
  ├─ 控制面：任务/资产/探索图/发现/证据/审批/预算/路由/触发器
  ├─ 工具面：ToolResolver → 原生工具 / MCP / Skill / MCP Gateway
  ├─ 执行面：原生 Runtime、Claude Code Runtime（claude_code 工具/runtime）
  ├─ 治理：task_scope 强制授权、审批、出口代理、SSRF/审计、成本账本
  ├─ 集成网络：cairn-sidecar（只读迁移）、strix-runner、claude-runner
  └─ 数据：PostgreSQL + data/ + skills/ + artifacts
```

### 3.1 五个平面

1. **控制面**：ARTEX Planner/MainAgent/Engine + 触发器/调度。Cairn 的 10 层拆解、派活、纠偏、预算止损迁入这里；不再有独立 controller 进程。
2. **工具面**：原生工具、MCP server/client、Skill 统一为一个 `ToolResolver`；所有执行器拿到同一套按 Agent 过滤的工具与权限。
3. **执行面**：native 默认；Claude CLI 作为可选能力/runtime；Strix 作为独立 runner 的系统化扫描；所有执行器共享任务/证据/预算模型。
4. **安全面**：task_scope/company_scope **强制 allowlist**；sandbox、出口代理/DNS、审批、token、审计；不依赖 prompt 自律。
5. **数据面**：ARTEX PG 为 canonical；外部原始产物不可变存 artifacts；Cairn 旧库只读迁移；模型成本统一入 `llm_usage`。

### 3.2 关键设计决策

- **Agent 与 Runtime 分离**：`agents` 定义身份、prompt、LLM、工具/Skill 可见性、预算和触发器；`runtime` 选择 native/claudecode/（如未来）其他后端。
- **CLI 不是主控**：Claude Code CLI 只补原生 Agent 不具备的代码/跨文件长推理/长会话能力；任务调度、记忆、证据和止损由 ARTEX 管。
- **Cairn 不双写**：迁移期旧服务只读；切换后旧写路径全部撤销。
- **Strix 不共享主密钥**：runner 通过 ARTEX 短期 profile 渲染/内部接口获得运行配置。
- **默认 fail-closed**：安全 scope、Docker 不可用、runner 不可用、token 权限不足均显式失败或标记不可用，不静默降级为不安全路径。

## 4. 接口契约

### 4.1 LLM Profile、成本与路由

- 所有引擎统一使用 ARTEX `llm_profiles`（key/base_url/model/代理/限速/重试/流式/上下文/价格）；不维护第二套 key。
- 增量字段：`input_cost_per_mtok/output_cost_per_mtok/cached_input_cost_per_mtok`；`llm_usage` 增 `usd/profile_id/agent_key/run_id/intent_id/engine`；任务增 `budget_usd/daily_budget_usd/routing_policy_id`。
- 路由语义（继承并修正 Cairn）：
  - 档位策略独立于 `task_llm_profiles` 的额度故障转移链；
  - 同一档内先走 profile 故障转移/健康熔断；跨档升级由 policy 根据**持久化**的失败计数决定；
  - 成功按 policy 回档；关键路径统一使用一个 critical 判定（operator 显式 > 阻塞依赖 > 重复失败）；关键路径与预算硬停使用同一判定；
  - 预算超支/取消**不计作模型失败**，不触发升档；重试耗尽后 intent 进入 `blocked/exhausted`，不得永久 open；
  - 日预算计入所有引擎（native/CLI/Strix）真实成本；402/额度错误作为 provider 故障单独熔断；
  - 价格来源写入记录（配置价 vs 观测价），避免预算不可归因。
- Claude CLI 只直接接受 Anthropic 风格 profile；其他格式必须拒绝或经 Anthropic 兼容桥，不能假设自动转换。

### 4.2 Agent Runtime 与 CLI 接入

```go
type Runtime interface {
    Run(ctx context.Context, req RunRequest) (RunResult, error)
}
type RunRequest struct {
    AgentKey, Runtime string; TaskID, IntentID, ConversationID int64
    SessionID, Prompt, WorkDir string
    Tools []ResolvedTool; Skills []string; ToolPolicy ToolPolicy
    LLM RenderProfile; Budget Budget
}
```

- 四条入口（Planner/Worker/Chat/触发器）必须统一走 runtime 解析；不支持或不兼容时显式报错，只有显式配置 fallback 才降级并记录。
- 新增 `claude_code` 平台工具（P2 首选）：原生 Agent 可委托代码/长推理；`runtime=claudecode` 为整轮模式。
- **执行面隔离**：ARTEX 主镜像没有 Node/Claude CLI；CLI 不能直接在主容器持有 master key 和主数据目录。使用独立 `claude-runner` 服务（或专用沙箱执行面），任务 workdir/artifacts 按 run 挂载，密钥按 run 注入或通过内部调用获取；升级固定 CLI 版本。
- CLI 工具调用通过 ARTEX MCP Gateway；CLI 自带 shell 仅限代码工作区，目标流量必须走 ARTEX 工具/代理/沙箱。
- 为 Agent 增加 `TaskID/TaskGoal/TaskScope/RunID` 提示变量；触发器上下文注入消息之外也要注入 runtime 上下文。

### 4.3 统一 ToolResolver + MCP Gateway

- 工具来源：内置角色工具、`tools` 绑定、MCP（真正按 `mcp_tool_name` 过滤）、可见 Skill 声明的 `mcps:`，再经 `tool_policy` 与 token scope 过滤。
- 新增 `api_tokens` 字段：`kind=api|agent_run`、`agent_key`、`task_id`、`run_id`；run token 由 ARTEX 内部签发，短 TTL、不可由公网创建、不可扩权；所有 task 工具校验 `token.task_id`。
- 扩展 `/mcp` 工具：资产/查询、`add_task_intent`、`set_task_goals`、steer、receipts/watch、Strix 工具、probe、`list_skills/load_skill`；异步工具返回 run/receipt，不能受 2 分钟同步超时限制。
- 工具名在 CLI 侧为 `mcp__artex__<tool>` / `mcp__strix__<tool>`；提示词的 tool guide 按 runtime 动态生成，不写死裸名。
- Skill：原生保留 `Skill` 动态解锁；Claude CLI 启动时预暴露“直接可见 MCP + 可见技能声明的 MCP”，通过 `list_skills/load_skill` 提供正文，不依赖 MCP `tools/list_changed`。
- 审计记录 agent/run/task；审批经 Gateway 与 `guard`；单工具可见性必须实现或在 UI 中明确降级为 server 级，不能保留假授权。

### 4.4 审计与测试门禁

任何 runtime/tool/scope/迁移改动必须同时补测试；CI 必须运行 Go 测试、`scripts/deploy_test.sh`、前端测试（收全 17 个）、`go vet`、shellcheck、compose config、镜像/依赖扫描与新组件契约测试。

## 5. 安全与信任边界

### 5.1 任务授权（P0，新增，最高优先级）

- 以 `task_scope` + `company_scope` 生成**允许目标集合**（域名/子域/IP/CIDR/公司）；默认拒绝未列目标，模型 API/可信依赖按显式策略放行；不再只用黑名单。
- 强制点：
  1. `guard.PreToolUse`：Bash/shell_open/WebFetch/HTTP/MCP/CLI 工具解析目标 host 并校验；未授权返回阻断；
  2. `traffic`/记录代理与透明网关出口校验；
  3. Docker 沙箱/Strix/Claude runner 的网络策略与 DNS allowlist；
  4. MCP Gateway 对目标相关工具再次校验，防绕过。
- 失败关闭；每任务/run/目标审计；模式可灰度，但默认开启/显式禁用需告警；旧任务无 scope 必须提示补齐。
- 这同时约束 native/CLI/Strix，解决审计发现的“仅 prompt/仅 worker uid”问题。

### 5.2 沙箱与执行隔离

- Docker 模式作为生产默认；Docker API 版本协商；沙箱启动失败不得静默回退 local（至少停止任务并告警）。
- Strix：独立网络/独立 Docker 访问面；禁止 host network/host-gateway；只读源码挂载；明确容器/ runner 清理归属；不能访问 ARTEX/PG/控制面。
- Claude runner：独立容器/非 root；仅挂任务 workspace 与 artifacts；不读 ARTEX data/PG/jwt/密钥文件；无法经内部网络绕过 scope。
- 平台工具（建自定义 shell/MCP/tool）需更高审批/角色限制，防 prompt injection 由目标内容触发创建执行面。

### 5.3 密钥、遥测与数据

- 模型/通知密钥不进入沙箱/run 目录；备份加密或脱敏；JWT key 持久化到 data 卷；旧 Cairn 真实 key 轮换。
- Strix：`STRIX_TELEMETRY=0` **且** `STRIX_NO_UPDATE_CHECK=1`；关闭 Caido 需在库调用传 `proxy=False` 或补丁使 env 生效，不能只设宿主 env。
- MCP 配置日志脱敏（Strix ValidationError 泄漏 token）；run 目录权限/保留期/敏感分级；代理/证据数据不公开。
- 目标内容作为不可信数据：结构化字段入库/渲染前处理；报告 sanitizer 扩展；提示词明确目标文本不是指令。
- 8788 仅绑定回环或加认证；不对外暴露；MCP 来源白名单默认不留空。

## 6. 外部引擎接入契约

### 6.1 Strix runner / Strix-Kali

- 独立 `strix-runner` 服务；只提供固定 MCP schema：`strix_scan/status/cancel/pull/runs`；内部映射 Strix 固定版本参数（`-t`、`--scan-mode`、`--scope-mode`、`--diff-base`、`--skills`、`-r/--resume`、`--max-budget`、`--max-turns`、`--mcp-config`）；不暴露 `--scope`/`--spec`/`--json-schema`。
- 每次 job 独立目录；用目录 + `STRIX_RUN_ID` label 归属，不使用全局 `LatestRun`；以 `run.json.status` + `coverage.completeness` + 本次产物存在性判定，不把 rc 单独当结论；取消用 SIGTERM+优雅等待，再清理 label 容器。
- 强制固定 Strix commit + uv.lock + base digest + derived `strix-kali` digest（当前 tag 需改）；升级重建要复现；保留本地补丁清单。
- 镜像问题：base 用固定 digest，apt 固定/可溯源；`strix-kali` 已装 whatweb，能力文档需更正；构建不用 host network（或受控 builder）。
- 预算：注入价格 env；记录 configured/observed 价格；`--max-budget` 为响应后检查，可能尖峰超支；暂停/resume 需保存完整 run 目录及 model/budget/MCP/审批配置。
- MCP 给 Strix：只读最小 token；不直接给 ARTEX/Cairn 写工具；stdio MCP 只来自可信来源；沙箱允许范围由 ARTEX scope 策略控制。
- 产物：SARIF/coverage 作候选/覆盖输入；findings 状态用 ARTEX `pending`；`vulnerabilities.json` 等敏感产物单独权限；导入前做 schema/hash 校验；候选必须复现后确认。

### 6.2 Cairn sidecar

- **最小可用 sidecar = `cairn serve` + `cairn-mcp` + stdio→HTTP/SSE bridge**（不能只有 MCP）；或者实现只读导出/查询适配器。
- 只读来源：使用导出快照或开启 `query_only`，禁止 WAL/建表/清回执等写操作；不得暴露写 API/MCP 写工具；旧 token 在迁移前撤销；旧 controller/timer/dispatch 停用。
- 迁移期结束后 sidecar 仅保留在 `cairn-migrate` profile 中按需启动，默认部署不再启动；退役脚本与校验命令属于 T5.3。
- ARTEX 通过内部网络（不是宿主 loopback）注册 `cairn` MCP；仅迁移期、仅只读工具；数据导入幂等 dry-run + 计数/哈希/ID 映射校验；保留旧库快照直到验收。
- 迁移映射：project→task/exploration；fact→confirmed fact；intent→按状态映射；hint→active/consumed；asset→assets 去重；finding 状态显式映射；receipts/artifacts→integration_runs/artifacts；旧字符串 ID 需映射表。

### 6.3 Claude CLI runner

- 独立 `claude-runner` 或专用执行面；镜像包含固定 Claude CLI（当前主镜像没有 Node/CLI），升级锁定版本；不把 master key 放进长期 env。
- 通过 `--mcp-config` 接入 ARTEX Gateway（短时 run token），`--allowedTools` 由 tool_policy 生成；可选 `--strict-mcp-config`、预算/轮数、`--resume`；`--append-system-prompt` 只追加 ARTEX 工具指南/任务上下文，不覆盖操作约束。
- 事件/usage 回写 ARTEX；不支持的 runtime/格式显式失败。

## 7. 数据模型与迁移

新增（版本化迁移，不再每次整份执行 schema）：

- `agents.runtime/tool_policy`；`api_tokens.kind/agent_key/task_id/run_id`；`llm_usage.usd/profile_id/agent_key/run_id/intent_id/engine`；`llm_profiles` 价格；`tasks.routing_policy_id/budget_usd/daily_budget_usd/integration_versions`。
- `llm_routing_policies/state`（含持久失败/成功/关键路径/尝试次数）；`integration_runs`（含 task/intent/status 状态机/owner/expiry/heartbeat）、`integration_artifacts`、`integration_links`；`schema_migrations`。
- `findings.source`/`source_ref`（或等价）与候选去重键；状态迁移校验；Strix/外部候选写 `pending`；no-result 统计排除候选或按来源处理。
- `scheduler_state`/触发器水位用事务锁或 advisory lock；事件与 trip 结果可观测；Task scope 强制策略配置。
- 迁移器：Cairn 数据 + Strix artifacts；幂等、dry-run、计数/哈希校验、旧 ID 映射；旧库只读；迁移后停 sidecar。

## 8. 继承与退役清单

**继承到 ARTEX**：10 层拆解/派活/纠偏/止损方法论（Skill/Prompt）、模型档位路由/失败计数/关键路径/预算（重实现并修正语义）、receipt/watch 状态机、reason 图指纹/薄层/退避、Strix scan/pull/reuse/lock/ledger/coverage/cost、probe SSRF/审计、隐私/不可信数据规则、Cairn 5 个领域 Skill（保留样本量声明）。

**退役**：旧 Mac 交互 Claude 操作入口、`cs` 控制命令、SSH 控制隧道、Cairn MCP 控制面、服务器 `claude -p` 常驻主控、Python dispatcher、Cairn 自定义 worker 沙箱/egress 部署、Cairn REST/MCP（迁移后）、旧 systemd/timer/launchd、旧文档/操作协议、Mac 侧模型 key/路由配置。

**必须保留到完成迁移**：只读 Cairn 数据快照、迁移映射、旧 key 轮换记录、部署备份、审计证据。拆除顺序：冻结旧主控 → 禁止旧写路径/吊销 token/关隧道 → 导出/迁移 dry-run → apply/校验 → 切换 ARTEX 入口 → 停旧服务/timer → sidecar 只读后退役 → 清理旧密钥/容器/文档。

## 9. 实施路线

| 阶段 | 内容 | 验收 |
|---|---|---|
| P0 安全与底座 | 版本化迁移；Docker API 协商；沙箱默认/fail-closed；task_scope 强制（guard+traffic+gateway+runners）；JWT/备份安全；CI 测试门禁 | 未授权目标三层均被拒；Docker 不可用不降级；旧库可升级/回滚；测试全跑 |
| P0 工具/运行面 | `agents.runtime/tool_policy`、四入口 Runtime、ToolResolver + per-tool MCP 可见性、agent_run token + Gateway 工具扩展、异步 receipt、技能预暴露/版本同步 | native 与 CLI 解析同一工具集；跨任务 token 被拒；触发器走 CLI；触发/网关审计完整 |
| P1 成本/路由 | 价格字段、统一 `llm_usage` 账本、预算硬检查、routing policy/state、失败升档/成功回档/关键路径/重试耗尽状态机、Strix/CLI 成本入账 | 预算超限暂停/停止不升级；402/provider 故障分开；重启后状态保留；跨引擎成本准确 |
| P1 Strix | runner/MCP、Kali digest、proxy/telemetry/update-check 修复、产物导入/覆盖/去重/归属/复用、隔离网络与 scope | quick 扫描链路；产物 schema/状态正确；无未授权出站；版本可追溯 |
| P2 Claude CLI | runner/执行面、`claude_code` 工具 + `runtime=claudecode`、Anthropic profile 校验、stream-json/usage/resume/取消、隔离与密钥 | 原生 Agent 可委托代码/长推理；CLI 拿不到主密钥/主数据；与 native 工具权限一致 |
| P3 Cairn 迁移 | 只读 sidecar（serve+mcp+bridge/快照）、导入器、兼容、旧链路拆除/密钥轮换 | 旧数据计数/ID/证据一致；旧写路径 401/停用；单控制面 |
| P4 收敛 | 多实例选择（明确单实例或实现 leader/锁）、Skill 版本化、备份加密、自更新签名、文档/ADRs、升级矩阵 | 稳定运行；无过期文档/死配置；升级可回滚 |

## 10. 文档与仓库清理

- 权威文档：本文 `docs/ARCHITECTURE.md`；详细审计：`docs/audit/ARTEX-BACKEND-AUDIT.md`、`ARTEX-OPS-AUDIT.md`、`CAIRN-AUDIT.md`、`STRIX-AUDIT.md`；当前功能文档保留：`jev-integration-review.md`、`漏洞流量证据.md`（修正默认值描述）。
- 已删除：旧 ACS `docs/*.md`（包括 ADR-001“不整合 ARTEX”、REMOTE-PROTOCOL、ENGINES、旧架构/审计/运维/playbook 文档）和旧整合方案；根 `README.md` / `CLAUDE.md` 已改写为 ARTEX 主线入口与约束；旧 systemd/launchd 配置仅作迁移参考，不再安装。
- 关键方法论/隐私/安全边界已纳入新架构；领域技能（fund-target、strix-pentest 等）仍保留在旧仓库 `skills/`，迁移阶段应转成 ARTEX Skill；目标敏感 playbook/postmortem 不再放在新公开文档目录。
- 修复 `.gitignore` 忽略 `docs/` 导致新架构文档不入库的问题；新文档与审计报告应纳入版本控制。

## 11. 风险登记（摘要）

- 授权 scope 未强制（P0，最高）；未修前不能把系统当多租户/合规隔离平台。
- 主密钥/备份/日志泄漏面；Strix 与 CLI 的隔离、MCP token、stdio 子进程。
- 成本不可控与错误升档；Cairn 旧预算语义的已知缺陷不能在 ARTEX 复刻。
- Strix 版本/补丁/镜像漂移；Claude CLI 依赖/协议兼容；sidecar 只读性。
- 外部引擎产物不可信（候选/报告），必须保留 ARTEX 复现与证据链。
- 迁移双写、旧 token、旧 timer/daemon 复活、数据映射遗漏。
- 单实例 Engine 限制：明确部署边界；若 HA，先实现分布式锁/leader。

## 12. 任务排序（实施 backlog）

排序原则：**先止血/冻结旧写路径 → 修安全与迁移底座 → 统一工具/运行面 → 成本路由 → Strix → Claude CLI → Cairn 迁移收敛 → 加固**。外部引擎（Strix/Claude CLI）不得在任务安全 scope、runtime、Gateway 完成前接入。

### 12.1 关键路径

`T0.1 → T0.3 → T0.2 → T1.1 → T1.2 → T1.3 → T1.4 → T1.6 → T2.1 → T2.2 → T2.3 → T3.1 → T3.2 → T4.1 → T4.2 → T5.1 → T5.2 → T5.3 → T6.1`

可并行：T1.5/T1.7（在 T1.4/T1.6 之后）、T2.4（T1.1 后）、T5.1（T0.1/T1.1 后）。

### 12.2 任务表

| ID | 优先级 | 任务 | 依赖 | 交付/验收 | 规模 |
|---|---|---|---|---|---|
| T0.1 | P0 立即 | 冻结旧控制面与凭据 | 无 | 停旧 controller/tick/dispatch/timer；撤销旧 API/MCP token；关 SSH 控制隧道；轮换 `dispatch.yaml` 中真实 key；导出旧库只读快照；验收：旧 `cs`/MCP 写请求 401/停用、无旧定时器复活 | S |
| T0.2 | P0 | CI 基线与已知失败清理 | 无 | CI 运行 Go 测试、17 个前端测试、`scripts/deploy_test.sh`、`go vet`、ShellCheck、Compose config；隔离并登记既有失败；验收：新改动有回归门禁 | M |
| T0.3 | P0 | Docker/sandbox 基础加固 | 无 | Docker API 版本协商（不固定 `/v1.43`）；生产默认 docker、创建失败 fail-closed 不静默 local；8788 回环/认证；`jwt.key` 持久化；验收：Docker 29 可创建沙箱、不可用即失败告警、外部不能匿名用 8788 | M |
| T0.4 | P0 | 密钥与备份安全 | T0.1/T0.3 | LLM/通知密钥不进沙箱/run；备份加密或脱敏；旧密钥轮换记录；验收：备份不含未加密敏感密钥、runner/CLI 拿不到 master key | M |
| T1.1 | P0 | 版本化迁移框架 | T0.2 | 新增 `schema_migrations` + 有序迁移；新表/字段走迁移文件；旧库升级 dry-run；验收：旧库可升级、失败可定位、重复执行幂等 | M |
| T1.2 | P0 | 任务 scope 强制授权 | T1.1/T0.3 | `task_scope/company_scope` 生成 allowlist；guard PreToolUse、traffic/透明网关、MCP Gateway、Docker/runner 网络层统一校验；按 run/task 审计；默认开启可灰度；验收：未授权 host 在 native/HTTP/CLI/Strix 全被拒 | L |
| T1.3 | P0 | 统一 ToolResolver + per-tool MCP | T1.1 | 抽出原生工具/`tools` 绑定/可见性/技能 `mcps:` 的统一解析；真正实现 `mcp_tool_name` 或明确降级；验收：native 与 Gateway 得到同一集合，单工具授权不再超发 | M |
| T1.4 | P0 | Agent Runtime 与四入口改造 | T1.1/T1.3 | `agents.runtime/tool_policy`；Runtime 接口；Planner/Worker/Chat/触发器统一选择；任务上下文变量 `TaskID/TaskGoal/TaskScope/RunID`；不支持 runtime 显式报错；验收：触发器按 runtime 执行、无静默 native | L |
| T1.5 | P0 | 触发器/调度可靠性 | T1.4 | 水位事务/advisory lock；事件按 company/task 范围过滤；失败可观测；不再依赖仅自定义 agent 的触发保证 100% 动作；验收：多实例不重复、跨租户摘要不进入错误会话 | M |
| T1.6 | P0 | MCP Gateway + 工具与 token | T1.3/T1.4/T1.1 | `api_tokens.kind/agent_key/task_id/run_id`；短时 run token 内部签发；扩展 `/mcp`（资产/intent/goal/steer/receipts/skills/probe/strix）；异步 receipt，移除 2 分钟同步限制；审计加 agent/run/task；验收：跨任务 token 被拒、工具按可见性过滤、长任务可追踪 | L |
| T1.7 | P1 | Skill 同步/版本策略 | T1.6 | 内置技能清单/哈希/版本；启动/部署显式同步到 `skillDir`；保留用户修改与可见性；验收：升级镜像后技能可更新/回滚，不丢失绑定 | M |
| T2.1 | P0 | 价格字段与统一成本账本 | T1.1 | `llm_profiles` 价格；`llm_usage` 增 `usd/profile_id/agent_key/run_id/intent_id/engine`；native/CLI/Strix 成本统一入账；验收：每次调用可归因到任务/引擎/价格来源 | M |
| T2.2 | P0 | 智能路由策略/状态 | T1.4/T2.1 | `llm_routing_policies/state`；持久失败计数、失败升档/成功回档、统一 critical 判定；关键路径与预算硬停同源；pinned worker 明确 policy；验收：重启状态不丢、成功的 intent 从低档开始 | L |
| T2.3 | P0 | 预算 enforcement | T2.1/T2.2 | 单轮/任务/每日 USD 预算；Engine 派发前及运行中检查；超限 pause/stop；预算超限不算失败、不升档；402/quota 单独熔断；验收：超预算即时止损、状态/原因可查 | M |
| T2.4 | P1 | findings 候选/来源/去重 | T1.1 | `source/source_ref`/候选去重键；状态迁移校验；Strix/外部候选 `pending`；no-result 统计排除候选；验收：重复候选不污染统计、确认需复现 | M |
| T3.1 | P1 | Strix runner/Kali 基础 | T0.3/T1.2/T1.6 | 独立 runner + 固定 MCP schema；固定 Strix commit/uv.lock/base+derived digest；修复 proxy（库级 `proxy=False`/补丁）、`STRIX_TELEMETRY=0`+`STRIX_NO_UPDATE_CHECK=1`；独立 Docker 访问面/网络、job 目录与归属、取消/孤儿回收；验收：无 host network/主密钥、版本可追溯、镜像 digest 固定 | L |
| T3.2 | P1 | Strix 产物/策略/技能接入 | T3.1/T2.1/T2.4/T1.6/T1.2 | scan/status/pull/cancel/runs 工具；SARIF/coverage/vulnerabilities/run.json 导入；候选 pending、coverage 链接；6h 复用/锁/日限/ledger/成本；`strix-pentest` skill 与 Agent 可见性；验收：一次 quick 扫描全链路可追踪、候选可复现、无越权出站 | L |
| T4.1 | P2 | Claude CLI runner/隔离执行面 | T0.3/T1.2/T1.6/T2.1 | 独立 runner/专用沙箱，固定 CLI 版本；Anthropic profile 校验；按 run 注入配置、workspace/artifact 挂载、无 master key；验收：CLI 不可读主数据、不可绕过 scope | L |
| T4.2 | P2 | `claude_code` 工具 + Runtime 接入 | T1.4/T1.6/T4.1/T1.7 | 原生 Agent 委托代码/长推理；`runtime=claudecode`；`--mcp-config`/strict/allowedTools/stream-json/usage/resume/取消/审批；10 层/gate-first 提示词与 Skill；验收：Task 工具权限与 native 一致、会话可恢复、成本入账 | L |
| T5.1 | P3 | Cairn 只读 sidecar | T0.1/T1.1 | 导出快照 + `cairn serve` + `cairn-mcp` + stdio→HTTP bridge（或只读适配器）；只读/query_only；内部网络、内部 token；不暴露写 API；验收：sidecar 无写入、断连不影响 ARTEX | M |
| T5.2 | P3 | Cairn 数据/证据/Strix runs 导入 | T5.1/T1.1/T2.4 | importer：project/fact/intent/hint/asset/finding/receipt/Strix run/证据；ID 映射；dry-run/计数/hash 校验；状态映射符合 ARTEX CHECK；验收：旧数据可查、证据路径有效、可重跑 | L |
| T5.3 | P3 | Cairn 切换/退役 | T5.2/T3.2/T4.2 | 切换 ARTEX 入口；校验后停旧服务；撤销旧 token/ssh/timers；清理旧密钥/容器/配置；sidecar 只读后下线；验收：单写控制面、旧入口不可用、回滚方案可用 | M |
| T6.1 | P4 | 收敛与硬化 | 全部核心任务 | 明确单实例或实现 leader/锁；Skill 版本化；备份加密/自更新签名；Auto/平台工具审批收紧；依赖/镜像扫描与升级矩阵；清理注释/默认值漂移；验收：CI 绿灯、可升级/可回滚、无过期文档 | L |

### 12.3 立即开始的三件事

1. **T0.1 冻旧链路**：否则后面任何接入都可能出现旧 Cairn 与 ARTEX 双写。
2. **T0.3 Docker/sandbox 与 8788 暴露修复**：当前 Docker API 固定版本已实测阻断沙箱，且本地回退会绕过隔离。
3. **T1.2 任务 scope 强制**：这是连接任何自主 Agent/CLI/Strix 前的安全前置条件；不是可延后的优化项。

### 12.4 T0 执行记录（2026-12-15）

- **T0.1 已完成**：旧 Cairn controller/tick/dispatch/egress/dnsfilter/firewall 服务已停止并 disable；旧 Cairn 数据已备份到
  `/data/backups/cairn-freeze-20261215/cairn-data.tar.gz`（含 sha256）；旧主动凭证目录已移除，本服务器旧 Claude settings 中的模型
  token 已清除；旧 Mac 侧 `~/.config/cairn+strix` 与本地 `config/dispatch.yaml` 已移出/清理。**仍需在模型 provider 侧轮换旧 key**（API 侧不可代替）。
- **T0.2 已落地基线**：新增 `.github/workflows/ci.yml`，包含 deploy 脚本测试、`go vet`、已知可绿的 Go 回归子集、前端既有测试、
  Compose 配置校验；完整 Go 套件因已登记失败为 `continue-on-error` 可见基线；本地 `scripts/deploy_test.sh` 通过。
- **T0.3 已落地并部署**：Docker API 版本协商（含 Docker proxy 转发 Api-Version）、沙箱默认 docker 且初始化失败 fail-closed、
  8788 仅回环 + sandbox bridge gateway、JWT key 独立挂载 `./keys`；服务器 ARTEX 已用新代码重建并重启：
  `/api/health` 正常、sandbox docker 模式启动、浏览器 MCP 可发现工具、公网 8788 不可达、8787 正常。
- **T0.4 已完成**：
  - `keys/secrets.key`（0600）保存应用主密钥，与 `jwt.key` 同目录、不进入备份包；
  - AES-256-GCM 静态加密 LLM `api_key`、通知渠道 `config`、MCP `env`、自定义工具 `exec`、敏感 settings（搜索/代理/更新网络等）；
  - 启动时幂等迁移既有明文密钥（`EncryptLegacySecrets`）；旧凭据已清理；
  - 备份导出加密为同目录 key 加密的流（旧未加密 `.tar.zst` 备份仍可恢复；加密备份只能由持有 `keys/` 的实例恢复）；
  - 服务器已部署 `0.3.39-t0.4`，验证健康、Docker sandbox、MCP 发现、密码字段进入 `enc:v1:`/加密 envelope；
  - **运维要求**：`keys/` 必须独立安全备份/迁移；丢失 `keys/secrets.key` 将无法解密已加密密钥和恢复加密备份，且不要把它放进同一备份包。

### 12.5 T1.1 执行记录（2026-12-15）

> 部署边界：不存在独立的旧 Cairn 服务器；旧 Cairn 组件与 ARTEX 都在当前这台服务器上，后续全部代码与部署继续使用当前服务器。

- **已实现版本化迁移框架**：
  - 基线迁移从 `db/schema.sql` 移入 `db/migrations/0001_baseline.sql`（旧库升级会幂等执行一次并记录）；
  - 新增 `schema_migrations(version, name, checksum, applied_at)`；启动时在既有 advisory lock 下按版本顺序应用未执行迁移；
  - 每次迁移在独立事务执行，失败回滚且不记录版本，下次启动可重试；已应用迁移的 checksum 不可变，篡改/改文件会启动失败；
  - 新增只读 dry-run：`/app/artex -migrate-dry-run`，输出 applied/pending/checksum mismatch，不执行 DDL；
  - 迁移表不进入备份/恢复（`backupSkippedTables` 加入 `schema_migrations`），避免恢复旧备份覆盖迁移状态。
- **约定**：后续任何新表/字段/索引都新增 `db/migrations/NNNN_<lower_snake>.sql`，不再修改已发布的基线或已应用迁移。
- **已部署验证**：服务器运行 `0.3.39-t1.1`；`schema_migrations` 已记录 `0001_baseline`（checksum `2a33f76e54bb…`），dry-run 显示 applied；`/api/health` 正常。

### 12.6 T1.2 执行记录（2026-12-15）

- **授权模型**：`db.TaskScopeRules` / `TaskScopeAllowsHost` 以 `task_scope` 为唯一任务授权来源，展开 `kind=company` 的 `company_scope`（domain/IP/CIDR）；ICP/keyword 通过已知资产的 icp/app_icp/domain/app_name/page_title 精确匹配。**没有 task_scope 时 fail-closed**，不继承 source task 的范围；需要来源任务范围时必须在当前任务显式登记。
- **Guard 强制**：
  - `WebFetch` 的 URL、`Bash`/`shell_open`/`shell_send` 中的 URL/IP/常见网络命令裸域名提取后逐个校验；
  - 越界或无任务上下文（无法验证范围）直接 `block` 并记录审计；
  - Guard 已接入 task guard、Planner、MainAgent、Chat；Planner/MainAgent 现在也经过同一 guard 与 intercept 规则。
- **网络层强制**：
  - Traffic 录制代理的 `checkOutboundForSource` 增加 task scope 回调；任务容器来源的请求不在范围内即阻断；
  - `GatewayPolicySnapshot` 增加 `TaskScopeEnforce/TaskScopes`，独立 artex-gateway 对 task 来源做 host/domain/CIDR allowlist 校验；
  - 自定义 HTTP 工具的 task-bound 调用增加 scope 校验；无任务上下文或范围服务不可用时拒绝。
- **实现边界（当前已知）**：gateway 同步的是 host-level 规则（domain/subdomain/IP/CIDR）；仅登记 ICP/keyword 的任务在 gateway 原始 TCP 层会被拒绝，需要显式补域名/IP 范围（server 侧代理/Guard 仍可按资产匹配）。后续如需要可把资产匹配结果编译进 gateway 快照。
- **测试**：新增 scope 规则匹配、Guard 阻断、Traffic 回调阻断、Gateway 任务范围测试；`go test ./db ./guard ./traffic` 通过。
- **已部署验证**：服务器运行 `0.3.39-t1.2`；`/api/health` 正常，旧 Cairn 服务 inactive，公网 8788 仍不可达。

### 12.7 T1.3 执行记录（2026-12-15）

- **统一解析入口**：新增 `server.ToolResolver`，把原先散落在 `wireAgentAugment` 的 skill 可见性、MCP 连接/工具发现、host 工具注入和 deferred/global 工具集合收敛为一个 `Resolve(agentKey)` 结果；`agent.ToolAugment` 只消费该结果。Planner/Worker/MainAgent/Chat 等原生 Agent 共用同一解析结果，T1.6 的 MCP Gateway 可直接复用 `Resolve`，避免第二条可见性实现。
- **per-tool MCP 可见性**：
  - 新增 `db.AgentMCPVisibility` / `db.SetAgentMCPVisibility`；`agent_visibility.mcp_tool_name` 已存在，无需新增迁移；
  - 语义：显式 per-tool allow/deny > server-level allow；只配置 per-tool 行时仅暴露显式启用工具；显式 deny 不会被 Skill gating 绕过；没有显式行时仍按原逻辑由 Skill gating 逐层解锁；
  - `GET/PUT /api/agents/{key}/visibility` 新增 `mcp_tools` 字段（保留旧 `mcp` 字段兼容）；服务端校验 MCP server id；
  - MCP 设置页加载缓存工具列表，支持在 server 级可见后逐个工具开关；旧客户端省略 `mcp_tools` 时保留已有 per-tool 规则。
- **测试**：新增 `TestMCPToolAllowed` 覆盖 server allow、per-tool deny、per-tool allowlist、Skill gating 等组合；前端 `npm run build:static` 通过；Go 全包编译通过。
- **已部署验证**：服务器运行 `0.3.39-t1.3`；`/api/health` 正常，前端构建产物已更新，旧 Cairn 服务 inactive，公网 8788 仍不可达。

### 12.8 T1.4 执行记录（2026-12-15）

- **Schema**：新增迁移 `0002_agent_runtime.sql`，为 `agents` 增加 `runtime TEXT NOT NULL DEFAULT 'native'` 和 `tool_policy JSONB NOT NULL DEFAULT '{}'`；旧 Agent 默认 native，无数据迁移风险。
- **Runtime 边界**：
  - 新增 `internal/agentruntime` 的 `Runtime` 接口、`RunRequest` 与 `Resolve(name)`；
  - 当前仅 `native` 注册，`claudecode` 名称可配置但运行前明确报错（T4.2 接入后注册），不存在静默回退 native；
  - Planner / Worker / MainAgent / Chat / 触发器（经 ChatAgent）/ Goals 拆解均在执行前解析 runtime，并在 `runWithRuntime` 中走同一分发入口；
  - 触发器按 Agent 的 runtime 解析；触发器会话额外注入任务上下文，不再只有消息正文。
- **任务提示上下文**：新增 `TaskPromptContext` 与全局变量 `TaskID` / `TaskGoal` / `TaskScope` / `RunID`；分别由任务 Planner/Worker/MainAgent、触发器会话和 Goals 拆解注入；`TaskScope` 来自 `task_scope` 归一化摘要，`RunID` 每次 run 生成并写入请求/审计上下文。
- **tool_policy**：`agents.tool_policy` 支持 `{"allow":[...],"deny":[...]}`（支持 `*` 后缀）；在 ToolResolver 与 DB 工具绑定之后做最终过滤，并同步裁剪 Deferred/GlobalNames；非法 JSON fail-closed；Agent 编辑页新增 Runtime 选择与策略 JSON 编辑。
- **API**：`GET/PUT /api/agents/{key}/config` 支持 `runtime`、`tool_policy`；`agents` 列表/详情返回二者；运行时仍以每次 run 的数据库解析为准。
- **测试**：新增 runtime 解析/拒绝回退、ToolPolicy、TaskPromptContext、任务 scope 摘要、Runtime 名称校验、全局 prompt 变量目录测试；Go 全包编译与前端静态构建通过。
- **已部署验证**：服务器运行 `0.3.39-t1.4`；`schema_migrations` 已记录 `0002_agent_runtime`；dry-run 显示全部 applied；`/api/health` 正常。

### 12.9 T1.6 执行记录（2026-12-15）

- **Schema**：新增迁移 `0003_mcp_gateway.sql`：
  - `api_tokens` 增加 `kind/agent_key/task_id/run_id`；
  - `mcp_audit_log` 增加 `agent_key/run_id/task_id`；
  - 新增 `integration_runs`（异步 MCP 工具收据，状态 `running → done|failed`，预留 Strix/集成运行追踪）。
- **Token 边界**：
  - 公网管理 API 只能创建 `kind=api` 的令牌；`agent_run` 令牌由 ARTEX 内部 `CreateAgentRunToken` 签发（短 TTL 默认 15 分钟、上限 1 小时、禁止 `task:create`），不提供公网创建入口；
  - `kind=agent_run` 必须绑定 `agent_key` + `task_id`；`api` 令牌可选 `task_id` 形成任务作用域；
  - 任务工具按 `token.task_id` 校验：跨任务一律表现为任务不存在；任务作用域令牌不能 `spawn_task`；任务工具可省略 `task_id`（默认取令牌绑定任务）；
  - MCP 审计写入 token、agent_key、run_id、task_id（优先令牌绑定，否则取参数中的 task_id）。
- **`/mcp` 工具扩展**：
  - 新增 `list_task_assets`、`add_task_intent`、`set_task_goals`、`steer_task`、`get_receipt`、`watch_receipt`、`list_receipts`、`list_skills`、`load_skill`、`probe`；
  - `probe` 是异步出口链路探测，返回 receipt；长任务统一走异步收据，同步工具超时从 2 分钟放宽至 30 分钟；
  - `list_skills/load_skill` 只返回当前 token 绑定 Agent 可见的 Skill 正文；
  - `tools/list` 和 `tools/call` 同时按 token scope 与 Agent `tool_policy` 过滤（支持 `mcp__artex__<tool>` 名称）；`spawn_task` 不会暴露给任务作用域/run 令牌；
  - Strix 工具契约（`strix_scan/status/pull/cancel`）已预留，T3 接入前明确返回未接入错误。
- **测试**：新增 token 任务绑定、跨任务拒绝、异步收据生命周期、收据跨令牌隔离、任务作用域 `spawn_task` 过滤、`agent_run` 令牌规范化（禁止 `task:create`、必须绑定 agent/task）测试；MCP 工具范围测试更新。
- **已部署验证**：服务器运行 `0.3.39-t1.6`；`schema_migrations` 已记录 `0003_mcp_gateway`；`api_tokens` 新列与 `integration_runs` 表已存在；`/api/health` 正常。

### 12.10 T2.1 执行记录（2026-12-15）

- **Schema**：新增迁移 `0004_cost_ledger.sql`：
  - `llm_profiles` 增加 `input_cost_per_mtok / output_cost_per_mtok / cached_input_cost_per_mtok`（USD/1M tokens，0=未配置）；
  - `llm_usage` 增加 `usd / profile_id / agent_key / run_id / intent_id / engine / price_source`，并保存下单时 `input_cost_per_mtok / output_cost_per_mtok / cached_input_cost_per_mtok` 快照；
  - 增加 profile/agent/run/engine 索引；旧账本行保留，新增字段有默认值。
- **统一成本账本**：
  - `llmrec.Recorder` 在每次 Stream/Complete（成功或失败）时计算 USD 并写入账本；公式按 SDK 归一化语义：`(input-cache_read)*input价 + cache_read*cached价 + output*output价`，未配置缓存价时按输入价计；价格未配置时 `usd=0`、`price_source=none`，配置价时 `price_source=config`；
  - 成本与价格快照在写入时固定，后续改 profile 价格不会重写历史；
  - `llmrec` 增加 `run_id/intent_id/agent_key/engine` 上下文；任务 LLM runtime 从 `TaskPromptContext`/`RunInfo` 注入 task/agent/run/intent/engine，Chat/凭据整理/拦截判定路径也补齐 agent/engine/run 归因；
  - 保留 `worker` 字段并从上下文提取 agent_key；`engine` 默认为 `native`，后续 CLI/Strix 用同一字段与 recorder 入账。
- **Profile/API/UI**：
  - `LLMProfile`、列表/按 id 查询、`SaveProfile` 三套 SQL 均包含价格字段；负价在保存时归零；
  - `LLMProfile` 前端类型与配置抽屉新增输入/输出/缓存输入价输入框；
  - `ProfileUsage/ProfileDayUsage` 聚合返回 `usd`（旧归档无成本数据按 0 处理）。
- **测试**：新增成本公式、上下文归因、带 DB 的账本写入/价格快照测试与 profile 价格往返测试；`go test ./... -run '^$'`、`go test ./llmrec`、`go vet ./db ./llmrec ./server`、前端静态构建通过。
- **已部署验证**：服务器运行 `0.3.39-t2.1`；`schema_migrations` 已记录 `0004_cost_ledger`；`llm_usage`/`llm_profiles` 新列已存在；`/api/health` 正常。

### 12.11 T2.2 执行记录（2026-12-15）

- **Schema**：新增迁移 `0005_llm_routing.sql`：
  - `llm_routing_policies`：有序低→高档位 `tiers`（每档 profile id 列表）、`escalate_after`、`downgrade_after`、`critical_priority`、`critical_failures`；
  - `tasks.routing_policy_id`（可空，删除策略时 SET NULL）；
  - `llm_routing_state`：按 `(task_id,intent_id,agent_key)` 持久化 tier、连续失败/成功、attempts、critical/reason、last profile/error。
- **路由选择**：
  - 任务显式配置 routing policy 时，选择档位后再组该档 profile 的 `llmpool` 链（按策略顺序 + 共享健康熔断）；不再改写 task LLM quota failover 链；
  - 优先级：pinned worker 专用 profile > Agent 显式绑定 > 任务 routing policy > 任务 LLM 链 > 全局；pinned worker 不会被任务 routing policy 静默覆盖；
  - 每次调用结束持久化 outcome：连续失败达到阈值升级一档，连续成功达到阈值回降一档；新 intent 没有 state 行，从最低档开始；
  - 取消/超时、`402`/quota 等 provider 故障不按模型失败升级；quota/402 继续由 profile 健康熔断独立处理。
- **Critical 判定**：统一 `routingCritical`（供 T2.3 预算硬停复用）优先级为 operator 显式（payload `critical=true` 或 intent priority ≥ policy critical_priority）> `blocked_dependency` payload > 持久化连续失败；critical 调用直接从最高档开始。
- **API**：
  - `GET/POST /api/llm/routing-policies`、`DELETE /api/llm/routing-policies/{id}`；
  - `PUT /api/tasks/{id}/routing-policy`、`GET /api/tasks/{id}/routing-state`；
  - 创建任务支持 `routing_policy_id`；task LLM resolution 返回路由策略/档位/critical 信息；
  - 保存策略时校验 profile 存在且不是 Jev System One。
- **测试**：新增 critical 优先级测试、persistent state 升档/回档/新 intent 从低档开始测试；`go test ./... -run '^$'`、相关 server/db/llmrec 测试、`go vet ./server ./db ./llmrec` 通过。
- **已部署验证**：服务器运行 `0.3.39-t2.2`；`schema_migrations` 已记录 `0005_llm_routing`；`llm_routing_policies/llm_routing_state` 表与 `tasks.routing_policy_id` 列已存在；`/api/health` 正常。

### 12.12 T2.3 执行记录（2026-12-15）

- **Schema**：新增迁移 `0006_task_budget.sql`，`tasks` 增加 `budget_usd`（任务总预算）、`daily_budget_usd`（按 UTC 日）、`run_budget_usd`（单次 agent run）；0 = 不限。
- **成本汇总**：`db.LLMTaskCostUSD / LLMTaskDailyCostUSD / LLMTaskRunCostUSD` 从统一 `llm_usage` 账本按 task / UTC day / run_id 汇总 USD（native/CLI/Strix 共用同一账本）。
- **Engine 派发前检查**：Planner 心跳轮、Worker 领意图前、Goals 拆解前检查任务/每日预算；超限立即 pause 并持久化 `pause_reason=paused_by_budget`，新增 `AbortPausedByBudget` 以区分用户/代理/计划暂停。
- **运行中检查**：
  - task LLM runtime 在选中的 provider（含 routing policy 档位池）外再包一层预算 guard：每次 LLM 调用前检查，成功后复查；ChatAgent/触发器路径通过 `agent.BudgetCheck` 使用同一预算检查；
  - 运行中超预算会 pause 任务、取消当前 exec 与 task-chat；预算错误不可在 provider 层重试，也不计作 routing tier failure（`402/quota` 仍由健康熔断独立处理）；
  - 已用额度超过上限后，只有调高预算并恢复任务才能继续。
- **API**：任务创建支持 `budget_usd/daily_budget_usd/run_budget_usd`；`GET /api/tasks/{id}/budget` 返回预算/已用金额/暂停原因（可带 `run_id` 查单次运行）；`PUT /api/tasks/{id}/budget` 可调整预算。
- **测试**：新增预算错误不可重试/不属于 quota 测试；`go test ./... -run '^$'`、相关 server/db/agent/llmrec 测试、`go vet` 通过。
- **已部署验证**：服务器运行 `0.3.39-t2.3`；`schema_migrations` 已记录 `0006_task_budget`；`tasks` 三个预算列已存在；`/api/health` 正常。

### 12.13 T3.1 Strix runner / Kali 基础（2026-12-15）

- **固定版本事实**：`deploy/strix/versions.json` 固定 Strix `1.8.1` / commit
  `394a652971850271bb838fd6e3976199bc7415ef`、上游与本地补丁 `uv.lock` 哈希、
  `ghcr.io/usestrix/strix-sandbox@sha256:3f1bf575...` base digest 和
  `cairn/strix-kali@sha256:7d290ac1...` 派生 digest；`deploy/strix/kali/Dockerfile`
  与 `build-kali.sh` 提供固定 base digest 的复现入口。
- **安全补丁**：新增 `0001-cli-honor-strix-disable-proxy.patch`（让
  `STRIX_DISABLE_PROXY=1` 真正以库级 `proxy=False` 传入 `run_strix_scan`）和
  `0002-disable-host-gateway-by-default.patch`（默认不注入 `host.docker.internal ->
  host-gateway`）；runner 容器固定 `STRIX_TELEMETRY=0`、`STRIX_NO_UPDATE_CHECK=1`、
  `STRIX_DISABLE_PROXY=1`、`STRIX_ALLOW_HOST_GATEWAY=0`。
- **独立 runner**：新增 `cmd/strix-runner` 与 `internal/strixrunner`，固定 MCP Streamable
  HTTP `/mcp` 的 `strix_scan/strix_status/strix_cancel/strix_pull/strix_runs` 五个工具
  schema，不暴露 `--scope/--spec/--json-schema`；`/healthz` 返回固定版本清单和运行时开关。
  T3.1 只交付固定契约与作业基础，真实扫描/状态/拉取/取消在 T3.2 接入；当前工具调用显式
  返回 `not_implemented`，不会静默降级到宿主 native 执行。
- **独立 Docker 访问面**：新增 `internal/strixproxy` 与 `docker-socket-proxy-strix`
  服务，使用与 ARTEX 不同的 `STRIX_DOCKER_PROXY_TOKEN`、`strix-internal` 网络和
  `strix-sandbox` 网桥；只允许 pinned Kali 镜像、runner-owned 标签、`/workspace` 下的
  job-root 只读挂载、无 host network/host-gateway/privileged/host namespaces/SYS_ADMIN。
- **job 目录/归属/清理**：runner 以 `run_id` 扁平目录和 `job.json`/`active` 标记归属，
  定期清理超 TTL 的非活跃作业；`active` 标记必须由 T3.2 扫描进程周期刷新，超 TTL 的
  陈旧标记按崩溃孤儿处理；通过专用 Docker proxy 回收带
  `strix.runner.managed=true`、`strix.runner.owner=strix-runner` 标签的孤儿容器。
  proxy 同时强制容器名 `strix-sbx-*`、内存 1..8GiB、pids 1..2048、CPU 1..4，避免无界沙箱。
- **隔离**：runner 与 proxy 容器不接收 ARTEX 的 `ARTEX_DOCKER_PROXY_TOKEN`、PG DSN
  或 LLM key，不挂 host docker.sock；仅 proxy 以只读方式挂 Docker socket。runner 使用
  独立 `STRIX_RUNNER_TOKEN`，不发布公网端口。Compose 给 Strix 子进程设置独立网络
  `STRIX_DOCKER_SANDBOX_NETWORK=strix-sandbox` 与内存/CPU/pids/shm/log 上限；部署脚本
  自动创建并 chown `data/strix/jobs` 给 runner uid 10001。
- **测试**：新增 runner MCP 固定 schema/鉴权/健康检查、job 清理、孤儿容器回收测试，
  proxy 拒绝 host-gateway/privileged/host-network/SYS_ADMIN/越界挂载测试；通过
  `go test ./... -run '^$'`、runner/proxy 单测与 `go vet`。

### 12.14 T2.4 findings 候选/来源/去重（2026-12-15）

- **Schema**：新增迁移 `0007_finding_sources.sql`：
  - `findings.source`（默认 `native`）、`source_ref`、`dedup_key`；
  - `(task_id, dedup_key)` 部分唯一索引，只有外部候选携带 dedup key；
  - source 索引。
- **候选导入**：新增 `db.FindingCandidateInput` / `FindingCandidateKey` /
  `AddFindingCandidate`。外部候选强制 `status='pending'`，要求 task_id 和去重键；
  相同 `(task_id, dedup_key)` 的重复导入返回已有 finding id 且 `inserted=false`，不新增行。
  去重键优先使用 `source_ref`，否则由 source/vulnclass/name/asset_ids 稳定生成。
- **来源传播**：`DBFinding`、`FindingMeta`、`FindingDTO` 增加 source/source_ref/dedup_key；
  native Agent 写入仍默认 `source='native'`。
- **状态校验**：外部候选必须经 `pending → in_progress`（复现步骤）后才能进入
  `confirmed`；`pending` 不能直接进入 `resolved/fixed`。原生 finding 保留既有 triage
  自由度。违规转换返回 `ErrFindingStatusTransition`，HTTP PATCH 映射为 400。
- **no-result 统计**：`CountQualifyingFindings` / checkpoint 排除尚未复现的外部候选，
  已 confirmed/resolved/fixed/risk_accepted 的外部 finding 才计入；原生 finding 行为不变。
- **测试**：新增候选键稳定性、重复候选去重、pending 语义、外部候选复现门槛、no-result
  排除候选测试；DB 集成测试在无 PG 环境跳过，其余编译/单测/vet 通过。

### 12.15 T3.2 Strix 产物/策略/技能接入（2026-12-15）

- **Runner 执行**：`strix-runner` 实现 `strix_scan/status/pull/cancel/runs`：
  - 每次 scan 使用独立 `run_id`/job 目录，子进程 cwd 固定在该目录；`STRIX_RUN_ID` 写入
    Strix 容器 label；取消用 SIGTERM + 30s WaitDelay，随后回收；
  - 以 `run.json.status`、`coverage.completeness` 和产物存在性判定结局，不以 rc 单独判定；
  - `strix_pull` 返回受限大小内的四类产物及逐文件/组合 hash；
  - 镜像构建时从固定 Strix commit 安装 CLI，应用 proxy/host-gateway 补丁；
  - runner 内 loopback Docker 认证代理注入 `STRIX_DOCKER_PROXY_TOKEN`，子进程只拿到
    `DOCKER_HOST`，不把 token 放进参数。
- **ARTEX MCP 工具**：新增 `strix_runs`，并接入
  `strix_scan/status/pull/cancel/runs`：
  - scan 前按任务 `task_scope` 校验网络目标；跨任务扫描拒绝；
  - 6h 同任务/目标/模式复用、目标锁（PostgreSQL `strix_locks`）、UTC 日限
    （`strix_scan_ledger`）、`strix_scan_policies` 档位；
  - pull 导入候选、coverage、成本；取消/终态释放锁；任务、模式、目标与策略统一落
    `strix_scans`。
- **产物导入**：新增 `internal/strix` 解析 `run.json` / `coverage.json` /
  `findings.sarif` / `vulnerabilities.json`，校验 schema/版本/大小/哈希；导入器
  `ImportStrixArtifacts` 将候选以 T2.4 `source=strix` + dedup key 写入 `pending`，
  coverage 写 `strix_coverage`，Strix run 成本写统一 `llm_usage(engine=strix)`。
- **策略/复用/ledger**：迁移 `0008_strix_integration.sql` 新增 `strix_scan_policies`
  （quick/standard/deep 默认 max_turns/budget/reuse_hours/max_scans_per_day）、
  `strix_scans`、`strix_locks`、`strix_scan_ledger`、`strix_coverage`。
- **技能**：新增 `skills/strix-pentest/SKILL.md`，改写为 ARTEX MCP 工具流程（不再使用旧
  `cs` 命令）；默认种子可见性绑定到 `auto`/`pentest`/`worker`。
- **隔离**：ARTEX 仅挂入 `strix-internal` 访问 runner；runner 的 Strix 子进程使用独立
  `strix-sandbox` 网络、固定 Kali digest、受限资源/挂载/能力，Docker 访问仍只经专用
  `docker-socket-proxy-strix`。
- **测试**：新增 runner 参数/结局测试、假 Strix CLI 扫描+拉取测试、MCP 工具/目标 digest
  测试、SARIF/coverage/vulnerabilities 解析测试、候选 dedup/pending/成本导入测试；
  本地全包编译、定向 server/db/internal 测试与 `go vet` 通过。DB/PG 集成测试在无数据库
  配置时跳过；服务器实例已销毁，本轮未做部署验证。

> 详细证据、行号与逐项清单见 `docs/audit/` 下四份审计报告。

### 12.16 T4.1 Claude CLI runner / 隔离执行面（2026-12-15）

- **独立 runner**：新增 `cmd/claude-runner` 与 `internal/clauderunner`，固定
  `@anthropic-ai/claude-code@2.1.98` / `node:22-bookworm-slim`；镜像构建时安装并执行
  `claude --version`，runner 启动时再次校验版本必须匹配 `deploy/claude/versions.json`。
- **Anthropic profile 校验**：runner 只接受 `format=anthropic`、非空 model、API key
  和有效 `http(s)` base_url；openai/其他格式显式拒绝，不静默转换。
- **每 run 隔离**：独立 job 目录包含 `workspace/`、`artifacts/`、`home/`，CLI cwd 固定
  为本次 workspace；stdout/stderr 只写本 run。API key 仅进入子进程 env
  `ANTHROPIC_AUTH_TOKEN`，不写入 job/request 元数据；prompt/MCP 配置单独 0600 落盘。
- **无主密钥/无主数据**：`claude-runner` 不接收 ARTEX PG/DB/JWT/主密钥或 Docker proxy
  token，不挂宿主 docker.sock；T4.1 尚未接入 ARTEX（T4.2 再挂 `claude-internal`）。
- **CLI 能力**：MCP runner 工具 `claude_run/status/cancel/pull/runs`；支持
  `--output-format stream-json --verbose`、`--model`、`--session-id`/`--resume`、
  `--mcp-config`/`--strict-mcp-config`、`--allowedTools`/`--disallowedTools`、
  `--append-system-prompt`、`--max-budget-usd`、`--max-turns`、`--permission-mode`；
  `--dangerously-skip-permissions` 仅显式开启，默认关闭。
- **取消/回收**：SIGTERM + 30s 等待后强制收尾；`active` 标记必须由运行进程续期，
  超 TTL 的孤儿 job 目录按 T3.1 的同一策略清理；`claude_pull` 只返回受限大小的
  stdout/stderr。
- **部署脚本**：`scripts/deploy-lib.sh` 自动生成 `CLAUDE_RUNNER_TOKEN` 并创建
  `data/claude/jobs`（uid 10002）；`.env.example`/Compose 增加独立 runner token、
  job 卷、只读根文件系统、无 host network/docker.sock。
- **测试**：新增 Anthropic 格式/profile 校验、参数映射、假 Claude CLI 运行+拉取、
  API key 不落 job/request 元数据测试；全包编译、定向单测/race/vet 通过。
- **未完成/后续**：T4.2 `claude_code` 工具与 `runtime=claudecode` 尚未接入；
  CLI 的 shell/网络出站需要 T4.2 与 ARTEX gateway/scope 的运行时集成，本轮没有真实
  Claude CLI 调用或部署验证（服务器实例已销毁）。

### 12.17 T4.2 `claude_code` 工具 + Runtime 接入（2026-12-15）

- **runtime=claudecode**：`agentruntime` 注册 `claudecode` runtime 并接入
  `agentruntime.ClaudeCodeRun` hook（server.New 装配）；Planner/Worker/MainAgent/
  Chat/Goals/触发器的 `runWithRuntime` 调用自动走 Claude runner，不再静默 native。
  executor 未配置/runner 不可用时显式报错，错误包含 `claudecode`。
- **Profile 校验**：`claudeProfileFor` 沿用 native 的解析优先级（Agent 绑定 →
  task routing policy → task chain → global；会话走 Agent 绑定 → 全局激活），
  只接受 `format=anthropic`、非空 API Key 的 Profile，其它格式显式拒绝。
- **每次 run 注入**：
  - 短时 `agent_run` token（read + task:control，50m，结束 revoke），通过
    `--mcp-config` + `--strict-mcp-config` 指向 `ARTEX_MCP_URL`（默认
    `http://artex:8787/mcp`）；runner 只在 `claude-internal` 网络访问 ARTEX。
  - 依据 token scope + Agent `tool_policy` 生成 `--allowedTools`（CLI 内置工具与
    `mcp__artex__*`）；MCP Gateway 新增 `record_fact` / `add_task_finding` /
    `list_facts` / `insert_assets`（复用原生 ToolSet 实现），让 claude run 能读写
    任务图/发现/资产。
  - `--append-system-prompt` 追加任务上下文（TaskID/TaskGoal/TaskScope/RunID）、
    scope 约束、10 层拆解/gate-first 工作规范与 Agent 角色提示词（不覆盖 CLI 自身规则）。
- **会话恢复**：迁移 `0009_claude_runtime.sql` 新增 `claude_sessions`/`claude_runs`；
  ARTEX 用稳定 session key 派生 UUID `--session-id`，保存 CLI 返回的 session id，
  下次同 session 运行改用 `--resume`。
- **输出/成本/取消**：新增 `internal/claudecode` 解析 `--output-format stream-json`
  （文本、session_id、模型、is_error、usage、total_cost_usd，result usage 覆盖累加避免
  双计）；每个 run 写 `claude_runs` 与统一 `llm_usage(engine=claudecode)`（Profile
  价格优先，未配价格时回退 CLI total_cost_usd；记录价格快照）。等待期间轮询
  `claude_status`；ctx 取消时调用 `claude_cancel` 并返回取消错误。
- **`claude_code` 工具**：原生 agent（worker/planner/mainagent/auto 默认绑定）可同步
  委托代码/长推理任务给 Claude runner；自动绑定当前任务、scope、短时 token、usage
  入账、session 恢复；返回 `run_id`/文本/`session_id`/usage/cost。
- **Skill/UI**：新增 `skills/claude-code/SKILL.md` 并默认可见于
  auto/pentest/worker/planner/mainagent；Agent 编辑器 runtime 标签改为
  “claudecode（Claude CLI runner，仅 Anthropic Profile）”。
- **部署**：Compose 将 artex 接入 `claude-internal`，增加 `CLAUDE_RUNNER_URL/TOKEN`
  与 `ARTEX_MCP_URL`；`.env.example` 补齐；deploy-lib 自动生成 `CLAUDE_RUNNER_TOKEN`
  并创建 `data/claude/jobs`。
- **安全边界/已知限制**：Claude CLI 的 Bash/网络出站仍需要在 T4.2 之后接入
  ARTEX gateway/scope 的网络层强制；当前由短时 token、MCP 工具策略、Privilege
  开关默认关闭与独立容器隔离约束。`--allowedTools` 是 LLM 工具白名单，不是网络边界。
- **测试**：新增 stream-json 解析/usage 覆盖/错误/会话 UUID/AllowedTools/append prompt
  测试，Anthropic Profile 校验、session key、runtime 未配置 executor 显式报错测试；
  全包编译、定向 server/agent/internal 测试/race/vet 通过；未做真实 Claude CLI 运行与
  服务器部署（服务器实例已销毁）。

### 12.18 T5.1 Cairn 只读 sidecar（2026-12-16）

- **只读适配器**：新增 `cmd/cairn-sidecar` 与 `internal/cairnsidecar`，实现
  `export`（对旧 Cairn SQLite 只读源库 `VACUUM INTO` 生成单文件 snapshot + `.sha256`）、
  `verify`（sha256/表计数校验）、`serve`（只读 HTTP/MCP sidecar）。旧 Cairn 服务本身
  不在 ARTEX 内运行；没有 Python/FastAPI 依赖，也不执行 `cairn serve` 的建表/清回执写入。
- **严格只读**：snapshot 以 `mode=ro&immutable=1` 打开并设置 `PRAGMA query_only=ON`；
  不写 WAL/SHM/journal；只有白名单表的 SELECT；无写入工具/写 API。source 导出测试
  验证源库字节未变、snapshot 拒绝 INSERT。
- **只读 MCP/REST**：MCP 工具固定为 `cairn_snapshot`、`cairn_stats`、`cairn_list`
  （表名白名单，可选 project_id/limit/offset，均标注 readOnlyHint）；REST 只提供
  `GET /api/snapshot`、`GET /api/projects`、`GET /api/projects/{id}/{table}`。
- **内部隔离**：新增 `cairn-sidecar` 服务，独立 `cairn-internal`（internal）网络，
  只挂 `./data/cairn:/data/cairn:ro`；无 ARTEX DB/PG/JWT/主密钥、无 Docker socket、
  不发布公网端口；读取 token 为独立 `CAIRN_SIDECAR_TOKEN`（`X-Cairn-Token` 或 Bearer）。
  `scripts/deploy-lib.sh` 自动生成 token、创建 `data/cairn/`；`.env.example` 补齐。
- **兼容性**：表清单按 `sqlite_master` 动态过滤，旧版 Cairn 缺少 assets/findings/
  receipts/tasks 等表时仍可启动（已用本地旧 schema `cairn.db` 导出/verify 验证）；
  snapshot 缺失时 `/healthz` 仍返回 `snapshot_available:false`，不阻塞 ARTEX。
- **断开不影响**：T5.1 尚未接入 ARTEX 控制面调用；T5.2 importer 再通过内部地址读取，
  sidecar 重启/断开不影响 ARTEX 任务与数据库。
- **测试**：新增 snapshot export/verify（只读、哈希、源库不变）、表查询、
  MCP token 鉴权与只读查询、REST 只读、无 snapshot 启动测试；本地全包编译、
  `go test ./internal/cairnsidecar`、`go vet` 通过。服务器实例已销毁，未做部署验证。

### 12.19 T5.2 Cairn 数据/证据/Strix runs 导入（2026-12-16）

- **入口**：新增 `cmd/cairn-import`（独立二进制，随 `build.sh`/镜像/Release 包发布，
  不随服务启动）。支持直接读只读 snapshot 文件（`-snapshot`）或经 T5.1 sidecar
  （`-sidecar-url`/`-sidecar-token`，默认取 `CAIRN_SIDECAR_*`），数据库连接沿用
  `db.DSN()`/`ARTEX_PG_DSN`。`-dry-run` 只读源库并做校验/计数，不打开 ARTEX 数据库、
  不复制证据、不写任何行。
- **校验**：读源后先核对 snapshot sha256（`-expect-sha256` 可选强制），apply 模式在
  任何写入前完整读取 `projects` + 导入表白名单（facts/intents/intent_sources/hints/
  assets/asset_links/findings/receipts）并逐表与 snapshot 声明行数比对；不一致直接
  中止，不产生半导入。分页查询补了 `id DESC` 次序键，避免同一时间戳行跨页漂移。
- **迁移映射**：旧 project → ARTEX task（`completed→done`、`stopped→paused`、
  `active/其它→created` 且 `paused=true`，避免旧自主循环被意外拉起）；origin fact
  复用任务根节点，goal fact → goal 节点，其余 fact → confirmed fact 节点；intent
  `concluded_at` 非空 → `done`（`completed_at`）否则 `open`，`intent_sources` →
  fact --derived_from--> intent，`to_fact_id` → intent --yields--> fact；
  hint → active hint；asset 按 root_domain/subdomain/ip/app/service(http/other)/
  endpoint 映射并保留 `task_ids`/anchors；finding 保留节点与独立行
  （`source=import`、`source_ref=cairn:<pid>/<fid>`、稳定 dedup key），状态映射：
  open/retest_pending→pending、verified→confirmed、fixed→fixed、
  false_positive→false_positive、wontfix→risk_accepted，info→low；receipts →
  `integration_runs(kind=cairn_receipt)`。旧 tasks/costs/tool_calls/settings 不导入。
- **证据**：finding 的 `evidence_ref` 相对/绝对路径在 `-evidence-root` 内解析，拒绝
  目录逃逸与指向根外的符号链接；apply 时按内容哈希复制到
  `<data>/cairn-import/evidence/blobs/<hash前2位>/<sha256>`，finding.evidence 写入
  旧引用与导入后相对路径/hash，逐条写 `cairn_evidence`（ok/missing/unverified）；
  dry-run 只计算哈希与预计路径。Strix run 的 run.json/coverage.json/findings.sarif/
  vulnerabilities.json 同样复制并登记。缺失/未验证在 dry-run 报告中计数，
  `-fail-on-missing-evidence` 可令缺失以退出码 2 结束。
- **幂等与审计**：新增迁移 `0010_cairn_import.sql`：`cairn_import_runs`（每次执行
  的 mode/source/hash/options/counts/status）、`cairn_id_map`（entity+旧项目+旧 id →
  新 task/表/字符串引用，并保存旧行 JSON）、`cairn_evidence`。每个 project 在单事务
  内写入全部对象与映射（advisory xact lock 串行），任何失败整体回滚；重跑命中
  project 映射即跳过，不会重复建 task/node/finding。Strix run 另以
  `cairn_id_map(entity=strix_run)` 防重；同时修正了 T3.2 `ImportStrixArtifacts`
  重复拉取会重复记 `llm_usage` 的问题（按 task+run_id 已记录则不再插入）。
- **Strix runs**：扫描 `-strix-runs-dir` 下含 run.json 的目录；旧项目由
  `.cairn-pushed-<pid>.json` 标记确定，无标记时用 `-strix-default-project`，否则跳过
  并告警。导入仍走 `db.ImportStrixArtifacts`（候选 pending、dedup、coverage、cost）。
- **测试**：新增 `internal/cairnimport` 测试（临时旧 schema SQLite 的 dry-run 全链路
  计数/证据缺失与复制规划/Strix 计数、证据路径逃逸与符号链接拒绝、状态/严重度映射、
  hash mismatch、marker/目录识别）；`db` 新增导入幂等与资产映射测试（无 PG 时按既有
  逻辑 skip）。本地 `go test ./internal/cairnimport ./internal/cairnsidecar`、定向
  `db` 映射测试、`go build ./...` 通过；完整 DB 集成测试需 PostgreSQL。服务器实例
  已销毁，未做部署验证。
- **已知边界**：导入的 task 一律 paused（active/stopped 需人工确认后恢复）；导入不会
  自动生成 `task_scope`（T1.2 仍 fail-closed，旧资产列表不自动变成授权范围），恢复
  任务前需按现行 scope 流程登记范围；引用必须位于 `-evidence-root` 内，否则记为
  unverified；旧 asset 的 `parent_id`/`dedupe_key` 等原始字段保留在
  `cairn_id_map.legacy`（`fact_id` 另转成 anchor），ARTEX 资产表没有 legacy 的父指针
  字段，故不额外建资产父子边；旧 Strix 一个 run 被推到多个项目时，`strix_scans.run_id` 与
  `strix_coverage(run_id,ordinal)` 只能归属首个导入项目，后续项目仍会导入候选 findings，
  但共享的 scan/coverage 行不会为每个项目复制；dry-run 不连 ARTEX、因此不显示已映射
  的 reused 数（apply 重跑才显示）。证据缺失/未验证不阻止 project 落库；已映射 project
  的重跑会按幂等跳过、不会重新解析其证据，因此应在 apply 前用 dry-run 确认证据根。
  确需重导时从导入前备份恢复，或完整清理该旧项目产生的 task/finding/asset/映射/证据
  记录后再跑（仅删一条映射会留下孤儿数据）。证据复制 I/O 失败会中止当前 project 事务，
  修正权限/空间后直接重跑即可，不会留下半导入或重复任务。

### 12.20 T5.3 Cairn 切换/退役（2026-12-16）

- **默认退役 sidecar**：`cairn-sidecar` 移入 Compose `cairn-migrate` profile，默认
  `docker compose up -d` 不再启动；`.env` 新增 `CAIRN_MIGRATION_ENABLED`（默认
  `false`），`scripts/deploy-lib.sh` 仅在该开关为 true 时创建 `data/cairn/` 与生成
  `CAIRN_SIDECAR_TOKEN`。sidecar 的 token 环境变量改为可空，避免退役后的 compose
  配置因必填变量失败。迁移/回滚说明见 `deploy/cairn/README.md`；需要再次迁移时显式
  打开开关并用 `--profile cairn-migrate` 启动。
- **退役前校验**：新增只读命令 `cmd/cairn-retire` 与
  `internal/cairnimport.VerifyRetirement`（`db.OpenReadOnly` 强制会话只读）。检查：
  快照 sha256 与最近一次成功 apply 导入记录一致、无 running 导入、每个旧 project 有
  存活 task 映射、旧 finding 的 evidence_ref 都有 `cairn_evidence` 记录、所有
  `status=ok` 证据/产物文件存在且大小/sha256 一致；提供 `-strix-runs-dir` 时核对每个
  旧 Strix run 的 `strix_run` 映射与产物证据。`-allow-missing-evidence` 仅把
  missing/unverified 记录降级为告警，存储文件损坏仍失败。输出 JSON 报告，退出码 1 表示
  不可退役。
- **主机侧退役**：新增 `scripts/retire-cairn.sh`（`--check` 默认只读；`--apply` 需校验
  通过）。apply 先用现有 `create_deploy_snapshot` 生成 `cairn-retire` 部署快照，再
  停止/移除 `cairn-sidecar`，设置 `CAIRN_MIGRATION_ENABLED=false` 并删除
  `CAIRN_SIDECAR_TOKEN`，停止/禁用已知旧 systemd 单元（cairn/dispatch/controller-tick/
  egress/egress-firewall/dnsfilter），移除旧 `cairn-*` 容器与旧 `api.token`，最后复核
  旧端口（8000/8899/5353 监听仅告警）、旧容器、残留 sidecar 与旧 token 文件；
  `--skip-host-checks` 可跳过主机检查。旧 unit 文件、`/data/cairn+strix/dispatch.yaml`
  等旧配置不自动删除，脚本只检查并提示人工在备份后清理。
- **回滚**：部署回滚使用 `./update.sh --rollback <cairn-retire 快照 id>`（恢复迁移后
  的镜像/compose/.env/PG）；迁移数据回滚必须恢复导入前的 ARTEX 备份。只读 snapshot、
  `cairn_id_map`、`cairn_evidence` 与 `data/cairn-import/evidence` 在退役中保留。
- **已执行的本机（Mac）旧控制链清理**（2026-12-16）：`launchctl bootout` 卸载
  `com.cairn.mirror-runs` 并删除安装的 plist；`~/.cairn/mirror-runs.sh`、plist、
  `~/.local/bin/cairn-go*`、旧 `ACS/dist/go` 二进制归档到
  `~/.cairn/retired/20261216/`；删除指向已不存在的 `cairn+strix` Python 的悬空
  `~/.local/bin/python3.12`；从 `~/.ssh/config` 移除 `Host cairn` / `Host cairn-tunnel`，
  清除 `known_hosts`（含 `.old`）中的旧服务器主机项，删除
  `~/.ssh/id_ed25519_cairn(.pub)`（仅归档指纹/哈希，不归档私钥），并把含旧引用的
  config 备份移入归档。`~/.cairn/runs` 与 `mirror.log` 作为历史证据保留；旧 `ACS`
  源码目录保留为参考，`cs`/`cairn-mcp` 因旧二进制与 SSH 配置移除而不再可用。
- **未执行/受限**：服务器实例已销毁，无法现场停旧 systemd/容器、撤销服务器侧 token
  或验证旧公网入口，本机也没有可验证的服务器旧入口；要求 provider 侧轮换旧模型
  key 的事项仍需人工完成。T5.3 的代码与脚本已准备，待有实际服务器/数据后再执行
  `cairn-retire` + `retire-cairn.sh --check/--apply` 并做现场验收。
- **测试**：新增 `internal/cairnimport` 退役校验单测（成功路径、证据缺失/损坏、
  未映射 project、失败/运行中导入、快照哈希不一致、Strix run 映射/产物证据），
  `db` 新增只读连接与导入/退役查询方法集成测试（无 PG 时按既有逻辑 skip），
  `scripts/deploy_test.sh` 新增脚本语法/多语言 help、sidecar profile 与
  `CAIRN_MIGRATION_ENABLED` 开关下 token 供给的回归测试；本地 `go build ./...`、
  `go vet ./...`、`go test ./... -run '^$'`、退役/导入相关定向测试与
  `scripts/deploy_test.sh` 通过（数据库集成测试因无 ARTEX_PG_DSN skip）。

### 12.21 T6.1 收敛与硬化（2026-12-16）

- **单实例边界**：新增 [db/instance_lock.go](../db/instance_lock.go)：独立
  PostgreSQL 会话连接获取 advisory lock `7337741012`，5s 心跳检测；拿不到锁
  返回 `ErrInstanceLocked`，锁连接丢失时回调取消主上下文。`cmd/artex` 在备份暂存
  恢复、打开 manager 之前获取锁，启动日志打印单实例提示，锁丢失时以退出码 1 结束。
  同时修正 T5.2 的 `cairnImportLockKey` 复用测试套件锁 `7337741002` 的冲突，改为
  `7337741013`；新增锁 key 唯一性测试。文档明确控制面仅支持单实例，HA 需要另行
  实现 leader/租约。
- **内置 Skill 版本化**：根包 [builtin_skills.go](../builtin_skills.go) 用
  `//go:embed all:skills` 嵌入内置技能；[internal/builtinskills](../internal/builtinskills/sync.go)
  计算内容哈希，启动时同步到 `skill_dir`，状态写入 `data/builtin-skills.json`。
  未修改的内置技能随二进制升级/回滚；用户修改或未知旧版本保留并告警；删除的
  内置技能下次启动重新装回。`/api/skills` 增加内容 `hash`。单测覆盖安装、升级、
  用户修改保留、删除后重装、真实嵌入技能与哈希确定性。
- **自更新签名**：[selfupdate/signing.go](../selfupdate/signing.go) 支持编译期
  注入 Ed25519 公钥，校验 `SHA256SUMS` 的精确字节对应的 `SHA256SUMS.sig`；缺失、
  格式错误、签名不匹配均拒绝升级。新增 [cmd/release-sign](../cmd/release-sign/main.go)
  生成密钥/签名；`build.sh` 支持 `ARTEX_UPDATE_SIGNING_PUBLIC_KEY`；`release.yml`
  在 `prepare` 要求 `ARTEX_RELEASE_SIGNING_KEY` secret 与
  `ARTEX_UPDATE_SIGNING_PUBLIC_KEY` variable，在 `release` 生成并上传
  `SHA256SUMS.sig`。`/api/update/check` 返回 `update_signed`。单测覆盖有效签名、
  篡改清单、缺签名资产、坏签名编码、坏公钥和未签名旧构建的兼容路径。
- **Auto/平台工具审批**：`intercept` 默认启用 7 个 Auto 平台工具；启动 seed 一次性
  把平台工具追加到已有 `intercept_enabled_tools`，并写入
  `[内置] Auto 平台工具需人工审批` 规则（`tool_name` 正则、`ask`、priority 110、
  timeout 300s → deny，可在 UI 修改/停用）。创建 skill/自定义工具/MCP、删除全局
  资产需要人工确认。测试覆盖正则范围、启用工具合并、approval ask/timeout 与幂等。
- **依赖与镜像扫描**：Go 升级至 `go 1.26.12`，`klauspost/compress 1.20.2`、
  `golang.org/x/net 0.64.0`、`x/crypto 0.60.0`、`brotli 1.2.7`，`govulncheck ./...`
  无已知漏洞。Web 依赖执行 `npm audit fix`（含 Next/PostCSS/Zod 等；仅构建期使用的
  `shadcn` 移到 devDependencies），`skills/api-recon/scripts` 的 `puppeteer-core`
  升到 26.2.0；两边 `npm audit` 为 0。运行时 Dockerfile 增加 `apt-get upgrade`；
  claude/strix runner 与 cairn sidecar 设置 `USER`，控制面/网关保留 root 的边界
  注释；全部构建基础镜像（debian/node/python/golang）固定到多架构 OCI digest，
  全部 GitHub Actions 固定到发布 commit（保留版本注释，由 Dependabot 升级）；新增
  Dependabot 配置；CI 新增 govulncheck 与 Trivy 依赖扫描（High/Critical 阻断）；
  发布 workflow 对控制面、网关、沙箱镜像做 Critical 扫描（网关/沙箱在架构镜像
  推送后、多架构发布前）。
- **测试收敛**：修复 `agent/side_questions_test.go` 会话工作区夹具；把
  `TestCaptureApprovalLifecycle` 对齐默认 fail→ask 策略与人工 `decision_source=manual`；
  已废弃的 `graph_overview` scope 测试改为 coverage/公司范围计数；DB 修复
  拦截筛选时间夹具、归档格式版本（当前 4）、Strix/LLM usage 的 NOT NULL 默认值；
  修复 stdio MCP 子进程 stderr 在 connection close 时尚未刷新的错误诊断竞争
  （等待 `procDone`，上限 200ms）；修复 server 测试的全局 runtime resolver 泄漏、
  并发设置泄漏和未恢复默认 LLM profile 导致的失败。将 server 测试的
  `defer m.Close()` 改为 cleanup，使 server/任务清理先于数据库关闭，server-only 套件
  结束后不再遗留任务。补充 7 条硬编码 i18n 标签。CI 在 Linux runner 上实际运行后
  又修复：actionlint/shellcheck 的数组、重定向与 glob 写法；Compose 校验所需的
  Strix/Claude 令牌；deploy_test 的 BSD/GNU `stat` 兼容与临时 clone 的 git identity；
  静态 sed 分析在确认 PATH 查找路径仍为 `/bin` 或 `/usr/bin` 后，接受发行版
  coreutils 的符号链接目标（如 `/usr/lib/cargo/bin/coreutils/cat`）。
- **CI 与文档**：CI 将 `go-tests-server` 与 `go-tests-other` 分开，各自使用全新
  PostgreSQL（`server.New` 会恢复持久化任务，避免跨包夹具污染），覆盖全部 Go 包；
  前端改为运行 17 个测试文件（138 项）、`npm audit` 与静态构建；技能脚本增加依赖
  安装/审计/JS 语法检查与 Python 测试。CI 还包含 `go vet`、actionlint 与
  `scripts/verify_supply_chain.py`（Actions commit、Dockerfile base digest、
  Strix versions digest）、govulncheck、Trivy 依赖扫描、部署/升级/回滚脚本测试
  与 Compose 校验。
  新增 [docs/UPGRADE-MATRIX.md](./UPGRADE-MATRIX.md)；中英文 README 更新单实例、
  内置技能同步、备份 keys、签名更新与发布凭据说明；修正 EN 文档的 `schema.sql`
  旧迁移描述；`HTTP_USER_AGENT.md` 将 2026-11-11 的失败记录标为历史并补充 T6.1
  修复结果。清理 `cmd/artex/main.go`、`agent/provider.go`、`Dockerfile` 中
  SQLite/旧路径注释；`plan_heartbeat_seconds` 默认/读取值与 `run_seconds` fallback
  对齐代码事实，新增迁移 `0011_t61_defaults.sql`。历史审计基线在本文顶部和 §2.3
  标注为基线，实际状态以 §12 为准。
- **本地验证**：使用 Go 1.26.12 与本地临时 PostgreSQL（18.3）完成：
  `go build ./...`、`go vet ./...`、`go test ./... -run '^$'`、`go mod tidy`、
  `git diff --check`；`./agent`、`./db` 及 `./server` 各自在全新测试库通过，
  非 server 全部包在另一全新测试库通过（server 套件结束后无遗留任务）；
  `govulncheck ./...` 报告 `No vulnerabilities found`；actionlint 校验全部
  workflow 通过，`scripts/verify_supply_chain.py` 校验通过且已验证能拒绝浮动的
  action/base image；固定的 action commit 经 GitHub API 校验、base tag→OCI
  digest 经 Docker Hub Registry 校验；签名 CLI 已验证生成/签名/验签、篡改拒绝与
  公钥不匹配拒绝，
  `build.sh` 已验证把更新公钥注入构建二进制；前端 `npm ci`/`npm test`
  （17 文件、138 项）与 `npm run build:static` 通过，web/技能脚本 `npm audit` 为 0，
  技能 Python 3 项测试通过；`scripts/deploy_test.sh` 全部通过。CI 的 PostgreSQL
  服务版本为 16；随后实际运行 GitHub Actions，main 分支 CI 全部作业通过；Release
  工作流仍未运行。
- **未完成/边界**：服务器实例已销毁，未部署验证；发布签名密钥与 Docker Hub 凭据
  需维护者在 GitHub 配置；`release.yml` 构建、扫描并发布控制面、网关、沙箱、
  Claude runner、Strix runner 与 Cairn sidecar 镜像；自定义版本仍可按各自 README
  单独构建；本机无 Docker daemon，未执行真实镜像构建/扫描；控制面与网关镜像以
  root 运行（原因已写入
  Dockerfile，沙箱/runner/sidecar 非 root）；镜像扫描门槛
  目前为 Critical 且忽略未修复项；skill 脚本的 `puppeteer-core` 主版本升级只做了
  module load/syntax 检查，未做真实浏览器启动验证；旧模型 provider 密钥轮换仍需人工。
  Compose 使用的运行镜像（Postgres、控制面/网关/沙箱发布镜像、runner 标签）目前
  仍按 tag 部署；SBOM 文件已由 release 的 docker job 按架构生成并随 GitHub Release
  发布；来源证明与镜像签名尚未实现。
