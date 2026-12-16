# ARTEX 静态架构与能力审计

- 审计对象：`/Users/mac/Desktop/ACS/ruoji6/ARTEX`（commit `c556195`，工作树干净）
- 审计方式：只读静态代码审计（Go 后端 + SQL schema + 配置/docs/skills）。**未启动服务、未访问任何目标、未修改业务代码**；本文件是唯一写入物。
- 审计范围：`cmd/`、`server/`、`agent/`、`db/`、`internal/`、`traffic/`、`intercept/`、`report/`、`llmhttp/`、`llmpool/`、`llmrec/`、`mcphttp/`、`guard/`、`config/`、`selfupdate/`、`evidence/`、`notify/`、`skills/`、`docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md`。
- 规模：540 个 `.go` 文件、约 15.6 万行 Go；`db/schema.sql` 1724 行。
- 背景基线：以 `docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md`（v5，以下简称“整合方案”）为目标架构。该文件是**设计文档**，不是 as-built 文档；本报告逐条对照了它与代码。

---

## 0. 结论摘要

1. **ARTEX 原生控制面已经完备**：任务/资产/探索图/发现/证据/流量/案例/复测/报告/触发器/定时任务/沙箱/出口治理都有可运行实现，且不少并发细节做得较扎实（意图领取条件更新、任务删除栅栏、证据事务锁、租约任务等）。
2. **目标架构的 4 个关键落点基本不存在**：`agents.runtime/tool_policy`、LLM 价格/预算/档位路由、`api_tokens` 的任务/运行级绑定、`integration_runs/artifacts/links` 与 Strix/Cairn/Claude CLI 适配器。当前仓库内搜索不到 `claudecode`、`claude_code`、`strix`、`cairn` 的运行时实现。
3. **不是“只差一个适配器”**：Planner/Worker/Chat/ChatTrigger **四条执行入口都直接构造 `agentcore.Options` 并硬编码为原生 `*agent.Planner` / `*agent.Worker`**，没有可注入的 runtime 接口；触发器路径经 `ChatAgent` 执行，无法承接 `runtime=claudecode`（证据见 §4-P0-1）。
4. **存在一项结构性安全事实**：任务/企业 `scope` 只是提示词和覆盖率分母，**不是运行时强制授权边界**；`guard` 包明确写着“RoE authorization-scope mechanism was removed”。`task_scope` 在 schema 注释里被写成“授权边界”，但没有任何请求拦截/出口检查读取它（证据见 §4-P0-2）。
5. **`/mcp` 服务端基础可用，但当前不是 Gateway**：只有 11 个固定工具，token 只有企业级范围 + 建任务限额，没有 task/agent/run 绑定；长任务同步调用只有 2 分钟超时，无异步 receipt（证据见 §4-P0-3）。
6. **成本/路由继承确实缺层**：有 profile 故障转移链、provider 轮询和熔断，但没有价格字段、美元预算、按失败/关键路径升档与成功回档。`task_llm_profiles` 只会在“明确判定为额度耗尽”时单调前进，且 pinned worker 完全绕过任务链（证据见 §4-P0-4、P1-7）。
7. **Docker API 固定 `/v1.43` 且没有版本协商**，这会直接阻断新 Docker Engine 上的沙箱创建（证据见 §4-P1-1）。
8. **证据链做得比多数同类系统完整**：`traffic_evidence_snapshots` 按内容哈希存档、`finding_traffic_bindings` 有序绑定、报告写 `evidence_version` 防覆盖、finding 复测/案例/复测会话状态机都有落表。
9. **不少“文档声称的现有能力”实际没有**：单工具级 MCP 可见性、Skill 版本化、task_scope 的“授权边界”语义、多实例调度安全等（证据见 §6）。
10. **不建议直接进入实现**：先补 P0 的四条（runtime 挂载点、授权范围强制、task/run 级 token + Gateway、价格预算/路由），否则 CLI/Strix 接进来会以“原生路径”静默运行、以无边界权限读写任务，且成本不可控。

---

## 1. 能力清单（证据到文件:行号）

### 1.1 任务 / 资产 / 探索图 / 约束

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| 任务实体与状态机 | `db/schema.sql:506-596`；`server/server.go:2066-2088`；`db/tasks.go:98-100` | 状态 `created/running/paused/done/failed/timeout` + `queued` 标记；有任务级超时、无成果止损、worker 数、并发/排队。没有美元预算、routing policy、integration 版本字段。 |
| 企业 / 范围模型 | `db/schema.sql:27-34`（companies）、`:115-149`（company_scope）、`:763-794`（task_scope） | 企业范围支持域名/IP/CIDR/ICP；任务范围支持 company/domain/subdomain/ip/cidr/icp/keyword。**仅用于归属/覆盖度，未作为执行期强制边界**（见 §4-P0-2）。 |
| 资产库与任务资产 | `db/schema.sql:40-103`（assets 含 GIN/GIST 索引）、`:679-690`（task_asset_links）；`db/assets.go`；`agent/tools_insert.go:122`（insert_assets） | 资产有类型/技术/端口/C段/根域等多维检索，支持企业归属、任务关联、共享开关。 |
| 探索图（节点/边/锚点） | `db/schema.sql:153-260`（explorations/exploration_nodes/edges）；`db/schema.sql:277-282`（anchors） | 节点 kind 含 goal/intent/fact/hint/finding；边有 yields/derived_from 等；节点有 state/priority/owner。 |
| 意图领取与并发 | `db/exploration.go:1173-1181`（`UPDATE ... WHERE state='open'` 条件更新）；`server/engine.go:1016-1060`（workerLoop） | 领取是单语句原子 CAS；worker 池按 slot 动态扩缩；任务删除有 delete barrier（`engine.go:107-110`）。**没有跨进程的任务级 leader/租约**，多实例会各自 claim。 |
| 图读写工具 | `agent/tools.go:347`（graph_overview）、`:1115`（add_intent）、`:1243`（add_finding）、`:1378`（record_fact）；`agent/tools_insert.go:653`（WorkerTools）、`:673`（MainAgentTools）；`agent/tools.go:2073`（PlannerTools） | Planner/Worker/Main 各自有受控工具集；Host 工具（流量/编排）在 `server/assembly.go:163-177` 统一叠加。 |
| 约束与策略注入 | `db/schema.sql:288-297`（task_constraints）；`agent/planner.go:418-420`、`agent/worker.go:181-184`（注入 system prompt）；`server/constraints_api.go` | 约束是提示词级行为规则，不是 Hard Enforcement；`intercept` 规则才是运行期工具拦截（见 1.6/1.7）。 |
| 任务关联/继承 | `db/schema.sql:639-674`（模板/关系）、`:679-690`（资产链接）；`db/schema.sql` 中有 `source_task_ids` 相关实现（`server/server.go:2105-2119`、`db/task_context.go`） | 子任务可只读继承来源任务资产/结论；继承范围有上限（`db/tasks.go` 的 `MaxTaskSourceCount=8`）。 |

### 1.2 Agent 体系（Planner / Worker / MainAgent / 自定义 / Chat）

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| 内置 agent 角色与种子 | `db/db.go:175-219`（builtinAgents 定义）、`:219-...`（seedBuiltins）；`db/schema.sql:797-830`（agents）；`server/server.go:227-275`（prompt/工具/可见性装配） | 内置 goals/planner/mainagent/worker/auto/asset_mapper/pentest；reporter 由迁移 seed。`role` 受 CHECK 限制，`builtin` 可区分。 |
| Planner 决策循环 | `agent/planner.go:361-515`（`Plan`）；`server/engine.go:889-985`（事件 + 心跳触发，debounce） | 图变化/worker done/finding/goal/hint 触发，心跳兜底；产出 open intent；可 `prove_goal`；有 `kill_work`/`steer_work` 回调。**Planner 可带 Bash/WebFetch 直接对目标做轻量探测**（提示词允许 ≤3 次，代码未限制次数），且无独立墙钟预算（见 P1-6）。 |
| Worker 执行单条意图 | `agent/worker.go:353`（Execute）、`:365-573`（execute）；`server/engine.go:1100-...`（runIntent） | 每个 intent 独立 transcript/session；支持 `ExecuteWithMessage` 人工加消息；Bash 走 `toolguard`；支持 task 级 deadline clamp + SDK settlement（`worker.go:465-496`）；写回 fact/asset/finding。 |
| MainAgent（人机接口） | `agent/mainagent.go:119-245`（Chat） | 与任务图绑定，工具含 graph/list/hint/intent/goal/constraint/steer；不是自主循环。 |
| 自定义 Agent / 通用 Chat | `agent/chat.go:110-238`（ChatAgent.Chat）；`server/conversations.go:603-709`（runConversationTurn）；`server/server.go:648-656`（resolveChatAgent） | 纯 assistant：默认工具 + 可见 skill/MCP + DB tools 过滤；会话历史按 sessionID resume；**所有自定义 agent 和触发器都走这条 ChatAgent 路径**。 |
| Auto（平台编排 Agent） | `agent/promptcatalog.go:15-27`（auto prompt）；`server/orchestration.go:66-93`（编排工具集）；`server/platform_tools.go:18-36`（平台工具） | Auto 可以建改 skill/custom tool/MCP、建/控任务、读轨迹/漏洞/报告；`/mcp` 服务端故意不暴露这些高危写工具（`server/mcp_server_tools.go:18-20`）。 |
| Agent 工具解析 | `agent/assembly.go:43-80`（AugmentTools）；`server/assembly.go:26-191`（DB 可见性 → Skill/MCP 工具装配）；`server/assembly.go:229`（wireTools） | 先 base 工具 + 可见 skill/MCP，再经 DB tools 表过滤/覆盖描述；panic 兜底；MCP/skill 工具不受 tools 表绑定过滤。 |
| 工具鉴权/拦截 Hook | `guard/guard.go:46-124`（PreToolUse/applyIntercept）；`agent/worker.go:479`、`agent/planner.go:458`、`agent/chat.go:188`、`agent/mainagent.go:189`（`PermissionMode: ModeBypass`） | 拦截由 DB 规则 + 可选 Jev LLM judge 决定；**SDK 权限模式为 Bypass**，没有代码级 RoE/scope。 |

### 1.3 Agent prompts：版本、变量、触发器

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| Prompt 版本化 | `db/schema.sql:835-849`（agent_prompts 唯一 `(agent_id, version)`）；`agents.current_prompt_id` 外键（`db/schema.sql:803-804`、`:846-850`）；`db/config.go:759-805`（CurrentPrompt/SeedPromptIfEmpty/SavePrompt） | 每次保存 append 新版本；`ResetPromptToDefault` 也追加版本；启动只初次 seed，不覆盖用户编辑（`server/assembly.go:207-220`、`server/server.go:228-...`）。 |
| Prompt 变量目录 | `db/schema.sql:851-862`；`db/db.go:175-219`、`:232-...`（seed agent_prompt_vars）；`server/server_mgmt.go:2215-2245`（全局 `Now/DataDir`） | 每个内置 agent 有变量目录；用户模板引用目录外变量渲染失败会回退默认（`agent/prompt.go:53-77`、`:79-89`）。**ChatAgent 只暴露 DataDir/Now**（`agent/chat.go:95-99`）；触发器的 task 上下文仅拼进消息（`server/conversations.go:868-888`），没有 TaskID/TaskGoal/TaskScope/RunID 模板变量。 |
| Prompt 覆盖与安全尾段 | `agent/prompt.go:13-18`（PromptOverride/OpsecEnabled）；`agent/prompt.go:20-28`（OPSEC 固定块）；`agent/worker.go:246-257`（流量块/产物输出规约由代码追加） | 用户可改正文，但 OPSEC 块、流量工具说明、中间产物规约由代码固定追加，不能被 DB prompt 删除。 |
| 触发器模型 | `db/schema.sql:1033-1054`（agent_triggers 六种条件）；`server/triggers.go:24-85`（CRUD/校验）；`db/triggers.go:14-32`、`:68-99` | 支持 interval / on_finding / on_goal_met / on_task_timeout / on_tool_call / on_task_create；**仅自定义 agent 可创建**（`server/triggers.go:58-60`）；on_tool_call 要求 ToolNames 非空。 |
| 触发器执行 | `server/scheduler.go:118-326`（每 5s tick，六类事件）；`server/conversations.go:964-...`（runTriggeredRun → runConversationSync → ChatAgent）；`server/conversations.go:746-890`（按 agent 的串行/并行、合并策略） | 状态水位存 `scheduler_state`；事件水位全局跨任务；只在进程内调度；每次 fire 创建 Conversation，经 ChatAgent 运行。**无 runtime 分支**。 |
| 任务级定时 | `server/calendar_schedule.go:228-...`（fireTaskSchedulesAt，按周/一次性窗口）；`db/schema.sql:1073-1123`（task_schedules/task_schedule_tasks）；`server/schedules.go` | 支持时区、日期/星期、开始/结束时间、立即启动、代理路由；按窗口起停任务。 |

### 1.4 LLM Profile / 故障转移 / 配额 / 路由 / 价格 / 预算

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| LLM Profile 数据模型 | `db/schema.sql:363-480`（llm_profiles）；`db/config.go:81-...`（读取/保存）；`db/schema.sql:480-493`（llm_profile_health） | 支持 openai/anthropic/openai-responses/gemini/jev；base_url/proxy/model/api_key/速率/上下文窗口/思考开关与强度/流式/输出上限/会话头/三组重试；priority/pool_exclude/is_default。**没有价格字段**。 |
| Profile 解析优先级 | `server/task_llm.go:112-160`（agent 绑定 → task/conversation pin → 任务链 → 全局）；`server/server.go:677-...`（providerForProfile）；`server/server.go:648-656`（Chat agent 按会话 profile） | pinned worker 完全独占其 profile（`server/task_llm.go:113-123`），缺 profile 直接失败而不是降级；该路径不推进任务链状态。 |
| Provider 级故障转移/轮询 | `server/llmpool.go:60-87`（构建链）；`llmpool/pool.go:82-123`（Stream 安全窗口故障转移）、`:130-161`（Complete）；`llmpool/health.go:134-160`（熔断）；`server/llmpool.go:22-58`（持久化冷却） | Chain = active 头 + 按 priority 排序；同优先级轮询；按错误性质熔断并持久化到 `llm_profile_health`；可跳过上下文装不下的成员。 |
| 任务级 profile 链 | `db/schema.sql:727-746`（task_llm_profiles）；`db/task_context.go:462-544`（Mark...QuotaExhausted）；`server/task_llm.go:219-237`（stream hooks）、`:86-88`（严格额度判定） | 链按 position 前进，带 revision 乐观锁和 exhausted 状态；**只有明确额度/余额耗尽文本才前进**，普通 429/5xx/超时不会切换任务级 profile（provider 级若有 pool 才会切）；没有成功回档/升档。 |
| 速率配额 | `db/schema.sql:372-374`（rate_per_second/minute）；`agent/provider.go:286-312`（`RequestLimiter`）；`agent/request_limiter.go` | 按 profile 共享限速器；`providerForProfile` 缓存保留 limiter 历史（`server/server.go:59-...`）。 |
| 任务级成本/预算 | `db/llm_usage.go:15-49`（只有 token 维度）；`server/task_llm.go`/`server/engine.go` 中无美元字段；`db/schema.sql:506-596` 任务字段只有 `timeout_seconds/no_result_*` | 无价格、无 USD 成本、无单轮/单任务/每日预算、无预算耗尽 stop_reason。 |
| Token 记账 | `agent/capture.go:118-147`（usage 事件）；`agent/capture.go:162-...`（activity 携带 token）；`db/llm_usage.go:69-80`（InsertLLMUsage）；`db/exploration.go:1238-1255`（TokenTotal） | `llm_usage` 每 LLM 调用一行，成功/失败都记录；统计按 model/task。**无 cost 列、无 integration/CLI/Strix 用量入口**。 |

### 1.5 MCP：client / server / token / 审计

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| ARTEX 作为 MCP client | `db/schema.sql:864-907`（mcp_servers stdio/http/sse、env、insecure、mcp_tools_cache）；`server/mcpdiscover.go:84-106`（connectMCP）；`mcphttp/client.go:95-119`（Streamable HTTP）、`:124-...`（legacy SSE）；`server/mcpstdio.go:134-...`（stdio） | stdio 在本地或沙箱内运行；HTTP 的 `env` 复用作 Header（`mcpdiscover.go:96-97`）；支持 `insecure` 跳过 TLS 校验；stdio/HTTP 均可按权限启动外部进程/访问 URL。 |
| MCP 工具命名/扩展 | `mcphttp/client.go:35`（`mcp__server__tool`）；`server/assembly.go:102-119`（展开工具）；`agent/conversations` 汇总 | 工具会合并进 agent 的 base 工具集；Skill 可声明 `mcps:` 做门控（见 1.6）。 |
| ARTEX 作为 MCP server | `server/mcp_server.go:131-239`（/mcp：initialize/ping/tools/list/tools/call）；路由注册 `server/server.go:1233-1239` | 无状态 JSON-RPC，POST-only，不实现 SSE/batch；来源白名单（`server/mcp_server_access.go:14-30`、`:172-178`）；Open 默认读 `mcp_server_enabled=false`（`db/api_tokens.go:17-19`）。 |
| MCP token 鉴权 | `server/mcp_server.go:241-265`（Bearer）；`db/api_tokens.go:24-78`（scope、过期、撤销、usable）；`db/schema.sql:1683-1702`（api_tokens） | Scope 仅 `read/task:create/task:control`；token 只存 SHA-256，明文仅创建时一次返回；企业范围仅 `company_ids`。**无 task_id/agent_key/run_id/kind 列**（架构目标要求）。 |
| Token 限额 | `server/mcp_server_tools.go:388-460`（spawn_task 全局锁 mcpCreateMu + quota）；`:497-530`（`MaxActiveTasks`/`MaxTasksPerHour`）；`db/api_tokens.go:282-310`（api_token_tasks） | `api_token_tasks` 只用于建任务配额/计数，**不是读权限**；未绑定企业的 token `mcpTaskVisible` 返回 true（`server/mcp_server_tools.go:176-190`）。 |
| MCP 审计 | `server/mcp_server.go:267-314`（tools/call 写审计：token/name/tool/args/ok/result/remote/duration）；`db/api_tokens.go:327-338`（插入 + 保留 20000 行）；`db/schema.sql:1713-...` | 审计参数/结果截断后保存；token 删除后审计仍保留（无 FK）；无 agent/run/task 维度。 |
| 当前对外工具集 | `server/mcp_server_tools.go:45-159` | 只有 11 个：list_tasks、get_task、get_task_graph、list_task_findings、list_companies、list_task_categories、list_llm_profiles、spawn_task、pause_task、resume_task、add_task_hint。没有 add_task_intent/set_goal/steer/get_finding/asset/traffic/skill/strix/receipts。 |

### 1.6 Skill 加载与 MCP 门控

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| Skill 目录与加载 | `skills/*/SKILL.md`（api-recon、playwright-cli、scopesentry）；`server/server.go:276`（skillDir 注入）；`server/assembly.go:34-63`（按 agent 可见 skill 目录名加载） | Skills 是文件系统目录，无 DB 版本表/历史；当前仓库 3 个 skill，均没有 `mcps:` 声明。 |
| 可见性 | `db/schema.sql:908-926`（agent_visibility MCP 可带 mcp_tool_name；agent_skill_visibility）；`db/config.go:1051-1108`（AgentVisible / SetAgentVisibilityKind） | 网络层按 server 粒度过滤；`mcp_tool_name` 只在数据库约束里出现，**代码从不按它过滤工具**（见 P1-4）。 |
| Skill 元工具与延迟工具 | `agent/assembly.go:14-27`（DeferredInfo）；`server/assembly.go:123-157`（UnlockSet / OnInvoke / meterSkillTool）；`agent/deferred.go:18-26`（系统提示 deferred 块）；`agent/chat.go`/`worker.go` 的 `seedUnlockFromHistory`（`agent/deferred.go:34-50`） | 可见 skill 打包成一个 Skill 元工具；skill 声明的 MCP server 工具默认不暴露 schema，调用 Skill 后解锁；会话 resume 时从历史 Skill 调用恢复解锁。工具解锁是**server 级**，不是单工具级。 |
| Skill 调用账本 | `db/schema.sql:931-947`（skill_usage）；`server/assembly.go:152-157`（meterSkillTool）；`server/skill_usage.go` | 记录 skill/agent/task/session/args_len/found（含未命中）；不记正文。 |
| Skill 上传/编辑 | `server/server.go:1150-1162`（API）；`server/server_mgmt.go:1124-...`（写入/上传）；`server/skill_zip.go`（zip 解包安全检查） | 支持创建/上传/编辑/删除文件；无版本历史/回滚。 |
| Skill 与 Strix/Cairn | `skills/` 下无 `strix-pentest`/`cairn-compat`；仓库内无 strix/cairn 代码（grep 结果为空） | 目标架构要求的 skill 尚未存在；`mcps:` 门控机制可用，但当前没有服务被它门控。 |

### 1.7 沙箱 / Docker / 出口 / 代理 / 流量证据

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| 运行模式 | `internal/sandbox/types.go:16-31`（Mode/Scope）；`:98-156`（ConfigFromEnv，默认非 docker → local）；`internal/sandbox/manager.go:106-124`（Enabled） | Docker 模式下容器化；Local 模式下无隔离，`Bash` 直接在宿主进程用户下执行（`internal/toolguard/bash.go:68-81`）。compose 默认 `ARTEX_SANDBOX_MODE=docker`（`docker-compose.yml` artex 环境段）。 |
| Docker 容器安全参数 | `internal/sandbox/manager.go:724-831`（Binds/NetworkMode/Memory/NanoCPUs/PidsLimit/CapDrop ALL/CapAdd NET_RAW 或 no-new-privileges）；`internal/sandbox/manager.go:700-...`（工作目录权限） | 默认 `User=1000:1000`、cgroup 资源限制、`Init=true`、`Tmpfs /tmp`、CapDrop ALL；`AllowNetRaw=true` 时加 NET_RAW（nmap/ping 需要）。容器不是 read-only rootfs；`Dockerfile.sandbox` 决定镜像内工具。 |
| Docker API 客户端 | `internal/sandbox/docker_client.go:20`（`const dockerAPIVersion = "/v1.43"`）、`:89`（所有请求拼该前缀）；`:32-70`（unix/tcp/http 连接）；`:96-98`（X-Artex-Docker-Token） | 硬编码 API 版本，无 `/version` 探测；未设 DOCKER_HOST 时直连 `/var/run/docker.sock`（root 等价权限，`types.go:104-110`）。 |
| 沙箱生命周期与并发 | `internal/sandbox/manager.go:315-403`（Acquire/Release/IdleStop）；`:680-...`（Ensure 容器创建，per-target mutex）；`internal/sandbox/manager.go:35-66`（Manager 状态） | 每 target 串行化；auto-stop/idle-stop；后台 reaper；容器 IP→owner 映射用于流量归属；沙箱被用于 Worker/Chat/stdio MCP/CustomTool（`manager.go:33-34` 注释与 `server/mcpstdio.go:134-...`）。 |
| 流量记录代理 | `traffic/traffic.go:220-...`（Open）；`:735-833`（record flow）；`:1083-...`（Search）、`:1217-...`（Page）、`:1335-...`（Get）；`traffic/netstack.go`/`transparent.go`（透明网关） | 记录 HTTP(S) 请求/响应、headers、正文（大正文 blob），SQLite FTS 索引；页面可检索。 |
| 出口治理 | `traffic/ssrf_guard.go:12-...`（SSRFGuardConfig/Check）；`server/sandbox_api.go:53-59`（任务级 egress blacklist，local/Docker 均生效）；`:99-131`（仅 Docker 模式启用 SSRF guard）；`server/egress_blacklist.go` | 任务级黑名单来自 asset intercept rules；SSRF guard 阻止代理打 ARTEX/PG/docker-socket-proxy/元数据/内网（Docker 模式下）。**没有按 task_scope 做出口白名单**（见 P0-2）。 |
| 透明网关 / 容器源地址归属 | `cmd/artex-gateway/main.go`、`iptables_linux.go`、`tun_linux.go`；`traffic/gateway_protocol.go`；`traffic/netstack.go` | 独立 gateway 进程可透明接管沙箱流量；按容器源 IP 归属到 task/session（`server/sandbox_api.go:33-44`）。 |
| 流量证据快照 | `db/schema.sql:1252-1281`（traffic_evidence_snapshots + finding_traffic_bindings）；`evidence/store.go:182-204`（Record 事务锁 + prepare）+ `:197-...`（Bind）；`db/finding_traffic.go:342-408`（RecordFindingTx）；`server/finding_traffic.go`（API） | 请求/响应头+哈希+长度快照，文件按 hash 存储；`evidence` 事务用任务锁 + advisory 锁协调；报告写入校验 `evidence_version`（`agent/tools.go:1243-...` / `server/orchestration.go:605-652`）。 |

### 1.8 漏洞 / 复测 / 案例 / 报告

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| 发现（findings） | `db/schema.sql:1181-1214`；`db/findings.go:91-110`（AddFinding）；`db/finding_traffic.go:342-408`（ReportFinding 事务：节点 + finding + anchors + edge + 流量绑定 + 通知）；`agent/tools.go:1243-...`（report_finding） | 漏洞独立表 + 探索图 finding 节点双写；severity/status 是白名单字符串（`db/findings.go:47-75`），无状态迁移图；无 source/engine/source_ref 字段。 |
| 漏洞处置状态 API | `server/server.go:988`（PATCH /api/exploration/findings/{id}）；`:2992-3035`（patchFinding：白名单校验 + `SetFindingStatusWithNotify`）；`db/notification.go:453-...`（状态变更事务 + 推送事件） | 支持 9 种状态；**任意状态可跳任意状态**，没有 review/confirmed/candidate 状态机约束。 |
| 流量绑定与证据报告 | `db/schema.sql:1252-1281`；`server/finding_traffic.go:148-...`；`agent/finding_workflow.go`（绑定工具开关/提示）；`server/finding_workflow.go` | 支持自动/手动绑定、开关控制、写报告时必须携带 evidence_version 防止覆盖新证据；绑定不可猜测 ID。 |
| 手动复测 | `db/schema.sql:1217-1247`（finding_retests，含一个进行中唯一索引）；`server/finding_retests.go:34-...`、`:61-...`（发起复测会话）；`db/finding_retests.go` | 独立会话、状态 pending/running/completed/failed/stopped、verdict reproduced/fixed/inconclusive；可自动把 finding 改为 fixed（`db/finding_retests.go:245-249`）。 |
| 漏洞案例（去重/合并） | `db/schema.sql:1504-1640`（finding_cases/members/events/suggestions/review_runs）；`server/finding_cases.go:274-...`（case 工具）；`server/finding_cases.go` 路由 | 有成员、审计事件、重复检测建议、案例报告版本；仍允许“同一漏洞多次 report_finding”生成独立 finding，去重靠人工/Agent 工具。 |
| 报告 | `report/report.go:49-...`（单 finding Markdown）；`report/findings.go:37-...`（列表 Markdown）、`:100-...`（单条 Markdown）、`:157-...`（CSV）；`server/finding_report.go:15-...`（Agent 生成）；`server/system_backup.go` 不涉及 | 结构化 Markdown + CSV 导出；报告流程由 reporter agent 通过 `update_finding_report` 写入。 |

### 1.9 调度 / 定时

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| Planner 事件 + 心跳调度 | `agent/planner.go:152-173`（TriggerEvent 类型）；`server/engine.go:889-985`（timer + debounce + 心跳）；`db/tasks.go:98-100`（心跳下限 600s） | 图变更/worker 完成/发现/goal/hint/用户取消都会触发；内部有 `t.notify` 缓冲与 drain；**仅在单进程内存中**。 |
| Agent 触发器调度 | `server/scheduler.go:22-58`（5s tick）；`:118-133`（每 tick 六类）；`:136-326`（水位推进）；`db/triggers.go:96-99`（ListEnabledTriggers） | 触发器依赖 `scheduler_state` 水位；水位在事件消费后写入；事件消费与水位写入不是一个事务。 |
| 任务日历调度 | `server/calendar_schedule.go:228-...`；`db/schema.sql:1073-1123`；`server/scheduler.go:54`（reconcileConcurrency） | 按窗口启停任务、并发上限补位；`scheduleMu` 是进程内锁。 |
| 任务超时/无结果止损 | `server/engine_timeout.go:128-...`（coordinator）；`:212-...`（no-result checkpoint）；`db/task_no_result.go:30-58`；`db/schema.sql:521-524` | 任务级 wall-clock + no-result 秒/最小漏洞数；`no_result` 计数按 distinct finding/case 实体（`db/task_no_result.go:30-40`）。 |
| 异步/后台 | `server/engine.go:68-76`（model_error 重试）；`server/engine.go:1016-...`（workerLoop）；`agent/worker.go:565-573`（SDK settlement） | 没有通用 job queue/异步任务表；长任务依赖 goroutine + DB 状态；多实例不安全。 |

### 1.10 认证 / 加密 / 备份 / 自更新

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| 管理端认证 | `server/auth.go:86-138`（HS256 JWT 7 天、cookie/Authorization/?token 提取）；`:157-200`（首次设置密码 bcrypt）；`server/auth.go:19-29`（密码策略） | 单管理员模型；`requireAuth` 放行 `/api/auth/*`、`/api/health`、`/api/internal/gateway/*`（`server/auth.go:120-123`）；JWT 无撤销/轮换/设备绑定；query token 供 SSE。 |
| Basic Auth 门 | `server/basic_auth.go:21-120`（配置、cookie、签名）；`server/server.go:1230-1239`（外层包装；/mcp 特意绕过） | 可选 HTTP Basic 登录门，独立 cookie/子密钥；与 JWT 分开。 |
| 凭据存储 | `db/schema.sql:363-372`（llm_profiles.api_key）；`db/config.go:84`（读取 api_key）；`db/schema.sql:1426-1431`（notification credentials JSON）；`db/api_tokens.go:142-146`（API token SHA-256） | LLM key、第三方通知密钥等明文存 PG；只有 API token 做了 hash。JWT key 存 `keyDir/jwt.key`，首次随机生成并 0600（`server/auth.go:55-83`）。 |
| 备份 | `server/system_backup.go:124-160`（导出入口，拒绝运行中任务）；`:161-264`（tar.zst：PG COPY 分片 + data files + skills + manifest）；`db/backup.go:112-135`（DumpTables 全表 COPY）；`db/backup.go:137-152`（恢复前表结构校验） | 备份是明文 zstd tar（包含 `llm_profiles` 的密钥、通知密钥、数据目录文件、MITM CA 等）；`ApplyPendingRestore` 在启动时替换数据。没有备份加密/口令保护。 |
| 自更新 | `selfupdate/stage.go:97-...`（SHA256 校验）、`:160-211`（parseSums/digest）；`selfupdate/bootstrap.go`；`cmd/artex/main.go:79-87`（启动换装）；`selfupdate/selfupdate.go` | 下载 release 资产、SHA256 校验、暂存/失败回滚；未发现代码签名或签名校验；版本比较/平台判断在 `selfupdate`。 |

### 1.11 平台 / 编排工具

| 能力 | 证据 | 现状与限制 |
|---|---|---|
| 跨任务编排工具 | `server/orchestration.go:66-93`：list_tasks、list_llm_profiles、spawn_task、pause_task、resume_task、get_task_graph、list_task_findings、add_hint、set_task_goals、add_task_intent、get_worker_trace、list_worker_traces、search_worker_traces、get_task_node_detail、read_task_file、update_finding_report、get_finding_traffic、bind_finding_traffic、list_proxy_pool、set_task_proxy、list/CRUD task schedules | 默认绑定到 `auto`（`server/orchestration.go:686-697`）；也用于 mainagent 等按工具表绑定；`delegateToTask` 复用任务内工具并做任务存在/删除栅栏（`server/orchestration.go:174-208`）。 |
| 平台管理工具 | `server/platform_tools.go:18-36`：create_skill、update_skill_file、create_custom_tool、update_custom_tool、create_mcp、update_mcp、delete_assets_by_host | 默认绑定 auto；这些能力可创建 shell/command/script/http 工具与 MCP server（`server/platform_tools.go:197-244`、`:295-...`）；MCP 服务端不暴露这些工具（`server/mcp_server_tools.go:18-20`）。 |
| 任务文件读取 | `server/sandbox_attachments.go:158-215`（read_task_file：ResolveConfined + Lstat 普通文件 + 64KB） | 跨容器产物只读查看，防路径穿越；同类路径约束在 `internal/sandbox/path.go:16-66`。 |
| 代理池/任务代理路由 | `server/proxy_pool.go`、`server/task_control.go`、`server/schedules.go`、`db/schema.sql` 中 schedule proxy 字段 | 支持任务/日程的代理模式（inherit/direct/pool/proxy）；容器路由与 gateway 快照在 `server/gateway_api.go:34-...`。 |

### 1.12 测试与构建

- 每个包大量 `_test.go`，共 540 个 Go 文件，覆盖 schema/DB 迁移、并发、代理、沙箱、MCP、finding、retest、case、触发器、llm failover 等；例如 `server/engine_*_test.go`、`db/task_context_lock_test.go`、`db/finding_traffic_archive_test.go`、`llmhttp/client_test.go`。静态审计未运行测试。
- `go.mod` 依赖 `github.com/Autumn-27/norma`（agent core/llm/tool/hook/transcript/permission/skill 等），这是所有执行路径的 SDK 基础。

---

## 2. 架构现状图与关键数据流（简短）

```
                          浏览器（ARTEX Web）
                                   │ JWT / api_token
                                   ▼
                         server.Handler()
              ┌────────────┬───────────────┬──────────────┐
              │ /api/*     │ /mcp          │ 内嵌前端     │
              │ requireAuth│ Bearer token  │              │
              └─────┬──────┴───────┬───────┴──────────────┘
                    │              │ 当前 11 个白名单工具
                    ▼              ▼
    ┌──────────────────────┐   ┌──────────────────────────┐
    │ REST controllers     │   │ mcp_server.go             │
    │ conversations/engine │   │ + mcp_server_tools.go     │
    │ tasks/agent/mcp/...  │   │ + api_tokens + audit      │
    └───────┬──────────────┘   └─────────────┬────────────┘
            │                                │
            ▼                                ▼
   ┌────────────────────────────────────────────────────┐
   │ Server / Manager / Engine（单进程内存态调度）        │
   │  tasks ── plannerLoop（事件+心跳）──► Planner.Plan  │
   │         └ workerLoop（worker slots）──► Worker.Execute│
   │  MainAgent.Chat / ChatAgent.Chat / trigger → Chat   │
   │  Scheduler（5s）：agent_triggers + task_schedules    │
   └───────┬───────────────────────────────┬────────────┘
           │ 直接构造                       │ 直接构造
           ▼                               ▼
   agentcore.Options（normal norma SDK）   agent.ChatAgent/Planner/Worker
           │
           ├─ ToolSet（图/资产/漏洞/流量工具）
           │      └─ AugmentTools：DB 可见 skill + MCP 客户端工具
           ├─ guard hooks（DB intercept rules + Jev judge）
           ├─ Bash（toolguard：本地/ Docker 沙箱）
           ├─ WebFetch / web_search（记录代理或独立代理）
           └─ LLM provider（taskLLMRuntime / ChatAgent profile）
                    │
                    ├─ providerForProfile → llmpool.Pool → 单 profile provider
                    ├─ task_llm_profiles 任务链（仅额度耗尽时前进）
                    └─ llmrec 记录（llm_records）+ llm_usage（token）

数据写入：
  ToolSet.record_fact / insert_assets / report_finding
      → Evidence/ExplorationStore/PG
      → finding 节点 + findings 行 + traffic_evidence_snapshots
      → engine.Notify（debounce）→ Planner 下一轮
  finding 触发器 → Scheduler → runTriggeredRun → Conversation → ChatAgent（reporter/自定义）
  Worker/Planner 结束 → NotifyDone/Finding → Planner
```

关键数据流要点：

1. **人 → 任务**：UI/API 创建 task，写 `tasks` + `explorations`；`Engine.Run` 启两条（及 worker 多个）goroutine。
2. **Planner → Intent → Worker**：`Planner.Plan` 写 intent 节点（open）；`workerLoop` 用条件 UPDATE claim，`runIntent` 调 `Worker.Execute`，写回 fact/finding/asset；完成后通知 Planner。
3. **工具与可见性**：每次 agent run 都从 PG 解析 agent prompt、tools 绑定、skill 可见性、MCP 可见性，再构建 `agentcore.Options`；不存在跨 runtime 的统一 ToolResolver。
4. **证据**：Bash/WebFetch/浏览器经记录代理写 `traffic` SQLite；report_finding 在事务里创建 finding 节点/行并按需绑定快照；报告写 `evidence_version` 检查。
5. **外部 MCP**：token + 11 个函数直接调用 Manager/Engine/ToolSet；任务访问只按 token 的 company 范围过滤，无 task/run 级隔离。

---

## 3. 现有代码已满足目标架构、可直接复用的部分

1. **Agent 唯一身份与配置来源**：`agents`（role/llm_profile_id/max_turns/run_seconds/web_search/wrapup/trigger_*）+ `agent_prompts` 版本 + `agent_prompt_vars` + `tools` 绑定 + skill/MCP 可见性 + `agent_triggers` 已齐备，目标中的 `runtime`/`tool_policy` 只需**增量列 + 解析入口**，不需要重做 Agent 模型（`db/schema.sql:797-926`、`server/assembly.go`）。
2. **统一工具装配的雏形**：`agent.AugmentTools` + `server.wireAgentAugment` + `agent.DeferredInfo` 已经在 native 侧实现了“base 工具 + skill/MCP + DB 工具表过滤”的单一解析流程（`agent/assembly.go:43-80`、`server/assembly.go:26-191`）。将其抽成 `ResolveAgentTools` 后可直接给 Gateway/CLI 复用。
3. **LLM Profile 统一配置**：多格式/代理/限速/输出上限/重试/健康/熔断/故障转移链已实现，所有引擎都应从这里渲染 key/URL/model；Claude/Strix 只需要渲染层与价格字段（`agent/provider.go:142-338`、`server/llmpool.go`、`llmhttp/client.go`）。`llm_profiles` 当前已存 provider/BaseURL/Proxy/Model/APIKey/流式/重试，足够接 CLI。
4. **MCP 双向基础**：client 支持 stdio/http/sse，含自定义 header、会话初始化、工具命名；server 的 `/mcp` 已有 Bearer、scope、来源白名单、审计、限流式单请求超时（`server/mcp_server.go`、`server/mcp_server_tools.go`、`mcphttp/client.go`、`mcpstdio.go`）。Strix/Cairn 注册为 `mcp_servers` 就能被 ARTEX Agent 看见，不需要新传输层。
5. **Skill 机制**：目录式 skills、Skill 元工具、`mcps:` 门控、`skill_usage` 账本、上传/编辑接口都已存在，能承载 `strix-pentest`/`cairn-compat`（`agent/deferred.go:18-50`、`server/assembly.go:137-157`、`server/server.go:1150-1162`）。
6. **调度骨架**：Engine 事件驱动 + planner heartbeat + agent_triggers + task_schedules + task timeout/no-result + concurrency admission，已经覆盖 Cairn 的场景需求；缺的是**可配置模型路由/预算**与 **多实例安全**。
7. **证据/报告/复测/案例**：finding 独立表 + 图节点双写、有序流量绑定、内容哈希快照、evidence_version、案例合并/重复建议、复测会话、报告生成器全部可继续作为 Strix 候选落地后的 canonical 事实层（`db/schema.sql:1181-1281`、`:1504-1640`、`report/`、`evidence/store.go:182-...`）。
8. **出口与流量治理**：记录代理、SSRF guard、任务级 egress blacklist、透明网关、容器 IP 归属、代理池/日程路由都已存在；Strix runner 的独立 Docker 访问面/流量审计只需在部署层拆分，不必重造（`traffic/`、`server/sandbox_api.go:53-131`、`cmd/artex-gateway`）。
9. **运维面**：JWT/Basic Auth、API token 哈希、备份/恢复启动前替换、自更新暂存校验与失败回滚、系统指标/日志，可作为宿主控制面的底座。

---

## 4. 关键缺口与风险（P0/P1/P2）

> 风险按“对目标架构的阻塞程度 + 安全/成本影响”排序。每条给出失败机制，而不只是缺字段。

### P0-1 Agent runtime 挂载点不存在，四条入口全部硬编码 native

- 证据：
  - `agents` 表无 runtime/tool_policy：`db/schema.sql:797-830`（只有 role/llm_profile/max_turns/run_seconds/trigger_*）。
  - Engine 的解析器签名硬编码：`server/engine.go:151-153`（`resolve func(*Task) (*agent.Planner, *agent.Worker)`、`workerResolve func(*Task, WorkerSlot) (*agent.Worker, error)`），setter 在 `server/engine.go:744-759`；server 注入在 `server/server.go:203-212`。
  - 四条入口直接 new 并跑 agentcore：
    - Planner：`agent/planner.go:451`（`agentcore.Options{...}`），由 `server/engine.go:889` 驱动。
    - Worker：`agent/worker.go:472`，由 `server/engine.go:1016`/`:1100` 驱动。
    - Main/Chat：`agent/mainagent.go:182`；`agent/chat.go:181`。
    - 自定义 Agent 与触发器：`server/server.go:648`（`resolveChatAgent`→ChatAgent）、`server/conversations.go:603-709`（`runConversationTurn` 调 `ChatAgent.Chat`）；触发器 `server/conversations.go:964-...` 最终进入同一路径。
  - 触发器只允许自定义 agent：`server/triggers.go:58-60`。
- 失败机制：按整合方案在 `agents` 增加 `runtime=claudecode` 后，若只改 `ChatAgent`，则 Planner/Worker 仍静默运行 native；若改 `Engine` 的 resolver 类型，会牵动 `server/engine.go`、`server/task_llm.go:575`（agentsForTask 创建 native NewWorker/NewPlanner）、`server/server.go:203-212` 和聊天/触发路径。当前没有“未实现 runtime 显式报错”的代码路径。**这正是整合方案 §4.5 列的 P0 项，且现在完全未做。**
- 附加问题：所有执行器都构造 `agentcore.Options`，没有可替换的 `RunRequest/RunResult` 或 runtime 接口；Claude CLI 若要接管整个 agent 循环，必须新增 adapter 并复用同一 ToolResolve/Skill/预算/证据语义。

### P0-2 授权范围（task_scope/company_scope）未作为运行时强制边界

- 证据：
  - `guard/guard.go:1-7` 明确：“The RoE authorization-scope mechanism was removed; a replacement may be added later.”；`guard/guard.go:83-124` 只评估 DB intercept rules + 可选 Jev judge。
  - `db/schema.sql:763-768` 注释称 `task_scope` 是“资产覆盖度的分母 + 授权边界”；实际读取点：`server/server.go:2534-...`（API 列表）、`db/task_scope.go:277-331`（覆盖率计算）、`agent/tools.go:180`（注释）等，**没有任何工具/代理出口检查调用 task_scope 匹配**。
  - 任务级 egress blacklist 读取的是 asset intercept rules：`server/egress_blacklist.go:356-393`；与 scope 无关。
  - 沙箱出口 SSRF guard 只拦截基础设施/元数据/配置内网：`server/sandbox_api.go:99-131`；不做目标白名单。
  - 唯一在线的范围检查是 MCP token 的企业归属：`server/mcp_server_tools.go:463-530`（`mcpCheckCompanyScope`），它只影响 `spawn_task` 的创建，不限制后续 worker/CLI/沙箱访问其他 host。
- 失败机制：Worker/Planner 的 Bash、WebFetch、HTTP 工具、浏览器 MCP、未来 Claude CLI/Strix runner 都可能访问 `task_scope` 之外的域名/IP；提示词里的“只在授权范围内操作”不会阻止请求。多租户/合规场景下，一条被目标页面提示注入的 Agent 可以横向扫描或攻击未授权资产。**这不是低概率理论问题：Autonomous pentest 的整个价值就是自主决定打哪。**
- 建议先决定：是否维持“提示词约束 + 人工拦截规则”的产品语义；若目标是整合架构里的“与 Cairn/Strix 共用授权边界”，则必须补代码级 scope enforcement（见 §5）。

### P0-3 MCP Gateway 缺少 agent/run/task 级 token，且工具面不足以承接 CLI/主控

- 证据：
  - `api_tokens` 只有 `company_ids/scopes/max_active_tasks/max_tasks_per_hour`：`db/schema.sql:1683-1702`；`db/api_tokens.go:46-78`；`api_token_tasks` 明确是限额记录，不是任务 ACL：`db/schema.sql:1704-1712`、`db/api_tokens.go:282-310`。
  - 任务可见性只看企业：`server/mcp_server_tools.go:176-190`；未限定企业时 `mcpTaskVisible` 直接返回 true；`mcpLookupTask` 直接使用该判定（`:192-203`）。所有带 task_id 的 MCP 工具因此都没有任务级白名单。
  - 工具固定 11 个：`server/mcp_server_tools.go:45-159`；没有 intent/goal/steer/资产写入/完整 finding/流量/技能/strix/receipts，见 §3.3 与 §4.4 的目标项。
  - 每次 `tools/call` 只有 `mcpCallTimeout = 2 * time.Minute` 的同步超时：`server/mcp_server.go:33`、`:318-332`；没有异步任务/回执表。`strix_scan` 这类多分钟/多百轮任务会直接超时。
  - 审计没有 agent/run/task 字段：`db/api_tokens.go:313-338`；`mcp_audit_log` 表在 `db/schema.sql:1713-...`。
- 失败机制：整合方案要求为 Claude CLI 签发短时 `agent_run` token，使其只能看见当前 agent/task 的工具。当前 schema 无 `kind/agent_key/task_id/run_id`，也没有按 token 的 task_id 校验；临时 token 若下发，等价于把“该企业全部任务”的控制权发给外部 CLI/主控。缺少工具与回执则让 CLI 主控无法完成 add_intent/set_goal/steer，也无法等待 Strix 扫描完成。

### P0-4 没有价格/成本预算/档位路由，Cairn 的路由与止损无法继承

- 证据：
  - `llm_profiles` 无价格列：`db/schema.sql:363-480`；保存/读取 SQL 列清单也无价格：`db/config.go:83-84`、`:177-199`。
  - `llm_usage` 只有 token 维度：`db/llm_usage.go:15-49`；没有 cost/price；所有调用方只记 token（`agent/capture.go:118-147`）。
  - 任务与引擎无美元预算：`db/schema.sql:506-596` 只有 `timeout_seconds/no_result_*`；`server/engine.go`/`agent/*` 没有 budget 检查；`llm_records`（全量请求）是另一套审计，不参与成本控制。
  - 现有故障转移不是“档位”：`task_llm_profiles` 只记录 quota_exhausted（`db/schema.sql:727-740`）；推进逻辑只在额度耗尽时（`db/task_context.go:462-544`）；没有 `llm_routing_policies/state`，也没有成功回档/关键路径覆盖。
  - 任务链失败只在 `isQuotaExhaustedError` 时前进（`server/task_llm.go:86-88`、`:287`、`:368`）；`llm_profile_health` 只做单 profile 熔断，不存 per-task/per-agent failures。
  - `worker_pools` 是按 profile 分配 worker 槽位（`server/engine.go:849-...`、`server/manager.go:416-450`），不是按失败升档的路由。
- 失败机制：一次长任务/Strix/CLI 可以无限烧 token（仅受任务秒数上限约束），没有“单轮/单任务/每日美元预算”；Cheap 模型失败不会自动升级到 strong；没有成功回档；没有统一成本账本。目标架构明确要求 ARTEX 继承 Cairn 的预算止损与档位路由，这部分当前是**零实现**（仅 provider 级容灾）。此外 pinned worker 用固定 profile，该 profile 失败时不能走任务链（`server/task_llm.go:113-123`），已给“按 worker 分档”留下一个无法 failover 的陷阱。

### P0-5 目标集成组件（Strix / Cairn / Claude CLI）在仓库内完全不存在

- 证据：全仓 `grep` 无 `claudecode|claude_code|strix|cairn` 的 Go/SQL 实现（仅 `docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md` 命中）；`skills/` 只有 `api-recon/playwright-cli/scopesentry`；`cmd/` 只有 `artex`、`artex-gateway`；无 `internal/integrations`；无 `integration_runs/integration_artifacts/integration_links`、`llm_routing_*` 表。
- 失败机制：这是功能空白而非隐蔽 bug。但要注意它会影响上面 P0-1~P0-4 的“先做谁”：在没有 runtime 接口和 Gateway token 的情况下直接引入 `cmd/strix-runner` 只会得到一个“外部 MCP server 可用、但 ARTEX 主控无法按 agent 可见性调度”的孤岛；建议按方案 §10 的顺序，先修工具平面/运行时入口，再落 runner/sidecar。

### P1-1 Docker API 版本固定，现代 Docker Engine 可能直接创建失败

- 证据：`internal/sandbox/docker_client.go:20` 常量 `/v1.43`；所有请求 `http://docker`+该常量（`:89`），无 `GET /version`/`/_ping` 协商；`server/sandbox_api.go:29-35` 启动时建 manager 若失败会**静默回退 local**（只打日志）。整合方案 §10 已明确“Docker 29 需 ≥1.44，先修版本协商”。
- 失败机制：Docker daemon 拒绝低于 `minimum-api-version` 的请求（或行为变化）→ `Ensure` 返回错误；启动时 `sandbox.New` 失败还会降级为本地模式，导致本应隔离的沙箱变成宿主进程执行（叠加 P1-2）。另外在 `ARTEX_DOCKER_HOST` 未配置时直连 `/var/run/docker.sock`，权限很高；`DockerProxyNeedsUpgrade`（`internal/sandbox/types.go:320-330`）只是提示，不强制。

### P1-2 沙箱默认可退化为 local；工具权限 Bypass；平台工具具备执行面

- 证据：
  - 默认本地：`internal/sandbox/types.go:98-156`（非 `docker` 即 local）；启动时明确打印并返回：`server/sandbox_api.go:61-63`；本地 Bash 直接 `exec.Command(shell, -c, command)`（`internal/toolguard/bash.go:68-81`），无 mount namespace/chroot/seccomp，运行在 ARTEX 进程用户的文件系统与 env 中（DB DSN、JWT 路径、data 目录都可读）。
  - 所有 agent 使用 `permission.ModeBypass`：`agent/worker.go:479`、`agent/planner.go:458`、`agent/chat.go:188`、`agent/mainagent.go:189`；只由 intercept rules 事后拦截。
  - Auto 默认绑定可创建 shell/HTTP 自定义工具与 MCP 的平台工具：`server/platform_tools.go:18-36`、`server/orchestration.go:686-697`；`create_custom_tool` 允许 `shell/command/script/http`（`:197-244`），`create_mcp` 可写入 stdio command（`:295-...`）。这些不在 `/mcp` 白名单（`server/mcp_server_tools.go:18-20`），但通过对话页的 Auto/自定义 Agent 可达。
- 失败机制：只要部署未显式设置 `ARTEX_SANDBOX_MODE=docker`（例如 `go run`、本地开发、某些容器编排），Agent 的 Bash 就是宿主 shell；一条由目标内容触发的 prompt injection 可读 `config.json`/环境变量/DB 并横向执行。即使在 Docker 模式，Auto 创建自定义 shell 工具/MCP 后下一次调用会在沙箱内执行，但其配置是持久化的平台级能力；`guard` 只按 intercept 规则检查，不一定覆盖所有新工具名。**这是部署安全与 prompt injection 的双重风险，建议纳入 P0 评审（当前按“纵深防御缺失”列 P1）。**

### P1-3 触发器路径与调度可靠性：仅自定义 agent、全局水位、无 runtime、无任务级上下文变量

- 证据：
  - `server/triggers.go:58-60`（builtin 拒绝）；`db/schema.sql:1033-1054`。
  - `server/scheduler.go:29-35`（全局 watermark keys）；`:154-184`（finding 水位跨所有任务，先遍历再写）；`:223-249`（timeout 水位）；`:252-281`（task_create）；`:286-326`（toolcall）；`:118-133`（step）。水位读写不在同一事务/无 advisory lock，且直接使用 `StartTriggeredRun` 的副作用（`server/conversations.go:746-770` 入队是内存队列）。
  - 触发器经 `StartTriggeredRun` → `runTriggeredRun` → `runConversationTurn` → `resolveChatAgent`（`server/conversations.go:964-...`、`:603-709`、`server/server.go:648-656`）。
  - 任务上下文只拼入消息文本：`server/conversations.go:868-888`（`taskContextHeader`）、`:884-888`；Chat 的模板变量仅 `DataDir/Now`（`agent/chat.go:91-99`），没有 `TaskID/TaskGoal/TaskScope/RunID`。
  - `on_task_create` 水位初始化在 scheduler 启动时（`server/scheduler.go:105-114`），所以不会补历史任务（符合设计，但 UI/文档需明确）。
- 失败机制：
  - 若 `runtime=claudecode` 只改 ChatAgent，不存在的 Planner/Worker 路径仍 native；trigger 走 ChatAgent 反而“看起来工作”，造成行为不一致。
  - 多实例部署时多个 Scheduler 同时读同一水位、各自触发同一 finding/all tasks → 重复会话；反之进程在 fire 与 SetSchedState 之间崩溃会重复；水位推进失败时也会丢失事件。
  - 一个触发器订阅所有任务的 finding（无 per-trigger company/task 过滤），若自定义 agent 绑定了跨任务读工具，会把其他企业任务的 finding 摘要送进该 Agent 会话，形成跨租户泄漏面。
  - 业务时间线已确认：on_task_create 只对新任务生效；触发器是异步、非硬保证（`docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md:543`）。客户若依赖“必须 100% 自动执行”，需要 Engine 代码规则而不是只配触发器。

### P1-4 `agent_visibility.mcp_tool_name` 未实现，单工具级 MCP 授权是假的

- 证据：`db/schema.sql:908-920` 定义 `mcp_tool_name` 并作为主键一部分；`db/config.go:1051-1065`（`AgentVisible` 只 SELECT resource_id，忽略 tool_name）、`:1089-1115`（写入时总是用空 tool_name）；`server/assembly.go:75-119`（遍历 server 后把所有返回 tool 全部 append，直接可见 server 的所有 tool 都 global）；`server/assembly.go:55-64`（skill 的 `mcps:` 只按 server 名 gating）；`server/server_mgmt.go` 的可见性 API 也无单工具参数。
- 失败机制：管理员以为给某 agent 只授权了某 MCP server 的单个只读工具，实际拿到该 server 的全部工具（包括删除/写操作，如果有）；整合方案的 Claude CLI `--allowedTools` 也会据此解析出超集。另外 skill `mcps:` 只解锁整 server 所有工具，与“按工具授权”的设计冲突。

### P1-5 findings 状态/来源/去重不适合 Strix 候选接入

- 证据：
  - `findings` 表无 `source/engine/source_ref` 列（`db/schema.sql:1181-1214` 只有 vulnclass/name/severity/summary/evidence/worker/asset_ids/status/report/remark/evidence_version/report_evidence_version）。
  - 状态无迁移约束：`server/server.go:2992-3022` 只做 `ValidFindingStatus` 白名单；`db/findings.go:941-946` 直接 UPDATE；复测可把状态改成 fixed（`db/finding_retests.go:245-249`）。
  - `AddFinding`/`RecordFindingTx` 每次 INSERT 新行，无自然键/唯一键（`db/findings.go:91-110`、`db/finding_traffic.go:385-387`）；`countQualifyingFindings` 按 `f.id` 计数（`db/task_no_result.go:30-40`），重复 finding 会被当作多个有效发现。
  - 重复去重靠 `finding_cases` / `search_finding_duplicates`（`server/finding_cases.go:274-...`）与人工合并，不是入库拒绝。
- 失败机制：Strix 一个扫描返回多个相同漏洞摘要；若直接 `report_finding` 落地，会生成多个 pending finding 并可能让 no-result 止损阈值被“假达标”绕过；同时无法区分“外部引擎候选”和“Worker 复现确认”，报告/统计口径混淆。方案要求“Strix 候选仍用 pending，但需 `integration_links/source` 关联”；当前无这两个字段/表。

### P1-6 Planner 没有自身墙钟预算，且代码未限制探测次数

- 证据：`agent/planner.go:422-424` 注释与实现“planner 无自身墙钟预算；有 deadline 时把 MaxDuration 夹逼到剩余”；`agent/planner.go:471-472`（MaxTurns 来自 DB，0 可无限、MaxDuration 仅任务 deadline）；没有 `SetRunTimeout`（对比 worker：`server/task_llm.go:593`、`agent/worker.go:141-143`、`:465-467`）。Prompts 允许开局 ≤3 次探测（`agent/planner.go:324-327`），但“≤3”只在提示词里，没有代码计数器。
- 失败机制：`timeout_seconds=0`（默认）时 Planner 可以跑一个无限步/长时间循环，且能直接打目标；所有规划轮共享任务状态，一旦模型在 plan 里“越权探测”或卡住，只能靠人工 pause/kill。消耗的 token 直接计入成本（当前无美元预算可兜底）。建议把 Planner 的 run timeout 也做成 `agents.run_seconds` 同样的配置（但需要确认不要与任务 deadline 混淆），并在代码层对 Planner 的探测工具（Bash/WebFetch）做次数或权限限制。

### P1-7 任务链故障转移语义窄 + pinned worker 不 failover

- 证据：`server/task_llm.go:113-123`（pinProfileID 独占，profile 缺/坏直接 error）；`:632-...`（workerForTaskSlot 按 profile 构建 worker）；`:86-88`（只有 `IsQuotaExhaustedMessage` 推进任务链）；`:287`、`:368`（仅 quota 场景调用 exhaust）；`server/engine.go:72-76`（worker model_error 额外重试 2 次、3s 退避；`retryableWorkerModelError` 明确排除 task router 错误）。`llm_profile_health` 的熔断只影响 provider 池（`llmpool/health.go`），不驱动任务链。
- 失败机制：401/403/5xx/网络/普通 429 不会推进任务级 profile 链；若没有启用全局 pool（`LLMPoolEnabled`），任务会停在原 profile 直到失败收场。pinned worker（`worker_pools` 配置）完全不读任务链，某档 profile 故障时整个 slot 反复 unavailable（`server/engine.go:178-189` 报告 slot 不可用），不会自动换档或回退。路由状态没有持久化，无法统计“连续失败次数”供升级决策。
- 注意：provider 级 pool 在 `server/llmpool.go:80-87` 构建时可实现同一链上的轮询/熔断；但整合方案明确要求 tier/routing policy 与任务链分离，这部分不能当作已有。

### P1-8 凭据与备份：LLM/第三方密钥明文在 PG，备份包含全部密钥

- 证据：`db/schema.sql:370`（`llm_profiles.api_key`）；`:1426-1431`（notification channels 的 `{...secret}` JSON）；`db/config.go:83-84`（读取 api_key 的列）；`db/backup.go:112-135`（COPY 所有表）；`server/system_backup.go:161-264`（打包 data 目录与 skills）；`server/auth.go:55-83`（JWT key 在可执行目录，0600）。
- 失败机制：任何拿到 DB 读权限、备份包或 data 目录读权限的人都能还原所有 LLM/通知密钥；备份只靠管理员 JWT 保护，没有口令加密/脱敏。目标架构要求所有引擎统一从 ARTEX LLM Profile 取密钥，集中后这个面会扩大（Claude CLI、Strix 都需要 key）。建议至少在备份层加密/过滤，并在产品层评估重新加密 `api_key`。

### P2-1 SQL 迁移不是版本化迁移，启动时整份执行

- 证据：`db/db.go:20-21`（`//go:embed schema.sql`）、`:46-57`（每次启动 `ExecContext(schemaSQL)`，遇死锁重试）、`:159-...`（启动加 advisory lock 后执行 DDL + seeding）；`db/schema.sql` 中大量 `ALTER TABLE ... ADD COLUMN IF NOT EXISTS`/`DO $$ ...`（如 `:53-113`、`:823-833`）与数据回填；`server/orchestration.go:686-731` 还有一批用 settings flag 控制的一次性 seed/migration（如 `:715-717`）。
- 失败机制：没有 `schema_version`/有序迁移文件，无法可靠知道当前版本或做升级/回滚；每次启动对新旧库都执行整份 DDL（包括约束 DROP/ADD、DO 块），在大表/并发流量下可能持有锁并阻塞业务；多实例启动虽有 advisory lock 串行化，但 migration 逻辑散落在 Go seed 中，升级失败/半途状态只能靠幂等补丁兜底。建议引入版本化 migration（先记录基线，schema.sql 作为 v0），或至少把 DDL 与启动 seed 分离并记录 applied version。

### P2-2 多实例/HA：Engine、worker、scheduler 全在进程内存，水位无锁

- 证据：`server/engine.go:94-160`（started/paused/deleting/execCtx/work/steer/plannerRound 全是 `sync.Map`）；`server/conversations.go:746-770`（triggerQ/active/busy 内存 map）；`server/scheduler.go` 对 `scheduler_state` 的读改写；`server/engine.go:244-267`（任务运行态上下文）；`server/server.go:60`（`mcpCreateMu` 进程内锁）。
- 失败机制：两个 ARTEX 进程会各自把同一任务启动 planner/worker、各自消费触发器、各自 claim 意图（DB 条件更新能保证同一 intent 只被一个 worker 拿，但 planner 会重复生成/重复 LLM 消耗）；任务运行时长/暂停状态/活动流/队列全不一致。当前部署语义是单实例；目标若要求 Strix/Cairn sidecar 但 ARTEX 仍单实例，可接受，但必须明确文档化，避免按系统d 单元水平扩容。

### P2-3 其他安全/运维细节

- `/mcp` 来源白名单为空时允许任何来源（`server/mcp_server_access.go:24-30`、`:172-178`），安全性完全依赖 token；`mcp_server_enabled` 默认 off 是好的（`db/api_tokens.go:17-19`），但开启后若 token 泄漏没有 IP 兜底。`/mcp` 不走 Basic Auth（设计如此，`server/server.go:1233-1239`）。
- MCP 客户端 `insecure=true` 会 `InsecureSkipVerify`（`mcphttp/client.go:104-107`、`:130-133`）；stdio MCP 直接 `exec.Command`（`server/mcpstdio.go:134-...`），仅靠管理员配置。Auto 能创建 MCP（见 P1-2）。
- JWT 仅 subject/exp，无撤销簿；`?token=` 可进访问日志/浏览器历史（`server/auth.go:106-115`）；7 天 TTL（`:22`、`:87-92`）。可接受但应在安全基线中说明。
- `selfupdate` 只有 release checksum SHA256，无签名校验（`selfupdate/stage.go:97-...`）；供应链风险依赖 GitHub release 账户安全。
- Skill 无版本/回滚（`server/server_mgmt.go` 直接写文件、`server/server.go:1150-1162`）；Skill 目录 `./skills` 挂载覆盖镜像内容（`docker-compose.yml` volumes），发行版升级可能不更新技能，与整合方案 §3.4 的“显式同步”要求尚有差距。

---

## 5. 对 ARTEX 应新增/修改的模块与接口建议

> 以现有代码风格（server 包内 `s.pg`/`s.m` 访问 PG；`db.DB` 方法；`agentcore.Options`；`actool.CoreTool`；`mcpTool` 白名单）给出可落点。

### 5.1 Runtime 抽象（P0）

1. 新增 `agent/runtime.go`（或 `agent/executor.go`）：
   ```go
   type Runtime string
   const (RuntimeNative Runtime = "native"; RuntimeClaudeCode Runtime = "claudecode")

   type RunRequest struct {
       AgentKey string; Runtime Runtime; TaskID, IntentID, ConversationID int64
       SessionID, Prompt, WorkDir string
       Tools []actool.CoreTool; Deferred []string; Unlock *actool.UnlockSet
       System []string; Boundary int
       LLM agent.Config // 渲染后的 Profile
       Budget Budget
   }
   type RunResult struct { Text, SessionID string; Usage llm.Usage; Error error; Reason string }
   type RuntimeAdapter interface {
       Plan(ctx, *RunRequest) (PlanResult, error)
       Work(ctx, *RunRequest) (WorkResult, error)
       Chat(ctx, *RunRequest) (RunResult, error)
   }
   ```
   现有 native 执行体保留原文件，新增薄 adapter（把 `RunRequest` 映射回 `agentcore.Options` / `Planner.Plan` / `Worker.Execute` / `ChatAgent.Chat`），避免重写已验证逻辑；Claude CLI adapter 放 `internal/integrations/claudecode`。
2. DB：在 `db/schema.sql:797-830` 的 agents 增加：
   ```sql
   ALTER TABLE agents ADD COLUMN IF NOT EXISTS runtime TEXT NOT NULL DEFAULT 'native';
   ALTER TABLE agents ADD COLUMN IF NOT EXISTS tool_policy JSONB NOT NULL DEFAULT '{}'::jsonb;
   ALTER TABLE agents ADD COLUMN IF NOT EXISTS runtime_fallback TEXT NOT NULL DEFAULT '';
   ```
   同步 `db/config.go` 的 `Agent`/`agentCols`/保存路径；`server/server_mgmt.go` 的 agent 更新接口白名单校验 runtime。
3. 改挂载点（最小改动集）：
   - `server/engine.go:151-153` 将 `resolve`/`workerResolve` 改为返回 `agent.RuntimeAdapter`（或 `*agent.Runner` 接口），而不是具体 `*agent.Planner/*agent.Worker`；`snapshotFor`/`workerLoop` 通过 adapter 调用。
   - `server/task_llm.go:575` `agentsForTask`：依据 `pg.GetAgentByKey("planner"/"worker").Runtime` 构造 native adapter 或 CLI adapter；`workerForTaskSlot` 同理（pinned worker 的 runtime 也要解析）。
   - `server/server.go:648-656` `resolveChatAgent`：返回 interface；`server/conversations.go:603-709` `runConversationTurn` 调用 adapter，而不是 `ca.Chat`。
   - 触发器自动经 conversations 路径，无需单独改，但要在 `server/scheduler.go`/`StartTriggeredRun` 的测试中确认 `runtime=claudecode` 真正进入 CLI。
   - **未实现的 runtime 必须在配置保存/启动时显式报错**；只有 `runtime_fallback=native` 时降级并写 activity（对应整合方案 §4.5）。
4. 增加 `TaskID/TaskGoal/TaskScope/RunID` 模板变量：`agent/prompt.go` 的 `PlannerVars/WorkerVars/MainVars` 与 `agent/chat.go:95-99` 的 `chatVars` 扩展；`server/conversations.go` 在触发/运行上下文中填充；Go 模板缺失字段会回退，因此先扩展变量和 docs。

### 5.2 统一 ToolResolver + per-run MCP Gateway（P0）

1. 新增 `server/tool_resolver.go`：
   ```go
   type ResolvedTool struct { Key, Source, Description string; Schema json.RawMessage; Async bool }
   func (s *Server) ResolveAgentTools(ctx context.Context, agentKey string, taskID int64, policy db.ToolPolicy) ([]ResolvedTool, error)
   ```
   内部复用现有顺序：base 工具（按角色）→ `tools` 表 `agents` 绑定且 enabled → `agent_visibility`（**按 server + mcp_tool_name 过滤**）→ `agent_skill_visibility` 的 `mcps:` 预暴露 → 应用 tool_policy/token scope。`agent.AugmentTools` 保持 native 直接使用，但相同“来源/过滤”逻辑抽成 `agent.VisibleTools` 并让两者调用同一逻辑，避免两套清单。
2. DB（`db/schema.sql:1683-1712` 后）：
   ```sql
   ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'api'; -- api|agent_run
   ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS agent_key TEXT;
   ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS task_id BIGINT;
   ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS run_id TEXT;
   ```
   修改 `db.APIToken`/`NormalizeAPITokenInput`/创建接口（`server/mcp_server.go:441-489`），`agent_run` token 由内部函数创建（短 TTL、不可经公开 API 创建/列举明文）。`mcpTaskVisible`（`server/mcp_server_tools.go:176-190`）增加 `if token.TaskID > 0 && t.ID != token.TaskID` 拒绝；`spawn_task` 的 `mcpCheckCompanyScope` 增加 agent_key 约束；审计 `MCPAuditEntry` 加 `AgentKey/RunID/TaskID`。
3. 扩展 `mcpTools()`（`server/mcp_server_tools.go:45-159`）：
   - 任务写：`add_task_intent`、`set_task_goals`、`steer_task_intent`（复用 `delegateToTask` + 现有 ToolSet 的 `addIntent`/set_goals 工具）；
   - 读证据：`get_finding`、`get_finding_traffic`、`get_task_worker_trace`、`list_assets`；
   - 运行回执：`get_run_receipt` / `get_strix_status`；
   - 技能：`list_skills`、`load_skill`（按可见性过滤，返回 SKILL.md 文本与 mcps 列表；`skill_usage` 记账）；
   - Strix：`strix_scan/status/cancel/pull/runs`（异步，见 5.5）。
4. 异步/超时：`server/mcp_server.go:33` 从单一常量改为 `mcpTool.Timeout` / `Async bool`；异步工具只创建 `integration_runs` 并返回 `run_id`，由 `get_run_receipt` 查询，避免 `2m` 超时斩断 Strix。
5. MCP 审计/来源：保留现有 `mcpOriginAllowed`/source allowlist；token 默认不要允许企业全量（`mcpLookupTask` 按 TaskID/agent 双重检查）。

### 5.3 价格、成本账本与预算（P0）

1. 价格字段：`db/schema.sql:363-480` 增加 `input_cost_per_mtok/output_cost_per_mtok/cached_input_cost_per_mtok`（或独立 `llm_prices` 表，支持 model 级覆盖）；同步 `db.LLMProfile`、`db/config.go` 读写、UI DTO、创建/更新 API、`validateTaskProfileIDs`。
2. 统一用量与成本：
   - 在 `server/server.go:providerForProfile` 的 `llmrec.Wrap(...)` 外层（约 `:733-737`）加一个 `costAwareProvider`，调用结束后按 `cfg` 价格和新 usage 写 `llm_usage` 新列 `cost_usd`、`engine`；或扩展 `llmrec` 捕获 usage 后由 server 落库。**不能只改 agent 层**：ChatAgent/Planner/Worker 共用 provider 缓存。
   - 为 Claude CLI/Strix 增加 `integration_runs.usage` 写入适配器，把 `llm_usage` 作为唯一账本（`db/llm_usage.go:69-80` 增加 engine/source 列）。
3. 预算 enforcement：
   - 新表/列：`tasks.budget_usd`、`tasks.daily_budget_usd`；或 `task_budget`/`budget_ledger`。在 `server/engine.go` 的 worker/planner 启动前与 `server/task_llm.go:current()` 每次 LLM 调用前检查：
     `SELECT COALESCE(sum(cost_usd),0) FROM llm_usage WHERE task_id=$1 AND ts >= day_start`。
   - 超限时调用现有 `Engine.Pause`/`StopTask` 路径，新增 `db.StopReasonBudget = "budget"`（参考 `db/task_no_result.go:10`），写 activity；`SetTaskStatusGuarded` 风格保证并发安全。
   - 单轮预算用 `RunRequest.Budget` 下发给 runtime adapter（native 可用 `max_turns`/new `max_budget_usd`；CLI 传 `--max-budget-usd`）。
4. 记账测试：在 `db` 层与 `server` 层加 `..._test.go`，覆盖“超预算停止、重试不重复计费、Strix usage 入账、pinned worker 也计入任务账本”。

### 5.4 路由策略/升档（P0/P1）

1. 按整合方案 §6.1 建表：`llm_routing_policies`、`llm_routing_state`；`tasks.routing_policy_id`、`task.budget` 相关列。
2. 新包/文件 `server/llm_routing.go`（或 `llmpool` 旁）：
   - 选档：`NextProfile(task, agentKey)` 先看 policy/tier，再按 `llm_profile_health` 过滤；同一档内仍走现有 profile 故障转移/熔断。
   - 状态更新：在 `task_llm.go` 的 streamHooks（`streamTaskLLM` 的 exhaust/transition 回调）与 `engine.go` 的 worker/planner 结束处记录 `failures`/`tier_index`；成功回调清零（`reset_on_success`）；关键路径用 policy 的 `critical_override`（依据 task 标签/失败次数/被点名）。
   - **关键点**：不要把 `task_llm_profiles` 改造成档位链（它已经是 quota failover chain，`db/task_context.go:462-544`）；tier 升级是另一层，升级后重置该档内 profile 链。
3. 对 pinned worker：要么让 `workerForTaskSlot` 的 runtime 也经 routing policy（`pinProfileID` 仅作“最低档/首选”），要么在配置文档/UI中显式标记“固定 profile 不参与路由”；不要保留当前无声的“不可 failover”状态。

### 5.5 Strix/Cairn/Claude CLI 接入（P1/P2，按方案分阶段）

1. Schema：加 `integration_runs`、`integration_artifacts`、`integration_links`、`tasks.integration_versions`（方案 §6.1）；`findings.source`/`source_ref`（或仅用 integration_links 关联，按方案“候选仍 pending”）。所有表幂等迁移。
2. `cmd/strix-runner`（新）：独立容器/服务，通过受限 Docker socket（只能用 artex-sbx-*/strix-* 标签）创建 strix-kali 容器；暴露内部 HTTP/SSE MCP，工具 `strix_scan/status/cancel/pull/runs`；固定镜像 digest、`STRIX_TELEMETRY=0`。ARTEX 侧只需在 `mcp_servers` 插入一条 `strix` http 记录（`db/schema.sql:864-907` 已支持 URL/env/header/发布确认）+ `agent_visibility`/skill。
3. `cmd/cairn-sidecar`（新）：把 Cairn 的 stdio MCP 包为内部 HTTP/SSE bridge；ARTEX 以 `mcp_servers` 的 http 行接入；过渡期只读，导入器（project→task、fact→exploration_nodes、asset→assets）幂等 + dry-run + counts 校验。**不要复用现有一 `docker-socket-proxy`**（方案风险点）；runner 与 sidecar 走内部网络服务名，不走宿主 loopback。
4. `internal/integrations/claudecode`（新）：`-p --output-format stream-json --mcp-config <per-run> --strict-mcp-config --allowedTools ... --max-budget-usd ... --resume/--json-schema`；只接受 `format=anthropic` 的 profile（`agent.Config.Provider()` 可校验，`agent/provider.go:270-284`），其余格式拒绝并提示走桥接；事件写 activity/`llm_usage`/conversation；超时/取消映射到现有 `cancelcause`；版本探测失败显式报错而非静默 native（除非 `runtime_fallback=native`）。
5. `internal/integrations/llmrender`（新）：`RenderForClaudeCLI(agent.Config) (env map, args)`、`RenderForStrix`；统一 key/base_url/model/proxy 与 usage 映射；价格从 5.3 的字段读取。
6. Strix 结果注入：SARIF/vulnerabilities 先用 `findings.status='pending'` + `integration_links` + `findings.source='strix'` 写入；Worker 复现后再走现有 `report_finding`/状态；coverage.json 写 coverage 记录（可放 `integration_artifacts` 或新 coverage 表）；run.json 成本写 `integration_runs.usage` + `llm_usage`。

### 5.6 授权范围执行（P0/P1，建议与 runtime 同批）

1. 新增 `server/scope_guard.go`：
   ```go
   func (s *Server) taskScopeAllows(taskID int64, host string) bool // 读 task_scope + company_scope 统一匹配
   ```
   复用 `db/task_scope.go` 的匹配谓词，实现域/子域/IP/CIDR/公司/ICP/keyword。
2. 扩展 `guard`：`guard.NewWithInterceptor(ic)` 当前在 `server/manager.go:1225` 每任务构造；增加可选 `SetScopeChecker(func(ctx, toolName, input) error)`，在 `preToolUse`（`guard/guard.go:57-123`）中对 `Bash`/`shell_open`/`shell_send`/`WebFetch`/`mcp__...` 抽取 host/URL（可复用 `internal/webfetch` 或新增 URL 解析），scope 外返回 `systemBlockMessage`。MCP 工具请求也应经过同一 checker（Gateway 侧和 native 侧共用），但避免误伤 meta 工具（记录/图操作）。
3. 代理层双保险：`traffic` 新增 `SetTaskScopeChecker`（对照现有 `SetTaskBlacklistChecker`，`server/sandbox_api.go:57-59`），在 `traffic/traffic.go` 的 `doRequest`/`rejectBlockedDestination` 处校验 host；`cmd/artex-gateway` 的 SSRFPolicies 同步扩展 scope 白名单（`server/gateway_api.go:54-117`）。
4. 先以“任务有 scope 时才强制、可配置 `scope_enforcement=off`”做灰度，避免旧任务无 scope 被全拦；但默认应为 on（或至少 UI 显式提示）。

### 5.7 触发器/调度可靠性

1. `db/scheduler_state` 水位改为事务内比较交换，或在 `Scheduler.step` 用 `pg_advisory_xact_lock(7337741011)` 包住“读取水位 → 分发 → 写水位”；多实例下互斥。`fireIntervals` 的 `TouchTriggerFire` 与 `StartTriggeredRun` 失败要可观测（当前 `StartTriggeredRun` 无返回值，入队失败静默）。
2. 触发器按 `agent` 的 company/task 范围过滤事件（新增 `agent_triggers.task_ids[]`/`company_ids[]` 或复用 agent 绑定的企业）；至少 `on_finding`/`on_tool_call` 在写入 `StartTriggeredRun` 前检查目标事件 task 是否在允许范围，避免跨租户摘要进入会话。
3. `agent/chat.go` 的 `chatVars` 与 `agent/prompt.go` 的 vars 增加 `TaskID/TaskGoal/TaskScope/RunID`；`runTriggeredRun` 将 `taskID/taskDesc/taskGoal` 从 `triggeredRun` 传入 `WithRunInfo`/上下文，而不只拼到消息字符串。
4. 对需要 100% 保证的动作（如首次自动扫描、必发提示），在 `Engine`/`Planner` 代码规则里做确定性调用，而不是依赖 trigger；文档已承认触发器异步，应同步到 UI 提示。

### 5.8 Docker 与沙箱

1. `internal/sandbox/docker_client.go:20`：`dockerAPIVersion` 改为 `dockerClient.apiVersion`，在 `newDockerClient` 时 `GET /version`（或使用 `/_ping` 响应头 `API-Version`）协商 `min(daemon, client)`；如果探测失败，启动时明确报错，不要静默回退 local（`server/sandbox_api.go:29-35` 目前会 fallback）。加版本协商单测（mock server 返回不同 API-Version）。
2. 安全默认：将 `ARTEX_SANDBOX_MODE=docker` 设为代码默认（或至少在“LLM 已启用且无 sandbox”时启动警告/要求确认）；为 local 模式的 Bash 增加明确告警/dry-run 检查。
3. 保留 `CapDrop ALL`、`no-new-privileges`、`PidsLimit`、`Memory`、`Tmpfs`；对 `AllowNetRaw` 默认改为 false（如非必须），或按任务类型开关；对 `DockerProxyNeedsUpgrade` 从“提示”升级为启动拒绝/显式配置要求。

### 5.9 SQL 迁移

- 新增 `db/migrations/`（按序号/时间戳的 `.sql`）与 `db/schema_migrations(version, applied_at, checksum)`；`db.Open` 先建 version 表，再按序应用未执行迁移，保留 `schema.sql` 作为新库初始化基线（或自动生成 v0）。把现有 `server/orchestration.go` 的 settings flag 迁移逐步迁入 SQL 版本，避免“启动时 Go 代码做 schema+seed”。
- 至少把 `agents.runtime/tool_policy`、`api_tokens` 新列、价格列、`integration_*` 放进独立迁移文件；升级失败可定位到具体版本。

### 5.10 其他建议落点

- findings：`db/schema.sql:1181` 增 `source TEXT NOT NULL DEFAULT 'artex'`, `source_ref TEXT`；`db.SetFindingStatusWithNotify`/`patchFinding` 增加迁移矩阵（例如 pending→in_progress/confirmed/false_positive；confirmed→fixed/resolved/risk_accepted；任意→duplicate 等，具体按产品定义）；`AddFinding` 对 `(task_id, source, source_ref)` 唯一约束（source_ref 空则不限）或增加 `finding_dedupe_key`。保留现有复测/案例行为。
- MCP client：`insecure` 仅允许管理员显式开启并写审计；为 `mcp_servers` 增加健康状态/最近错误（现在只有 `mcp_tools_cache`，无冷却/健康表）；`connectMCP` 失败时 Agent 工具解析要有可观测活动（现在只 log，`server/assembly.go:91-101`）。
- 安全：`api_tokens` 创建只在内部 `agent_run` 路径生成短 TTL；备份导出加“包含密钥”警告/口令加密；`llm_profiles.api_key` 若保留明文，至少 DB 连接强制 TLS/最小权限，并在备份说明中标注。
- 监控：为 `llm_usage` 增 `engine`/`source`、cost；为 `mcp_audit_log` 增 `agent_key/run_id/task_id`；为触发器增 `last_dispatch_error`/`last_run_id`，方便排障。

---

## 6. 不能直接信任的注释/文档与代码不一致处

1. **整合方案 §3.2“agent_visibility（MCP，可到单工具）”**：代码从未读取 `mcp_tool_name`；`AgentVisible` 只返回 `resource_id`（`db/config.go:1051-1065`），写入也只写空 tool_name（`:1089-1115`），`server/assembly.go:75-119` 展开 server 全部工具。**“单工具可见性”不可信。**
2. **整合方案 §3.2“Skill 上传/编辑/版本化”**：代码只有文件系统目录 + `skill_usage` 账本（`db/schema.sql:931-947`），没有 skill 版本表/历史；`server/server.go:1150-1162`、`server/server_mgmt.go` 直接读写文件。**“版本化”不可信。**
3. **整合方案 §3.3/§4.4 认为 `/mcp` 已有可扩展的 token 基础**：这点基本属实（scopes/company/audit 存在，`server/mcp_server.go`、`db/api_tokens.go`），但**不能信它已经具备任务级隔离**；`api_token_tasks` 只是配额计数（`db/schema.sql:1704-1712`、`db/api_tokens.go:282-310`），`mcpTaskVisible` 只看 company（`server/mcp_server_tools.go:176-190`）。
4. **`db/schema.sql:763` 把 `task_scope` 注释为“资产覆盖度的分母 + 授权边界”**，但代码中它只是覆盖度分母与提示词范围；`guard/guard.go:1-7` 明确 RoE 范围机制已被移除。**“授权边界”不可信。**
5. **`agent/tools.go:180` 注释称 `task_scope` 是“the task's range boundary（filter basis）”**：同样没有拦截执行；实际拦截只来自 intercept rules（`server/egress_blacklist.go:356-393`）。
6. **`cmd/artex/main.go:1` 注释仍写“dual SQLite graph stores”**，但实际图/任务/发现都在 PostgreSQL（`db/db.go:1-2`、`db/schema.sql`）；SQLite 仅剩流量索引/证据等（traffic 包）。
7. **默认值漂移**：`db/schema.sql:533` 的 `plan_heartbeat_seconds DEFAULT 300`，但代码下限/默认均为 600（`db/tasks.go:98-100`、`server/engine.go:871-873`、`server/server.go` 的 DTO 注释）；`db/config.go:487` 的 `COALESCE(run_seconds,600)` 与 schema default 1200、`server/server.go:404` 的 1200 fallback 也漂移。旧库/手写测试数据会因此行为不同。
8. **整合方案 §4.5 将 `server/engine.go:889/1016/1100` 等行号写死**。审计时这些行号确实对应当前 loop（`plannerLoop` 889、`workerLoop` 1016、`runIntent` 1100），但这类文档行号会随重构漂移；同时方案列出的 P0 项目（runtime、task/run token、价格、integration 表）在代码里完全不存在。应把方案当 TODO 清单，而不是现状说明。
9. **`server/orchestration.go` 的 seed/migration 一次性 flag** 伪装成“幂等 seed”，但若升级时 flag 已存在、旧数据仍不符合预期，不会重跑；反之，schema.sql 每启动执行，靠 `DO $$` 判断列存在，维护者容易误以为所有迁移都被版本化。代码实际是“DDL 在 schema.sql，数据迁移在 Go”的混合体，不能按迁移框架理解。
10. **CHANGELOG/注释中的行为**（例如 “worker 默认工具含 Bash”等）与具体 agent 的 Tools/绑定不完全对应（worker 明确去掉 MultiEdit/Glob/Grep，`agent/worker.go` 的 `defaultToolsExcept`；而 planner 有全部默认工具，`agent/planner.go:381`）。使用文档时以代码为准。
11. **`docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md` §3.3 说已有 11 个 `/mcp` 工具**：这条与代码一致（`server/mcp_server_tools.go:45-159`），但这也说明它只是“已有 11 个”，不是 Gateway；引用该文档时不要把 §4.4 的目标工具当作已有。
12. **`internal/toolguard`/`sandbox` 注释强调隔离与资源限制**，但 `ARTEX_SANDBOX_MODE` 在代码里默认 `local`（`internal/sandbox/types.go:98-104`）；只有 compose 文件把它设为 docker。不能把“存在 sandbox 包”理解成“默认已隔离”。

---

## 7. 建议的执行顺序（与整合方案阶段对齐）

- **第 0 步（先决）**：版本化迁移 + Docker API 协商 + 默认沙箱/Scope 决策；否则后续任何新增表/配置都无法安全演进。
- **第 1 步（P0 工具平面）**：`agents.runtime/tool_policy` + `agent.RuntimeAdapter` + 四条入口（Engine Planner/Worker、ChatAgent、触发器）+ `ResolveAgentTools`；同时把 `/mcp` 扩成按 token 的 Gateway（task/run token、新增工具、异步 receipt）。
- **第 2 步（P0 成本与路由）**：价格字段 + 成本账本 + 预算 stop + `llm_routing_policies/state`；先用现有 provider failover 做档内高可用，再叠加跨档升/回。
- **第 3 步（P0/P1 安全）**：授权 scope 强制（guard + traffic + gateway 三重）；清理 Auto/平台工具的 prompt injection 风险（限制/审批/explicit allow）；per-tool MCP 可见性（要么实现，要么删掉文档承诺并改 UI 为 server 级）。
- **第 4 步（P1 集成）**：Strix runner + `mcp_servers` 注册 + skill + artifact/candidate/coverage/link 表；Cairn sidecar + 导入器 + 只读兼容。
- **第 5 步（P2 收敛）**：多实例/HA 选型（若需要，加 PG 分布式锁/leader election；否则文档化单实例）、Skill 版本化或明确单版本策略、备份加密、自更新签名、清理上述注释/默认值不一致。

---

### 附：本报告引用的主要“证据锚点”速查

| 主题 | 主要锚点 |
|---|---|
| 任务/图/资产 | `db/schema.sql:40-103`、`:153-260`、`:506-596`、`:679-794`；`db/exploration.go:1173-1181` |
| Agent 入口 | `agent/planner.go:361`、`agent/worker.go:353-365`、`agent/mainagent.go:119`、`agent/chat.go:110`；`server/engine.go:889/1016/1100` |
| Runtime 缺位 | `db/schema.sql:797-830`；`server/engine.go:151-153`；`agent/*.go` 中四处 `agentcore.Options`（planner:451/worker:472/chat:181/mainagent:182）；`server/conversations.go:603/964` |
| 触发器 | `db/schema.sql:1033-1054`；`server/triggers.go`；`server/scheduler.go:118-326`；`server/conversations.go:603-890` |
| LLM | `db/schema.sql:363-493`、`:727-746`；`server/task_llm.go:112-237`；`server/llmpool.go`；`llmpool/pool.go:82-161`；`db/task_context.go:462-544`；`db/llm_usage.go:15-49` |
| MCP | `db/schema.sql:864-920`、`:1683-1724`；`server/mcp_server.go`；`server/mcp_server_tools.go:45-159`；`mcphttp/client.go`；`server/mcpstdio.go:134-...` |
| Skill | `agent/assembly.go:43-80`；`server/assembly.go:34-157`；`agent/deferred.go:18-50`；`db/schema.sql:908-947` |
| 沙箱/流量 | `internal/sandbox/manager.go:680-831`；`internal/sandbox/docker_client.go:20/89`；`internal/toolguard/bash.go:59-81`；`traffic/traffic.go:735/1083/1335`；`evidence/store.go:182-...` |
| findings/证据/报告 | `db/schema.sql:1181-1281`、`:1504-1640`；`db/finding_traffic.go:342-408`；`evidence/store.go:182-...`；`server/finding_retests.go`、`server/finding_cases.go`、`report/` |
| 认证/备份/更新 | `server/auth.go`；`server/basic_auth.go`；`server/system_backup.go`；`db/backup.go:112-152`；`selfupdate/stage.go` |
| 文档不实 | `guard/guard.go:1-7`；`db/config.go:1051-1115`；`db/schema.sql:763`；`cmd/artex/main.go:1`；`db/schema.sql:533` vs `db/tasks.go:98-100` |
