# ARTEX 静态审计报告（前端覆盖 / 部署运维 / 集成 / 文档）

- 审计对象：`/Users/mac/Desktop/ACS/ruoji6/ARTEX`（重点 `web/`、`docker-compose.yml`、`Dockerfile*`、`install.sh`、`update.sh`、`start.sh`、`scripts/`、`docs/`）及 `/Users/mac/Desktop/ACS/docs/` 旧架构/运维文档。
- 审计方式：**纯静态阅读**，未启动任何服务、未访问任何目标、未修改业务代码、未验证任何凭据是否有效。
- 基线：ARTEX 工作副本 git HEAD `c556195`（v0.3.39 之后）；ACS 工作区含未提交改动（`docs/systemd/*.service` 等），本文按工作区现状记录。
- 约定：除特别注明外，文中路径均相对 `/Users/mac/Desktop/ACS/ruoji6/ARTEX`；`ACS/docs/...` 指 `/Users/mac/Desktop/ACS/docs/...`。
- 新架构依据：`docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md`（642 行，2026-12-15 v5，下称“整合方案”）。该文件当前被 `.gitignore:30` 的 `/docs/` 忽略，尚未纳入版本控制。

---

## 0. 结论速览

1. 现有 ARTEX 业务前端**成熟且覆盖完整**（32 个 `page.tsx`、107 个组件；任务详情 13 个 tab），任务/资产/发现/流量/Agent/MCP/Skill/LLM/调度/沙箱/代理/设置均有可用页面；但整合方案要求的 `runtime`、integration runs、MCP Gateway `agent_run` token、技能同步、runner/sidecar 健康、路由策略/预算、旧控制面运维入口**基本全缺**。
2. Agent 管理已覆盖 prompt（版本/变量/预览/重置/wrapup）、工具、MCP、Skill、触发器、LLM 绑定；**缺 `agents.runtime`、`tool_policy`、CLI 版本/能力探测**；MCP 可见性目前只能到 server 粒度，schema 里的 per-tool 可见性未暴露到 API/UI（`server/server_mgmt.go:732-761`）。
3. 当前 Compose 只有 `postgres` / `docker-socket-proxy` / `artex` / `artex-gateway` 四个服务，**不存在** `strix-runner`、`cairn-sidecar` 或相关 Dockerfile/卷/网络；ARTEX 代码里也检索不到 `strix`/`cairn`/`claudecode`/`integration_run` 业务实现（仅整合方案与旧仓库有）。
4. `docker.sock` 通过受限代理收敛（仅允许 `artex-sbx-*`、只允许 sandbox 网络、**不能拉镜像**，`internal/dockerproxy/proxy.go:37-43,199-250`）；runner 需独立 Docker 代理与独立网络/白名单。另 Docker client 固定 `/v1.43`（`internal/sandbox/docker_client.go:20`），Docker 29 需要 ≥1.44，必须先做 API 版本协商（整合方案已列为风险，`:601`）。
5. 8787/8788 均发布在所有接口（`docker-compose.yml:103-105`）；8788 是抓包用 MITM 代理，无认证，SSRF guard 只拦 loopback/metadata/自管端口（`traffic/ssrf_guard.go:13-90`），即使不能回连本机，也可被外部当出站代理使用。Docker 下 `CMD` 用 `-proxy :8788` 覆盖了默认 loopback 监听（`Dockerfile:34` vs `cmd/artex/main.go:65`）。
6. 升级/回滚/备份链路已相当完整：`update.sh` 升级前快照（镜像精确 ID、`.env`、compose、可选 pg_dump）并可健康失败自动回滚（`update.sh:175-229`、`scripts/deploy-lib.sh:695-793,1288-1322`）；UI 备份包含 PostgreSQL 全表 + 数据目录 + skills，恢复在重启前原子替换（`server/system_backup.go:20-32`、`README.md:200-209`）。缺口：`jwt.key` 在 Docker 中未持久化（`config/config.go:43-54`、`cmd/artex/main.go:132` + Compose 仅挂 `./data`、`./skills`），卷重建后会话失效；侧车/runner 数据尚未纳入备份；数据库回滚是非默认的手工选项。
7. CI 严重不完整：`release.yml` 只做前端构建、交叉编译与 **control-plane 镜像启动冒烟**；259 个 Go `_test.go`、17 个前端测试文件（`test:i18n` 仅列 7 个）和 953 行 `scripts/deploy_test.sh` 均未在 CI 执行；无 `go vet`/lint/shellcheck/镜像扫描，基础镜像与 Actions 都按 tag 未按 digest 固定。README 的 `go test ./...` 在 `HTTP_USER_AGENT.md:84-90` 中记录了已知不绿条目。
8. 文档冲突明确：`ACS/docs/ADR-001-artex-not-integrated.md` 仍写“**不整合 ARTEX 代码**”，与整合方案第一决策“ARTEX 是唯一宿主/唯一控制面”直接冲突；根 `README.md`、`CLAUDE.md`、`ACS/docs/REMOTE-PROTOCOL.md`、`ACS/docs/SERVER.md`、`ACS/docs/systemd/*`、`ACS/docs/launchd/*` 描述的都是已决定拆除的 Mac↔服务器 Claude CLI 控制链路。另 `docs/漏洞流量证据.md:5` 写“Agent 自动绑定流量默认关闭”，而代码默认 `true`（`server/manager.go:381`）。

---

## 1. 前端页面 / 功能清单与成熟度

技术形态：Next.js 静态导出（`web/next.config.mjs:4-27`，`output: "export"`）内嵌进 Go 单二进制（`Dockerfile:22-34`），静态 SPA 调 `/api`。导航定义在 `web/src/navigation/sidebar/sidebar-items.ts:67-105`，共“功能”12 项、“系统”13 项目录入口。

成熟度定义：**A** = 页面/交互完整且后端支撑齐全，现有功能可日常使用；**B** = 页面完整但缺少新架构所需字段/能力；**C** = 缺失或仅有占位。

| 模块 | 路径/证据 | 主要功能 | 成熟度 |
|---|---|---|---|
| 仪表盘 | `web/src/app/(main)/dashboard/page.tsx`（1407 行，`:197-203,350-365`）；`_components/environment-lifecycle-row.tsx` | 任务/漏洞/流量/资产统计、Agent/MCP/Skill 数量、CPU/内存/磁盘（`/api/system/metrics`）、token 使用图、沙箱状态、环境生命周期趋势（7/14/30 天） | A |
| 对话 | `web/src/app/(main)/chat/page.tsx`（1700 行，`:116-133,394-460`）；`chat/_components/session-sandbox-control.tsx` | 按 Agent 分组的会话列表、流式对话、附件、pin、任务引用/交接、旁路问题（`/btw`、`useSideQuestions`）、审批执行焦点、会话级沙箱控制、LLM 配置选择 | A（缺 `runtime` 展示） |
| 任务列表/创建 | `web/src/app/(main)/function/tasks/page.tsx`（4173 行；`:3564-3670,3751-3766,4047-4132`） | 任务创建/编辑、分类、企业范围、任务模板、示例、worker 数、任务超时、无结果止损、拦截规则、代理路由、LLM 故障转移链、拖拽排序、置顶、批量暂停/恢复/删除、归档 | A（缺 integration/预算） |
| 任务详情 | `web/src/app/(main)/function/tasks/detail/page.tsx:56-70` + `_tabs/*` | 13 个 tab：sessions / overview / graph / broadcast / findings / intelligence / retests / traffic / files / assets / coverage / intercept / report；会话、图、覆盖率、文件、报告、沙箱控制、LLM 链、代理路由 | A（缺外部引擎 run tab） |
| 计划任务 | `web/src/app/(main)/function/schedules/page.tsx`（1028 行）；`_components/schedule-calendar-workspace.tsx` | 一次性/每周任务、时间窗、暂停/恢复/立即执行、日历与泳道视图、模板/代理路由、历史 | A |
| 发现/案例 | `web/src/app/(main)/function/findings/page.tsx`（1588 行；`:79-81,284-289`）；`case/page.tsx`；`detail/page.tsx`；组件 `finding-case-list.tsx`、`finding-retest-*.tsx`、`finding-traffic-panel.tsx`、`finding-reproduction-panel.tsx` | 4 种视图（cases/flat/grouped/asset）、等级/状态/日期过滤、排序、复测（单条/批量）、案例审核面板、导出（`md-single/md-zip/csv/json`）、详情页证据/报告生成/流量关联/血缘 | A（缺 source/引擎来源） |
| 资产 | `web/src/app/(main)/function/assets/page.tsx`（1404 行，`:104,150-154`）；`components/asset-dsl-search.tsx`、`scope-text-editor.tsx` | 企业/域名/子域/IP/服务/站点/端点等 tab、企业范围规则、DSL 搜索、分页/删除、资产智能面板、任务关联 | A |
| 资产同步 | `web/src/app/(main)/function/sync/page.tsx`（525 行） | ScopeSentry MCP 的项目/任务维度同步；状态/可达性/工具检测；资产类型勾选 | A |
| 流量 | `web/src/app/(main)/function/traffic/page.tsx` → `components/traffic-history.tsx`（`:192,212+`） | 流量列表/分页、host/method/状态类/路径/响应体等高级过滤、请求响应体查看、批量删除、Gateway 错误流量开关、关联漏洞 | A |
| 请求重发 | `web/src/app/(main)/function/repeater/page.tsx` → `components/repeater/*` | 类 Burp Repeater 的请求编辑、历史、导航、响应查看 | A |
| 工具执行 | `web/src/app/(main)/function/commands/page.tsx`（401 行） | 命令/工具执行记录、按工具统计、详情抽屉 | A |
| LLM 录制 | `web/src/app/(main)/function/llm-records/page.tsx`（609 行） | 模型请求/响应记录、筛选、详情、删除 | A |
| 工作空间 | `web/src/app/(main)/function/workspace/page.tsx`（395 行） | 数据目录文件浏览器/上传/下载/新建/编辑/删除 | A |
| Agent 管理 | `web/src/app/(main)/system/agents/page.tsx`（286 行）；`components/agent-editor.tsx:315-323,330-356,831-834,894+`；`web/src/lib/types.ts:1267-1284` | 内置/自定义 Agent 卡片、创建/删除、prompt 版本/变量/预览/重置、wrapup、MCP 可见性、Skill 可见性、工具绑定、LLM 绑定、max_turns/run_seconds/web_search/interactive_shell、自定义 Agent 触发器（interval/on_finding/on_goal_met/on_task_timeout/on_tool_call/on_task_create）与串并行合并策略 | B |
| MCP 客户端管理 | `web/src/app/(main)/system/mcp/page.tsx`（478 行，`:21-38,142-189`） | stdio/http/sse 三种 transport 的 CRUD、env、`insecure`、工具发现/刷新、按 Agent 的 server 级可见性 | B |
| MCP 服务端令牌 | `system/settings/_components/mcp-server-card.tsx`（596 行，`:250-460`） | 开关、`/mcp` 端点、来源白名单/可信代理、令牌创建/吊销/删除、scope、企业范围、限额、有效期、调用审计 | A（缺 agent_run/task 级） |
| Skill | `web/src/app/(main)/system/skills/page.tsx`（1336 行，`:346-416,595-624`）；`types.ts:1345-1360` | 目录/文件树编辑、新建、zip 上传（可覆盖）、SKILL.md 编辑、frontmatter `mcps` 绑定、Agent 可见性、调用统计、缺失 skill 统计 | B |
| 工具 | `web/src/app/(main)/system/tools/page.tsx`（984 行） | 内置工具目录、自定义工具（shell/command/script/http 等 kind）、参数描述/默认值编辑、测试、启停、Agent 绑定、deferred 标记、调用次数 | A |
| 通知推送 | `web/src/app/(main)/system/notify/page.tsx`（610 行） | 渠道 CRUD（webhook/email 等）、过滤条件（等级/关键词/任务/企业）、投递记录、统计 | A |
| 拦截规则/审批 | `system/intercept/page.tsx`（1150 行）、`intercept/assets/page.tsx`、`intercept/approvals/page.tsx`；`components/approval-records.tsx` | 规则 CRUD（tool_name/tool_input 匹配、动作）、LLM 裁判配置与用量、按工具/Agent 作用域、资产级拦截、审批记录 | A |
| 沙箱 | `web/src/app/(main)/system/sandbox/page.tsx`（1141 行，`:144,244-335`） | 沙箱容器列表/启动/停止/重建/移除/清理、资源设置、状态/日志 | A（缺 runner/sidecar） |
| 代理与出口 | `web/src/app/(main)/system/proxy/page.tsx`（1246 行） | 全局代理、代理池/健康、探测、出口 IP、容器路由、DNS/UDP 策略、egress 黑名单 | A |
| LLM | `web/src/app/(main)/system/llm/page.tsx`（1021 行） | Profile CRUD、格式（openai/anthropic/openai-responses/gemini/jev）、base_url/key/代理、限速、上下文、thinking/reasoning、重试、优先级/排除、默认配置、故障转移链与健康、模型列表/连接测试 | B（缺价格/路由策略） |
| 日志 | `web/src/app/(main)/system/logs/page.tsx`（274 行） | 服务端日志 SSE 流、历史、级别/关键词 | A |
| 系统配置 | `web/src/app/(main)/system/settings/page.tsx`（591 行，`:36-46,233-257`） | 6 类设置（maintenance/security/runtime/traffic/agent/preferences）：更新、备份恢复、Basic Auth、MCP 服务端、沙箱、Python/WebSearch/workers、Agent 行为、流量安全等 | A |
| 登录/初始化 | `web/src/app/(auth)/login/page.tsx`、`setup/page.tsx` | 管理员密码初始化、登录、改密 | A |
| 集成运行（新） | 无 | 无 integration runs / artifacts / links 页面 | C |
| 侧车/runner 健康（新） | 无 | 无 | C |

### 1.1 任务：最成熟的一块

- 列表/创建覆盖完整：`tasks/page.tsx:3564-3670` 构造创建请求（worker 数、任务超时、无结果止损、企业/分类/代理/拦截规则等），`:4047-4132` 是对应 UI；`:3751-3766` 用模板回填创建表单。
- 详情页 13 个 tab（`tasks/detail/page.tsx:56-70`）已经覆盖会话、探索图、广播（人工干预/消息）、发现、智能、复测、流量、文件、资产、覆盖率、拦截、报告；组件尺寸也反映出较深实现（如 `sessions-tab.tsx` 2267 行、`coverage-graph-tab.tsx` 1348 行、`overview-tab.tsx` 1354 行）。
- 任务模型有 `timeout_seconds`、`no_result_*`、`worker_count`、LLM 故障转移链（`db/schema.sql:506-560`）；**没有**美元预算、routing tier、integration 版本字段（整合方案 §6.1 要求新增）。

### 1.2 资产/图

- 资产页支持企业→各类资产 tab、DSL 搜索、企业范围规则（`assets/page.tsx:104,150-154,289-331`）。
- 探索图相关：任务详情 `graph` / `coverage` tab；`components/exploration-graph.tsx`、`coverage-graph-lifecycle` 等；`components/intelligence-panel.tsx` 与任务 `intelligence` tab。
- 缺少把 Strix run 的 coverage/SARIF 关联到图/发现的 `integration_links` 概念。

### 1.3 Agent 管理（prompt / 工具 / MCP / Skill / 触发器 / LLM 绑定）

逐项对照（`components/agent-editor.tsx`）：

| 能力 | 证据 | 说明 |
|---|---|---|
| prompt | `:315-323,430-622`，`:151-170` | 版本列表、diff、预览、保存（版本递增）、重置 |
| prompt 变量 | `:430-483`；`types.ts:1294` | `exploration/runtime/distilled` 来源变量；**无新架构要求的 `TaskID/TaskGoal/TaskScope/RunID` 内置变量** |
| wrapup | `:317-318,629-754` | 收尾 prompt、task-timeout wrapup |
| 工具 | `:321,787-828` | 绑定内置/自定义工具 |
| MCP | `:319,757-769` | 只能勾选整个 MCP server；**没有 per-tool 可见性** |
| Skill | `:320,772-784` | 勾选 skill 名 |
| 触发器 | `:321-322,831-834,894+` | 仅自定义 Agent 可用；6 类触发条件；串行/并行与合并模式 |
| LLM 绑定 | `:309-356` | 所有 Agent 均可绑定 LLM Profile；另有任务/会话级覆盖（`TaskLLMControl` 等） |
| 运行参数 | `:303-310,361+` | max_turns、run_seconds、web_search、interactive_shell |
| runtime / tool_policy | **无** | schema 无字段（`db/schema.sql:797-833`），类型无字段（`types.ts:1267-1284`），前端无控件 |

补充：schema 的 `agent_visibility` 支持 `mcp_tool_name` 单工具粒度（`db/schema.sql:908-917`），但设置可见性 API 只接受 server id 列表（`server/server_mgmt.go:732-761`），前端也只按 server 勾选；整合方案要求 Gateway 按 Agent 可见性/工具策略过滤，这一粒度目前无法通过 UI/API 管理。

### 1.4 技能

- 能力：目录/文件树、创建 skill、zip 上传（冲突可覆盖）、编辑任意 skill 文件、`mcps:` 门控、Agent 可见性、调用统计与“缺失 skill”统计（API：`server/server.go:1150-1162`；前端：`system/skills/page.tsx:394-416,595-624`）。
- 缺口：`SkillItem` 没有 `version`/来源/哈希字段（`types.ts:1345-1360`）；没有“内置技能更新/与宿主目录同步/冲突提示”。运行时 skill 目录来自 Compose 宿主机 `./skills:/app/skills` 覆盖镜像内置（`docker-compose.yml:106-112`，`Dockerfile:29`），因此**升级镜像不会更新技能**，也没有显式同步；整合方案 §2/§6 已把该问题列为必须补的同步/版本策略。
- 当前仓库内置技能只有 `skills/playwright-cli`、`skills/api-recon`、`skills/scopesentry` 三个，**不存在** `cairn-10-layer`、`strix-pentest`、`cairn-compat`、`strix-kali-ad` 等旧仓库方法论技能（ARTEX `skills/` 列表；旧技能在 ACS `skills/`）。

### 1.5 MCP 管理

- 客户端（Agent→外部 MCP）：`system/mcp/page.tsx` 支持 stdio/http/sse CRUD、env、`insecure`、工具发现/刷新、按 Agent 的 server 级可见性；后端在新增时自动发现工具（`server/server_mgmt.go:891-918`）。
- 没有健康状态/最近错误/延迟展示：发现失败只写日志（`server/server_mgmt.go:910-916`），页面只显示工具数量（`system/mcp/page.tsx:409-419`）。`grep` 未发现 `strix`/`cairn` transport 相关实现。
- 服务端（ARTEX 对外 `/mcp`）：令牌/scope/企业范围/限额/到期/吊销/审计/来源白名单齐全（`server/mcp_server.go:243-320,416-538`；`db/schema.sql:1683-1711`；前端 `mcp-server-card.tsx`）。但只有 11 个工具（`server/mcp_server_tools.go:35-186`；`server/mcp_server_test.go:402` 断言 11 个），没有 asset/intent/goal/steer/receipts/strix/skills 类工具，也没有 `agent_run`/task 绑定。

### 1.6 对话

- 已有按 Agent 分组会话、流式活动、附件、pin、审批、任务引用、侧问题、会话沙箱控制、LLM 选择（`chat/page.tsx:116-133,394-460`）。对话运行入口仍直接解析为 `ChatAgent`（`server/conversations.go:678`；触发器 `runTriggeredRun`，`server/conversations.go:964`），没有 runtime 分支。

### 1.7 发现 / 案例 / 报告

- 发现列表支持 4 视图、过滤/排序/导出、复测、案例审核（`findings/page.tsx:79-81,284-289`）。
- 报告：任务详情 `report-tab.tsx` 只读展示 `/report` 返回的 Markdown 并可复制；发现详情有“生成报告”按钮（`findings/detail/page.tsx:154-169,348-364`），报告由报告 Agent 异步写入。
- 缺 findings 来源（ArTeX/Strix/导入）字段（`db/schema.sql:1181-1200` 无 source；整合方案 §6.1 建议可选新增），也无外部 run 与 finding/coverage 的关联展示。

### 1.8 流量 / 重放 / 代理

- 流量查看、高级过滤、删除、与漏洞关联、请求重放（`traffic-history.tsx`、`repeater/*`）完整。
- 代理/出口页（proxy pool、健康探测、出口 IP、容器路由、DNS/UDP 策略、egress 黑名单）完整；这些把目标流量通过 ARTEX 代理收口的能力，与新架构“证据链/出口控制”契合。
- 命中 `/mcp` 的工具列表（`server/mcp_server_tools.go:35-186`）中没有流量/资产写入等工具，Claude CLI/侧车如需访问这些能力必须经未来 Gateway 扩展。

### 1.9 设置/系统

- 已覆盖：更新（Docker 下只生成宿主机升级命令供复制，不执行任意命令，`web/src/lib/host-upgrade-command.ts:92-112`、`update-card.tsx:447-543`）、备份与恢复、Basic Auth、MCP 服务端（含令牌/审计）、沙箱、Python/WebSearch/worker 池、Agent 行为开关、流量与安全（`settings/page.tsx:36-46,233-257`）。
- 缺少：集成/侧车管理、版本 lock、runner/sidecar 日志与健康、旧数据导入/迁移入口、旧控制面状态/停用向导。当前“runtime”设置分类指的是 Python/worker 运行环境（`settings/page.tsx:36-46`），与即将引入的 `agents.runtime` 语义冲突，命名需调整。

### 1.10 调度

- ARTEX 自带两类调度：任务日历计划（`function/schedules`，支持 once/weekly、时间窗、run-now）和 Agent 触发器（自定义 Agent，6 种事件/定时条件，串并行合并策略，`agent-editor.tsx:894+`；后端 `server/triggers.go` 等）。
- 触发器仅自定义 Agent、`on_task_create` 不补历史任务（整合方案 §9 也明确），因此“10 层拆解/首轮铺 intent”等确定性动作需要在 Engine/Planner 或技能中补，不能只靠触发器。当前触发器执行仍固定走原生 ChatAgent，runtime 接入时必须改造该链路（整合方案 §4.5 已列）。

---

## 2. 前端相对新架构的缺口

整合方案对应章节：runtime §3.2/§4.5/§6；integration runs §5.2/§6.1；Gateway token §4.4/§6.1；技能同步 §3.4/§8；健康/降级 §4.7/§5.4；路由/预算 §3.1/§8B；旧链路拆除 §8A。

| # | 能力 | 当前现状（路径/行） | 新架构要求 | 需要补的前端/后端 |
|---|---|---|---|---|
| 1 | Agent runtime | `db/schema.sql:797-833` 无 `runtime`/`tool_policy`；`types.ts:1267-1284` 无对应字段；`agent-editor.tsx:315-323` 无 runtime 控件；服务端仅在 `plannerLoop/workerLoop/runIntent/runConversationTurn/runTriggeredRun` 固定原生路径（`server/engine.go:889,1016,1100`；`server/conversations.go:603,964`） | `agents.runtime=native|claudecode` 覆盖 4 条入口；`tool_policy`；不支持时显式失败/可选降级；CLI 版本探测与 Anthropic profile 校验 | 表单/类型/校验、Agent 列表徽标、任务/会话 runtime/engine 显示、CLI 探测与设置页、4 条执行路径改造、迁移与失败审计 |
| 2 | integration runs / artifacts / links | 全库无 `integration_runs/artifacts/links` 表（`db/schema.sql` 无；`grep -r integration_run` 无业务命中）；无页面/API；无 `findings.source` | 新表 `integration_runs/artifacts/links`（整合方案 §6.1）；Strix/Claude CLI/Cairn 运行可追溯，产物按 sha256/schema 存档、可重放 | 表/迁移、运行列表/详情页、任务详情外部扫描 tab、SARIF/coverage/run.json 导入视图、取消/重试/复用、成本 usage、与 finding 的候选/覆盖链接 |
| 3 | MCP Gateway token / agent_run / task scope | `api_tokens` 只有 `name/scopes/company_ids/limits/expires`（`db/schema.sql:1683-1701`），无 `kind/agent_key/task_id/run_id`；`/mcp` 只有 11 个工具（`server/mcp_server_tools.go:35-186`）；令牌仅按 scope+企业过滤（`server/mcp_server_tools.go:203-230`）；MCP 源白名单默认空=不限制（README `:424-427`） | `agent_run` 短时 token、按 agent/task 绑定、不可扩权；Gateway 按 Agent 可见性/工具策略动态解析；技能 `list_skills/load_skill`；token 级 task 隔离 | token 字段/校验/审计（内部 mint 不对公网暴露）、Gateway 工具解析层、`/mcp` 工具扩展（资产/intent/goal/steer/receipts/strix/probe）、per-tool 可见性 UI、agent_run 运行态展示（仅元数据） |
| 4 | 技能同步 | 宿主 `./skills` 覆盖镜像内置（`docker-compose.yml:106-112`、`Dockerfile:29`）；无版本/来源/哈希（`types.ts:1345-1360`）；无同步 API/脚本；当前镜像/仓库无新模式技能 | 技能随发布显式同步、版本/冲突策略、旧技能迁移（cairn-10-layer/strix-pentest/cairn-compat/strix-kali-ad）；CLI 侧 `list_skills/load_skill` | 版本/来源字段、同步命令或启动任务、内置 vs 本地修改提示、冲突处理、镜像与 Compose 卷策略调整、技能迁移 |
| 5 | 侧车/runner 健康 | `/api/health` 仅 `{ok:true}`（`server/server.go:1244-1247`）；仪表盘只展示沙箱/任务/发现（`dashboard/page.tsx:197-203`）；MCP 发现失败只写日志（`server/server_mgmt.go:913-915`）；Compose 无 sidecar/runner 服务 | runner/sidecar 健康、版本/镜像 digest 回显、失败降级、工具不可见而非报错、日志可查 | 新服务 + 健康端点 + `/api/health` 扩展 + 集成状态页/仪表盘卡片 + 版本 lock 比对 + 日志入口 + 依赖断开时不拖垮 ARTEX |
| 6 | 路由策略/预算 | `llm_profiles` 无价格字段（`db/schema.sql:363-455`）；无 routing policy/state 表；任务只有时间/步数/无结果止损与 LLM 故障转移链（`db/schema.sql:506-560`；`task_llm_profiles` `:727+`）；无成本 UI | `llm_routing_policies/state`、价格字段、失败升档/成功回档、关键路径覆盖、单轮/每日预算、超限暂停/停止、统一 usage 账本（§3.1/§6.1/§8B） | 价格字段与任务账本、routing UI（档位链/阈值/关键路径/预算）、Engine 派发前检查、任务/仪表盘成本展示、CLI/Strix usage 归集 |
| 7 | 旧控制面移除后的运维入口 | 现有 UI 有日志/更新命令/备份/沙箱/代理/MCP 服务器；无旧 Cairn 数据导入、迁移 dry-run/计数校验、旧 systemd/隧道状态、sidecar 管理 | Mac 仅浏览器+SSH 运维；旧 `cs`/隧道/controller 退役；Cairn 数据导入与校验；Cairn sidecar 只读迁移后退役 | 导入任务页（dry-run/计数/文件路径校验）、集成状态页、旧服务停用向导（只生成命令）、备份扩展覆盖 sidecar 数据；保留 SSH 运维并明确边界 |
| 8 | 触发器/Planner runtime 一致性 | `runTriggeredRun`→原生 ChatAgent；`runTriggeredRun` 位置 `server/conversations.go:964`；Planner/Worker 入口 `server/engine.go:889,1016,1100` | runtime 必须覆盖 Planner/Worker/ChatAgent/触发器；不支持时显式失败；触发消息带 TaskID/Goal/Scope/RunID | 统一 `RunRequest/RunResult` 适配层、Prompt 变量、运行时选择/降级审计、行为测试 |
| 9 | 服务/工具级权限与审计 | 自定义工具可定义 shell/script；Agent 只有 `web_search`/`interactive_shell` 开关，无 `tool_policy`；MCP per-tool 不可配；`/mcp` 只有 11 工具 | `tool_policy`（如 mcp_only）、Gateway 审批/审计/异步 receipt，CLI shell 不得绕过证据链/出口 | 策略表单/类型、Gateway 过滤、CLI `--allowedTools` 生成、审计 UI |
| 10 | 备份/成本/版本展示 | 备份不含 sidecar/runner 数据；无成本看板；无版本 lock 显示 | 侧车产物纳入备份；所有引擎 usage 统一；runner/sidecar 版本 lock 与健康回显 | 备份扩展、usage 归集、集成页版本表 |

结论：第 1–7 项是整合方案 P0–P3 的**硬前置**，目前前端/后端均为空白或仅局部基础（LLM 故障转移链、MCP server 令牌、备份/恢复、触发器可作为底座），不存在“只差 UI”的情况。

---

## 3. 部署拓扑、版本/升级/回滚/备份/恢复、资源限制、权限/认证/密钥、网络暴露面

### 3.1 当前部署拓扑（Compose）

```
宿主机
├─ postgres:16-alpine                      (无 host 端口) ── artex-internal
├─ docker-socket-proxy (artex 镜像, docker-proxy 子命令)
│    /var/run/docker.sock:ro；:2375 仅内网；cap_drop ALL/read_only/mem 128m/pids 64
│    └─ 仅允许 artex-sbx-*、仅 sandbox 网络、仅少数 Docker API（proxy.go:199-250）
├─ artex (artex 镜像; entrypoint start.sh)
│    ports 0.0.0.0:8787→8787, 0.0.0.0:8788→8788 (docker-compose.yml:103-105)
│    volumes ./data:/app/data, ./skills:/app/skills (ro? 否，rw)
│    networks artex-internal + artex-sandbox
└─ artex-gateway (host 网络; CAP_NET_ADMIN/NET_RAW; /dev/net/tun; mem 256m/pids 128)
     透明 TCP/UDP/DNS 网关 + iptables DOCKER-USER/INPUT 规则
```

- 服务定义：`docker-compose.yml:1-182`。固定 `artex-internal` 名称（`:160-167`），沙箱网络 `artex-sandbox` 关闭 ICC（`:168-180`）。
- 沙箱容器由 ARTEX 动态创建（不在 Compose 内），镜像 `ruoji6/artex-sandbox`（`:81`），非 root（`Dockerfile.sandbox:86`），资源限制由代码默认值/设置控制（`internal/sandbox/manager.go:136-145`）。
- 主镜像/代理镜像**没有 USER 指令**，进程以 root 运行（`Dockerfile:13-34`）；沙箱镜像是 UID 1000。主容器以 root 运行属于当前设计，但如果要收敛需同步调整 `/app/data` 权限与 `jwt.key` 写入路径。
- 透明网关除监听外还会自行安装 `DOCKER-USER/INPUT/NAT/MANGLE` 规则（`cmd/artex-gateway/iptables_linux.go:110-240`），在应用启用透明模式时可自愈重启；`scripts/artex-sandbox-firewall.sh` 是额外的宿主机静态规则（`scripts/artex-sandbox-firewall.sh:1-155`），由 install/update 手动应用，**不随 Compose 持久化**（`scripts/deploy-lib.sh:581-620`，失败只 warn）。

### 3.2 版本、升级、回滚

- 镜像：`${ARTEX_IMAGE}:${ARTEX_TAG}` 默认 `latest`（`docker-compose.yml:23,56,127`；`.env.example:3-6`）；无 digest 锁定，基础镜像 `postgres:16-alpine`、`debian:bookworm-slim`、`python:3.12-slim-bookworm` 也为浮动 tag。
- 升级脚本：`install.sh --docker`（安装/部署，`install.sh:39-65`）；`update.sh --upgrade`（`update.sh:175-201`）；本地编译 `--local`（`:232-259`）。`update.sh` 先 `git pull --ff-only`（`:133-164`），遇部署脚本冲突自动备份覆盖（只限 managed 文件，`:18-131`），升级脚本自身变更会 re-exec 一次。
- 升级前快照：`create_deploy_snapshot` 保存 `.env`、`docker-compose.yml`（含 legacy `.bak` 处理）、三个镜像的精确 ID 并打 `artex-rollback/*` 本地 tag、可选 `pg_dump`（`scripts/deploy-lib.sh:695-793`；`update.sh:186-195`）；最多保留 `ARTEX_DEPLOY_MAX_SNAPSHOTS=10`（`scripts/deploy-lib.sh:7`）。
- 健康失败自动回滚（`scripts/deploy-lib.sh:1288-1322`）；镜像回滚优先使用本地固定 ID，必要时回退 gateway/sandbox 本地 tag（`scripts/deploy-lib.sh:822-908`）。`--rollback ... --restore-db` 才恢复数据库（`update.sh:203-229`）。
- 风险/边界：
  - 数据库 schema 只前进不回退；程序回滚不会回退数据库（`README.md:225`），恢复旧镜像可能遇到前向不兼容。
  - 页面内“一键更新/回滚”只改容器内可写层的主二进制，重建容器会退回镜像自带版本；Docker 部署下页面只生成宿主机命令，不能从浏览器执行宿主机升级（`README.md:228,306`；`web/src/lib/host-upgrade-command.ts:92-112`）。
  - 前端静态包内嵌，升级时 `jwt.key` 丢失导致所有会话失效（见 3.5）。
  - 快照不含 `./data` 与 `./skills`（`scripts/deploy-lib.sh:695-793`），依赖用户另行备份；数据目录（任务工作区/证据/流量/MITM CA）不进快照。
  - `update.sh --local` 备份 `artex.old`，但要求 Go>=1.26 与 npm（`update.sh:232-259`、`install.sh:103-117`）；Docker 部署不走此路径。
  - 页面备份恢复重启依赖 `start.sh`/`start.bat`（Docker 下为 ENTRYPOINT 转发 SIGTERM，`start.sh:81-130`），且恢复需在启动前替换；长任务优雅关闭默认只有 Docker 10s（Compose 未设 `stop_grace_period`），可能被 SIGKILL。

### 3.3 备份、恢复

- 应用内备份（`server/system_backup.go:20-32,124-264`）：tar.zst，包含 PostgreSQL 全表 COPY（分片）、`files/`（任务工作区、会话、证据、归档、MITM CA、流量及 SQLite 索引）、`skills/`、manifest；不含系统日志 `server_logs` 与 `jwt.key`（README `:204`）。
- 恢复：上传只解包到 `.restore-pending` 并按当前 schema 校验，然后重启，在组件打开数据前由 `ApplyPendingRestore` 原子替换 DB 与文件（`server/system_backup.go:433-633`；README `:205-209`）。恢复后未结束任务保持暂停，新机器不会自动续打（README `:206`）。
- 缺口：备份包未加密，数据库中的明文 LLM key、Basic Auth hash、MCP 令牌 hash 等都在包内；下载走浏览器/API（`GET /api/system/backup/export`），需自行保证传输与落盘安全（`server/server.go:851-853`）。
- 没有定时/轮转备份任务；升级前 `pg_dump` 是唯一自动备份，且默认不包含 `./data`。
- 侧车/runner（新架构）产生的 `runs/artifacts` 若在共享卷，需另行纳入备份与恢复（当前无此卷）。

### 3.4 资源限制

| 服务 | 内存 | PIDs | 其他 | 证据 |
|---|---|---|---|---|
| postgres | **无限制** | **无限制** | 仅 healthcheck、restart | `docker-compose.yml:2-17`（README `:143-145` 也明确 PostgreSQL 不受限） |
| docker-socket-proxy | 128m | 64 | cap_drop ALL、read_only、no-new-privileges | `:46-52` |
| artex | `${ARTEX_MEMORY_LIMIT:-2g}`，memswap 同值 | `${ARTEX_PIDS_LIMIT:-512}` | 无 healthcheck、无更细 cgroup | `:118-121`；`.env.example:24-27` 与 README 写默认 4g，**默认值不一致** |
| artex-gateway | 256m | 128 | host 网络、NET_ADMIN/NET_RAW、tun 设备、nofile 65536、无 healthcheck | `:126-158` |
| artex-sandbox | 默认 2048MB（可设） | 256 | CPU 2、shm 512MB、非 root、剥离 SUID 等 | `.env.example:43-49`；`internal/sandbox/manager.go:136-145`；`Dockerfile.sandbox:86-88` |
| 工具单进程 | 默认 2048MiB | 256 | 120s 默认超时 | `.env.example:28-33` |

- Compose 未配置 `logging` 驱动上限；宿主机 Docker 默认 json-file 会持续增长（旧文档 `ACS/docs/SERVER.md:14` 曾要求 daemon.json `50m×3`，但当前 Compose 不保证这一点）。
- 只有 postgres 与 docker-socket-proxy 有 healthcheck；ARTEX/gateway 无容器健康状态，`install.sh`/`update.sh` 通过宿主机 curl `/api/health` 轮询（`scripts/deploy-lib.sh:623-668`），并把 401 当健康。

### 3.5 权限 / 认证 / 密钥

- Web 认证：单一固定管理员用户名 `ARTEX`（`server/auth.go:279`），密码 bcrypt，最小 8 字符/最大 72 字节（`:31-32,43-46`），HS256 JWT，有效期 7 天（`:22,86-93`）。初始化 `/api/auth/init` 仅未设置密码时可用，且用 `INSERT ... ON CONFLICT DO NOTHING` 防并发覆盖（`:161-207`）；**首次暴露到公网但未 `/setup` 的窗口会被任何人抢先初始化**，安装脚本不自动设置管理员密码（`install.sh` 仅询问 ANTHROPIC key）。
- JWT 读取：`Authorization: Bearer`、`artex_token` cookie、或 `?token=` 查询参数（SSE 用，`server/auth.go:104-116`）；query token 可能进入反向代理/访问日志，需限制或短期化。
- Basic Auth 是可选第二层（`server/basic_auth.go:140-175`），单用户、12h 独立 cookie（`:21-24`），对 `/api/health` 挑战 401；`/mcp` 明确绕过 Basic Auth（README `:408-416`；`server/auth.go:123`、`server/basic_auth.go:158`）。
- 初始 `bootstrap` 没有 RBAC/多用户/角色；唯一管理员拥有全部功能（工作空间文件、工具、密钥、MCP 令牌），审计仅覆盖 MCP `/mcp` 调用（`db/schema.sql:1713-1724`）。
- LLM API Key：保存在 `llm_profiles.api_key` 明文（`db/config.go:177-190`；`db/schema.sql:363-376`），备份包和 DB 都在其中；容器环境还注入 `ANTHROPIC_API_KEY/OPENAI_API_KEY/GEMINI_API_KEY`（`docker-compose.yml:66-68`），可通过 `docker inspect` 看到。无密钥加密/外部 KMS。
- MCP 令牌：明文只在创建时返回一次，库中存 SHA-256（`db/schema.sql:1683-1690`；`server/mcp_server.go:481-501`），有 scope、企业范围、限额、有效期、吊销、审计；无 task/agent_run 隔离。
- `jwt.key`：按 `config.BaseDir()` 放在可执行文件旁（`config/config.go:43-54`；`cmd/artex/main.go:132`），Docker 中即 `/app/jwt.key`；Compose 只挂载 `./data`、`./skills`（`docker-compose.yml:106-112`），**每次容器重建会重新生成**。备份也不含它（`README.md:204`）。README 与 Compose 注释仍称 `./data` 含 jwt.key/SQLite，属过时描述（`README.md:214`；`docker-compose.yml:107-108`）。
- 共享密钥：`.env` 中 `POSTGRES_PASSWORD`、`ARTEX_GATEWAY_TOKEN`、`ARTEX_DOCKER_PROXY_TOKEN`；`prepare_env_for_docker` 自动生成后两者、Postgres 密码随机（`scripts/deploy-lib.sh:388-438,186-206`），安装时 `umask 077`（`install.sh:44`），回滚前 `chmod 600 .env`（`scripts/deploy-lib.sh:949`）；但已有 `.env` 若权限宽松，只有回滚路径会收紧。`ARTEX_GATEWAY_TOKEN` 为空时 gateway 控制面仅允许 loopback（`server/gateway_api.go:18-33`），Docker 下 host 网络访问 loopback，仍可工作；生产应明确设置。
- 旧控制面遗留凭据：`ACS/config/dispatch.yaml:34` 含 `ANTHROPIC_AUTH_TOKEN`（疑似真实 key，本次未使用/未验证）；该文件被 ACS `.gitignore:4` 排除但仍在磁盘，拆除旧链路时应吊销/轮换并清理本机副本。

### 3.6 网络暴露面

| 暴露 | 情况 | 证据/影响 |
|---|---|---|
| 8787 | Compose 发布 `0.0.0.0:8787`；应用无内置 TLS；建议反代到 443 | `docker-compose.yml:103-104`；README `:363-369,464-496`。公网暴露时管理员登录/JWT/备份下载走明文 HTTP，`/setup` 窗口可被抢初始化 |
| 8788 | Compose 发布 `0.0.0.0:8788`；Dockerfile `-proxy :8788` | `docker-compose.yml:105`；`Dockerfile:34`。8788 是 MITM 抓包代理，无认证；SSRF guard 只拦截 loopback/link-local/metadata/ARTEX 8787/8788（`traffic/ssrf_guard.go:13-90`），外部可达时可被当出站 HTTP 代理（仍受目标范围/黑名单限制，但不是零风险） |
| 内部网络 | `artex-internal` 未设 `internal: true`，postgres、proxy、artex 同网；postgres 无 host 端口 | `docker-compose.yml:160-167`；若侧车加入该网络即可尝试访问 postgres:5432 / artex 内部服务（仍需凭证/DB 密码，但应最小化网络） |
| docker.sock | 仅 `docker-socket-proxy` 以 ro 挂载 `/var/run/docker.sock`；不发布 2375；cap_drop/read_only | `docker-compose.yml:35-36,19-53`；受 token + 路由白名单控制（`internal/dockerproxy/proxy.go:199-250`）。ro 挂载不限制 Docker API 写操作，安全依赖代理策略 |
| docker API 版本 | client 固定 `/v1.43` | `internal/sandbox/docker_client.go:20`；Docker 29 需 ≥1.44（整合方案 `:601`），否则沙箱/runner 创建容器会失败 |
| MCP `/mcp` | 无 Basic Auth，只有 Bearer 访问令牌 + 来源白名单；白名单默认空=任意来源 | `README.md:408-427`；`server/auth.go:123`；`server/mcp_server_access.go:34-38` |
| 安全响应头 | 应用层未设置 CSP/HSTS/X-Frame-Options/Referrer-Policy（仅少量下载接口设 nosniff） | `grep Header().Set` 无相关项；需反代补齐 |
| 网关 | `network_mode: host` + NET_ADMIN/NET_RAW + tun；它安装的 iptables 规则保护 sandbox 桥 | `docker-compose.yml:134-151`；`cmd/artex-gateway/iptables_linux.go:110-240` |
| SSRF 默认策略 | `ARTEX_PROXY_BLOCK_PRIVATE=false`（内网渗透需要），仅 blocker 本机/metadata/自管端口 | `.env.example:53-56`；`traffic/ssrf_guard.go:13-90`。若部署在多租户/不可信操作者环境需改为 true 或配合网络隔离 |

**问题清单（部署/安全）**

| 优先级 | 问题 | 证据 | 建议 |
|---|---|---|---|
| P0 | 8787/8788 绑所有接口，且 8788 是无认证代理 | `docker-compose.yml:103-105`；`Dockerfile:34` | 反代只暴露 443，Compose 改绑 `127.0.0.1:8787`、`127.0.0.1:8788`（gateway 在 host 网络用 127.0.0.1:8788）；沙箱通过容器网络 IP 访问，不依赖 host 发布 |
| P0 | `jwt.key` 不持久化 | `cmd/artex/main.go:132`、`config/config.go:43-54`、Compose 卷 | 将 key 放入持久卷（如 `./data/jwt.key` 旧路径的受控迁移）并在 `.gitignore`/备份策略中明确排除/保护 |
| P0 | Docker API 固定 `/v1.43` | `internal/sandbox/docker_client.go:20`；整合方案 `:601` | 启动时 `/version` 协商，取 min(client,server)，或升到 ≥1.44 并覆盖旧 Docker |
| P0 | 首次 setup 前公网暴露可被抢初始化；LLM key 明文库/备份 | `server/auth.go:161-207`；`db/config.go:177-190`；`system_backup.go:20-32` | 部署脚本非交互生成随机管理员密码或要求启动后立即 setup；主机防火墙先限制 8787；备份加密/密钥外置；评估 DB 静态加密 |
| P1 | 无 sidecar/runner；无 runner Docker 代理 | Compose 全文件；`proxy.go:37-43,199-250` | 见第 4 节 |
| P1 | postgres 无资源限制、Compose 无 logging 限制 | `docker-compose.yml:2-17`；全文件无 `logging` | 给 pg 加 mem/pids；给各服务加 logging 轮转；按宿主内存设 ARTEX_MEMORY_LIMIT |
| P1 | artex/gateway 无 healthcheck | `docker-compose.yml:55-122,126-158` | 增加 healthcheck；注意 Basic Auth 下 `/api/health` 401 的处理（README `:408-416`） |
| P1 | 默认内存 2g 与 `.env.example`/README 的 4g 不一致 | `docker-compose.yml:119-120`；`.env.example:24-26`；`README.md:144` | 统一默认值并更新文档/示例 |
| P1 | 旧 `config/dispatch.yaml` 疑似真实 LLM key 留存 | `ACS/config/dispatch.yaml:34` | 退役时轮换/吊销，清理本机与备份副本 |
| P2 | 页面更新无法升级 Docker 镜像，只生成复制命令 | `README.md:228,306`；`host-upgrade-command.ts:92-112` | 明确在 UI 显示“只升级二进制”，保留 SSH/`update.sh` 为镜像升级路径；新架构在集成页提供 runner/sidecar 镜像版本与命令 |
| P2 | 容器/镜像默认 tag（latest）与基础镜像浮动 | `docker-compose.yml:3,23,56,127`；各 Dockerfile FROM | 生产用固定 tag/digest；CI 加生成 digest lock 的机制 |

---

## 4. 与 `strix-runner` / `cairn-sidecar` 对接：Compose/Docker 需改的点

整合方案 §5.2–5.4 的目标拓扑（`:326-348`）：

```
artex (8787/8788)
  ├─ artex-internal → cairn-sidecar:8765 (MCP HTTP/SSE bridge)
  ├─ artex-internal → strix-runner:8790 (MCP HTTP)
  └─ docker-socket-proxy (仅 artex-sbx-*)

strix-runner
  ├─ 独立 docker-socket-proxy-strix（仅 strix-* 容器）
  ├─ 卷: runs/artifacts（与 artex 共享导入目录）
  └─ 网络: strix-sandbox（与 artex-sandbox 分开）

cairn-sidecar
  ├─ 卷: Cairn 数据/配置（迁移期只读）
  ├─ 内部桥: stdio MCP ⇄ HTTP/SSE
  └─ 不暴露公网
```

当前仓库相关事实与改造点：

### 4.1 Docker socket / Docker API

- 复用不可行：`docker-socket-proxy` 的策略硬编码为仅 `artex-sbx-*` 名称（`internal/dockerproxy/proxy.go:37-43,455`）、仅 `artex-sandbox` 网络（`:220-228`）、仅 `artex.managed=true` 过滤（`:235-240`）、只代理 container/exec 与 sandbox network create，**不代理 `/images/create`、`/images/json`**（`proxy.go:199-250` 的允许列表）。`strix-runner` 需要拉 `strix-kali` 镜像、创建/管理 `strix-*` 容器，无法使用现有代理。
- 需要：独立 `docker-socket-proxy-strix`（建议复用 `artex docker-proxy` 子命令但把名称前缀/标签/网络/允许镜像/允许端点参数化，或提供独立限制模式），挂同一宿主机 `/var/run/docker.sock:ro`，仅让 runner 能访问；给 runner 独立 `X-Artex-Docker-Token`，不能拿到 artex 的 `ARTEX_DOCKER_PROXY_TOKEN`。runner 自己不得直接挂 docker.sock（整合方案明确“独立 Docker 访问面”）。
- 版本协商（见 3.5）：两处 Docker client 都要支持协商；runner 可能用 Python SDK/自研 client，需在启动时检查 daemon 版本并在 runner 配置中回显（整合方案 §10 风险）。
- 容器归属/清理：runner 创建/清理 `strix-*` 的 label/命名约定、孤儿回收、运行结束清理要有独立策略；不能与 `artex-sbx-*` 混淆（plan §5.2）。

### 4.2 网络 / 内部 DNS

- 现状：`artex-internal` 仅含 postgres、docker-socket-proxy、artex；服务别名示例 `docker-socket-proxy`（`docker-compose.yml:37-40`）。artex 同时接 `artex-sandbox`（`:113-117`）。
- 需要新增独立网络（建议 `artex-integrations`），成员仅 `artex`、`strix-runner`、`cairn-sidecar`（必要时 runner↔sidecar 是否需互通按需；不要默认包含 postgres/docker-socket-proxy）。这样 sidecar 不能访问 `postgres:5432`，也不能用服务名访问 docker-socket-proxy。`artex-sandbox` 与 `strix-sandbox` 分开（plan §5.4）。
- 名字/别名：`cairn-sidecar`、`strix-runner` 作为 Compose service 名即可提供内部 DNS；必要时加 `networks.<net>.aliases`。ARTEX 中 `mcp_servers` 用 `http://cairn-sidecar:8765/mcp`、`http://strix-runner:8790/mcp`，**不得**使用 `127.0.0.1`（容器内 localhost 是自身）。现有 MCP 客户端支持 http/sse（`db/schema.sql:864-894`；`server/mcpdiscover.go`），但需为内部地址配置内部 Bearer token（plan §5.3/§5.4）。
- artx 的 server 端 `/mcp` 仍在主容器 8787，供外部/CLI 使用；Gateway 的 `mcp__artex__*` 与内部 sidecar 的 MCP 要区分命名，避免工具名冲突。
- 现有 MCP 客户端 `insecure` 选项可用于自签 TLS，但内部网络建议 HTTP + 内部 token，不开 TLS 复杂路径；需保证 17876/8790 等不发布到宿主机。
- 防火墙：`scripts/artex-sandbox-firewall.sh` 目前只针对 `artex-sandbox` 与 `artex-internal`（`:140-153`），新增 `artex-integrations` 时要确认是否阻断沙箱→集成网（应阻断）；runner 的 `strix-sandbox` 应另行设置"沙箱不能绕过 runner/代理"的规则，避免重复现有透明网关逻辑。

### 4.3 卷 / 产物路径

- 现状只有 `./data:/app/data` 与 `./skills:/app/skills`（`docker-compose.yml:106-112`），pgdata 命名卷（`:181-182`）。ARTEX 数据目录包含任务工作区、证据、流量索引、MITM CA、归档（`server/system_backup.go:24-28`）。
- 需要：
  - 新增共享产物卷（如 `artex-artifacts` 或 `./data/integrations`），runner 写入 `runs/`/`artifacts`，artex 以只读/导入方式读取；路径映射写入配置，**不要硬编码宿主机绝对路径到数据库**（plan §5.4）。
  - 不要将整个 `./data` 挂给 sidecar/runner：其中含流量与证据/CA，权限过宽。runner 仅需其工作目录 + 自己的 Docker 卷；cairn-sidecar 仅需旧 Cairn SQLite/证据/配置的最小只读挂载（迁移期）。
  - 产物需纳入 ARTEX 备份/恢复（当前 `system_backup` 只扫 `dataDir` 与 `skillDir`，`server/system_backup.go:124-264`）；若在 dataDir 之外的卷，要扩展备份与恢复路径映射，或在部署脚本中单独备份。
  - UID/GID：sandbox 使用 1000（`Dockerfile.sandbox:86`）；runner 若也非 root，需要与共享卷 owner 对齐；应在 Compose 部署脚本准备目录权限（不要靠 0777 掩码，现有 `scripts/deploy-lib.sh:463-483` 已把部分目录 0777，新增卷宜显式 chown）。
  - `cairn` 旧数据在服务器 `/data/cairn+strix/data/cairn.db` 等（`ACS/docs/SERVER.md:12-17`），迁移期需要从宿主机只读挂入 sidecar；迁移完成后下线。

### 4.4 镜像 / digest / 版本 lock

- 现状：所有服务用 tag/latest（3.2）；Strix 旧体系用 `ghcr.io/usestrix/strix-sandbox@sha256:...` 作为 Kali 基镜像（`ACS/docs/KALI-TOOLS.md:14-22`、`ACS/docker/strix-kali/Dockerfile:3-7`），但 ARTEX Compose 没有 runner/kali 镜像；ARTEX sandbox 镜像为 `ruoji6/artex-sandbox:latest`。
- 需要：
  - `strix-runner`、`cairn-sidecar`、`strix-kali` 使用独立 Dockerfile 或独立镜像，并在 Compose/`.env` 中按 `@sha256:<digest>` 固定；升级只改 digest（plan §5.2/§8）。
  - 建立版本 lock（`strix`、`strix_runner`、`strix_kali_image`、`strix_sandbox_base`、`cairn_compat`、`claude_cli` 版本范围，plan §8 `:470-479`），runner 健康接口回显实际版本并比对。
  - 同步修改 release.yml：当前只构建/推送 control-plane、gateway、sandbox 三个镜像（`.github/workflows/release.yml:283-327`），需要增加 runner/sidecar 镜像的构建、测试与多架构发布，并生成 digest 清单；release notes 也要列出新镜像。
  - STRIX_TELEMETRY=0 作为 runner 环境硬编码（旧 systemd 已有该变量，`ACS/docs/systemd/cairn.service:10`、`cairn-dispatch.service:11`）；`STRIX_DISABLE_PROXY` 可配置默认值（plan §5.2）。

### 4.5 健康检查 / 启动顺序 / 降级

- 现状：只有 `postgres`、`docker-socket-proxy` 有 healthcheck；`artex` depends_on 这两个 healthy（`docker-compose.yml:57-61`）；gateway depends_on artex `service_started`（`:131-133`）；`/api/health` 只返回 `{"ok":true}`（`server/server.go:1244-1247`）。
- 需要：
  - 给 `artex` 加 healthcheck（注意 Basic Auth 启用后 `/api/health` 401；需 dedicated liveness 或在 healthcheck 中接受 401；README `:367` 说明 401 处理）；给 gateway/sidecar/runner 各加 healthcheck。
  - **sidecar/runner 失败不得阻塞 ARTEX 启动**：不要用 `depends_on: condition: service_healthy` 让 artex 依赖 sidecar；反过来，sidecar 若需 ARTEX 则可依赖 artex 但必须可重试/可降级。Compose 不支持“可选依赖”，用无依赖/`service_started` + 应用端重试与 MCP server disabled/unhealthy 状态实现（plan §4.7）。
  - 启动顺序：postgres → artex；docker-socket-proxy → artex；gateway 独立（当前 `service_started` 即可）；runner 自行确保 docker-socket-proxy-strix 与 strix-sandbox 网络存在（runner 启动时 EnsureNetwork，当前 ARTEX sandbox 有类似 `/networks/create` 能力，需要 runner 侧实现）。
  - `/api/health` 扩展为包含 sidecar/runner 状态（reachable、version、last_error）或新增 `/api/integrations/health`；UI 展示并允许“禁用某 MCP”（工具不可见而非报错）。
  - sidecar/runner 的日志应进入 UI 或至少可经宿主机查看；当前 UI 日志只读 ARTEX 进程（`server.go:837-839`）。
  - 资源上限：为 runner/sidecar 加 `mem_limit`/`pids_limit`/`stop_grace_period`；strix-kali 镜像/容器很重（旧文档称约 6GB，`ACS/docs/KALI-TOOLS.md:26`）；避免与 ARTEX 的 2–4g 及 postgres 争抢，需按运行同时性评估（plan P1 验收）。

### 4.6 配置 / 密钥交互

- ARTEX 需把 LLM Profile 渲染给 runner/CLI（plan §5.1/§5.2）：当前 LLM key 在 DB/环境，Docker 环境变量只给 ARTEX 容器（`docker-compose.yml:66-72`）。sidecar/runner 不应直接读 ARTEX DB；应通过 ARTEX 的 per-run 配置/短时凭据或内部 API 获取，且不要把 master key 长期放进 runner 环境。
- `cairn-sidecar` 内部 MCP 桥需要独立内部 Bearer token（不是 `/mcp` 的 API token），由部署脚本生成并写入 `.env`；ARTEX `mcp_servers` 的 `env` 支持 header（`db/schema.sql:864-894`），可直接配置。
- Compose 新增 env 需同步到 `.env.example`、`scripts/deploy-lib.sh` 的 `prepare_env_for_docker`（自动生成/补齐）、`install.sh`/`update.sh` 的 snapshot/rollback（保存/恢复新镜像与新 env）、`validate_sandbox_compose`/部署前检查、以及 `scripts/artex-sandbox-firewall.sh`（如新网络需要规则）。
- 建议 sidecar 使用独立“集成网络”与独立的 `docker-socket-proxy-strix`，其 token 独立；不要把 `ARTEX_DOCKER_PROXY_TOKEN`/`ARTEX_GATEWAY_TOKEN` 复用到 runner。

### 4.7 建议的 Compose 形状（仅示意，不在本次执行）

```yaml
networks:
  artex-integrations:        # 仅 artex + cairn-sidecar + strix-runner
    internal: false
  strix-sandbox:             # 仅 runner 管理 strix-* 容器
  # artex-internal 保持 postgres + docker-socket-proxy + artex；可评估 internal: true + artex 另接 egress 网络

services:
  docker-socket-proxy-strix:
    image: ${ARTEX_IMAGE}:${ARTEX_TAG}
    entrypoint: ["/app/artex"]
    command: ["docker-proxy"]       # 需支持 strix 前缀/标签/镜像拉取的配置
    volumes: ["/var/run/docker.sock:/var/run/docker.sock:ro"]
    networks: [strix-control]
    read_only: true
    cap_drop: [ALL]
    # 独立 token、独立 policy

  strix-runner:
    image: ${STRIX_RUNNER_IMAGE}@sha256:${STRIX_RUNNER_DIGEST}
    networks: [artex-integrations, strix-control, strix-sandbox]
    volumes:
      - artex-artifacts:/artifacts:rw
    environment:
      ARTEX_LLM_PROFILE_URL: ...     # 由 ARTEX 渲染/内部下发，不直连 DB
      STRIX_TELEMETRY: "0"
    healthcheck: ...
    mem_limit: ...
    restart: unless-stopped

  cairn-sidecar:
    image: ${CAIRN_SIDECAR_IMAGE}@sha256:${CAIRN_SIDECAR_DIGEST}
    networks: [artex-integrations]
    volumes:
      - ${CAIRN_DATA_RO}:/data:ro
    healthcheck: ...
    restart: unless-stopped
```

---

## 5. 测试 / CI / 构建完整性

### 5.1 现有资产

- Go：259 个 `_test.go`，覆盖 `agent/`、`db/`、`server/`、`traffic/`、`internal/sandbox`、`internal/dockerproxy`、`selfupdate`、`notify`、`llm*` 等（`find . -name '*_test.go'`）。README 宣称 `go test ./...`（`README.md:547`）。
- 前端：17 个 `*.test.*`（`web/src`）；`npm run test:i18n` 只列出 7 个（`web/package.json:14`），未包含 `activity-merge`、`api-auth-recovery`、`api-notify`、`api-proxy-pool`、`api-schedules`、`api-version`、`finding-severity`、`schedule-calendar`、`repeater-store`、`mock/finding-time-sort` 等 10 个。
- 部署脚本测试：`scripts/deploy_test.sh`（953 行），覆盖 shebang 语法、env 读写、时区语言、镜像 digest 跳过拉取、自动回滚、网络漂移修复、docker-socket-proxy 约束、git pull 冲突恢复等，但不在 CI（`grep -r 'deploy_test' .github` 无结果）。
- CI：
  - `release.yml`：`frontend`（npm ci + build:static，`:49-69`）→ `binaries`（5 平台 + `go build`/打包 + `artex -h` 冒烟，`:71-120`）→ `docker`（每 arch 构建 control-plane 镜像并跑 `docker run` + `/api/health`、`/api/auth/init`、`/api/version`、首页 HTML 冒烟，`:219-282`；随后推送 gateway/sandbox 镜像，但未对这两种镜像做运行测试，`:297-327`）→ `docker-publish`（合并多架构，`:329-358`）→ `release`/`demo`。**没有 `go test`、前端测试、deploy_test、shellcheck、go vet。**
  - `demo.yml`：只构建并部署 Vercel mock（`NEXT_PUBLIC_MOCK=1`），不涉及后端。
- 本地产物构建：`build.sh` 仅 `npm ci` + `npm run build:static` + Go 构建/打包（`build.sh:137-139`）；无测试钩子。
- 测试基线：`HTTP_USER_AGENT.md:84-90` 明确记录 2026-11-11 `go test ./...` 在 `agent`、`db`、`server` 有已知失败项（部分在隔离库可复现），说明完整 Go 套件当前不是绿色；`sidequestion/VALIDATION.md` 也有类似说明。

### 5.2 缺失与风险

1. **核心回归未在 CI**：259 个 Go 测试和 17 个前端测试没有成为发布门禁；`docker` job 的 `/api/health` 冒烟无法覆盖调度/证据/LLM/MCP/沙箱等高风险逻辑。对新架构（runtime/integration/route）几乎没有保护。
2. **部署脚本回归未在 CI**：`deploy_test.sh` 已是可用的高价值测试，应加入（不需要 Docker 真实 daemon，脚本已用 stub）；当前仅手工。
3. **前端测试脚本不完整/不运行**：10 个测试文件被漏在 script 之外；CI 未调用。`test:i18n` 命名会误导覆盖率。
4. **缺静态检查**：无 `go vet`/`staticcheck`/`go test -race`；无 Biome `check`；无 ShellCheck（脚本中已写 shellcheck 注释，如 `build.sh:25`、`install.sh:13`）；无依赖/镜像漏洞扫描、SBOM、签名。
5. **供应链**：Actions 使用 `@v4/@v5/@v6` 浮动 tag（`release.yml:41,53,56,86,94,111,153,241,244,246,248,250,254…`）；基础镜像 `debian:bookworm-slim`、`postgres:16-alpine`、`python:3.12-slim-bookworm`、`golang:1.26-bookworm`、`node:22-bookworm-slim` 未按 digest 固定；发布镜像 tag 由 CI 构造，无 digest 证明/签名。整合方案要求 Strix runner/Kali 按 digest 固定，新组件不能延续现状。
6. **新组件缺构建链路**：无 `strix-runner`/`cairn-sidecar` 的 Dockerfile、镜像构建 job、契约测试、金夹具（SARIF/coverage/run.json）、MCP Gateway token 隔离测试、sidecar 健康/降级测试（整合方案 §12 的验收矩阵当前全部无实现）。
7. **DB 迁移测试**：schema 通过每次启动 `schema.sql` 幂等执行（`README.md:214`），新增 `runtime`/`integration_*`/routing 表需要迁移测试（旧库/幂等/失败回滚）；当前 CI 不跑 db 包测试。
8. **构建可复现性**：`Dockerfile` 依赖 `dist/${TARGETARCH}/artex` 预先构建（`Dockerfile:22-23`），但 `Dockerfile.gateway` 在镜像内 `COPY . .` 后 `go build`（`Dockerfile.gateway:6-11`）；两条构建路径、Go 工具链与依赖版本来源不同，缺统一版本锁定与缓存/验证。
9. **沙箱镜像未验证**：`Dockerfile.sandbox` 中 Playwright/nmap/capability 配置（`:60-88`）没有在 CI 启动/冒烟；一旦构建环境或下载源变化，只有运行时才发现。

### 5.3 建议的最小门禁集

- `go test ./... -p 1`（带 Postgres service，像 `docker` job 一样），并显式记录/清理已知不绿用例（先修再纳入）；至少 `go test -race` 关键包。
- `bash scripts/deploy_test.sh`。
- `cd web && npm run test:i18n`（先把所有 `*.test.*` 收进脚本，或改为自动 glob） + `npm run check`（Biome）+ `npm run build:static`。
- `go vet ./...`、ShellCheck、compose `docker compose config` 校验。
- 新组件：runner/sidecar 的 MCP 契约测试、token 隔离/任务隔离测试、镜像 digest 固定检查、sidecar 健康/降级测试、金夹具导入测试。
- 供应链：Actions 按 commit SHA 固定、基础镜像按 digest 固定或至少锁定、镜像扫描、发布生成 digest/SBOM。

---

## 6. 文档清点与删除/合并建议（仅建议，不执行）

### 6.1 `/Users/mac/Desktop/ACS/docs/`（旧架构/运维）

| 文件 | 行数 | 内容/用途 | 判定 | 建议 |
|---|---:|---|---|---|
| `ADR-001-artex-not-integrated.md` | 34 | 2026-12-08 决定“不整合 ARTEX 代码”，列出循环同构/许可证/资产图自研理由（`:1-30`） | **冲突/过时** | 用新 ADR 取代（ARTEX 为唯一宿主、整合/迁移决定），原文件移入 `archive/` 或删除；否则会误导后续决策 |
| `AGENTS.md` | 417 | 四角色职责/调度规则；Mac 传令（`:78-118`）、Cairn reason（`:119+`）、explore worker（`:165+`）、Strix（`:204+`）；含 30 个技能清单 | 部分过时，方法论有价值 | 抽取“10 层拆解/调度/止损/Strix 技能”到 ARTEX skills/prompts；旧角色/命令章节归档；更新为 ARTEX Agent 角色 |
| `AGENT_PRIVACY_POLICY.md` | 272 | 目标交互隐私强制规范（适用 Mac 会话/Cairn worker/Strix） | **仍有效**（受众需更新） | 保留内容，改为 ARTEX Agent/CLI/Worker/Sidecar 通用，纳入 ARTEX 提示词/技能；不要丢 |
| `AUDIT-2026-12-10.md` | 69 | 2026-12-10 八维代码审计（旧 Cairn/Strix 编排层） | 历史 | 归档（`archive/audits/`）；其中未修复项先登记再归档 |
| `AUDIT-2026-12-10-PROGRESS.md` | 427 | 该审计的修复进度 | 历史 | 归档，同上 |
| `COST-POSTMORTEM.md` | 178 | $57 成本复盘：成本=上下文×轮数，69% 缓存重发 | 历史/经验有效 | 保留为历史/成本原则参考（可抽取结论到新 AI 成本治理文档） |
| `ENGINES.md` | 289 | Claude CLI/Cairn/Strix 三引擎边界、实测数据、连接矩阵 | 方法论有价值，名称/链路过时 | 合并到 ARTEX 的引擎/技能文档（Strix→runner、Cairn→sidecar/导入）；旧 runtime 连接矩阵归档 |
| `FUND-TARGET-POSTMORTEM.md` | 443 | proj_007/008 资金盘复盘：调度、闸门、映射 | 历史 + 含目标敏感信息 | 归档（或用私密资料库），不要放进公共/新运维文档 |
| `GO-REFACTOR-PLAN.md` | 405 | 旧编排层 Go 重构计划（Phase 0-5 均已完成，`:78-307`） | 历史/已完成 | 归档 |
| `INCIDENT-2026-12-11-COST.md` | 70 | 单次 $30 事故复盘（预算/升档逻辑） | 历史 + 教训 | 归档，结论（预算硬检查、关键路径）并入新路由/预算设计 |
| `INTERNAL-PIVOT-ROADMAP.md` | 151 | Linux/内网/运维终端的授权门与路线图 | 仍是未来路线 | 合并到 ARTEX 后续路线图；不要作为当前运维手册 |
| `KALI-TOOLS.md` | 109 | Strix Kali 工具扩展/镜像构建（旧固定 base digest，`:13-22`） | **与新架构相关**、部分过时 | 合并到新 `strix-runner` 镜像文档，更新为 runner 镜像与 digest lock；保留 AD/内网工具清单 |
| `PENTEST-WORKFLOWS.md` | 230 | 按项目类型的渗透流程（CEX/DEX/桥/NFT/L2 等） | 方法论有效 | 转成 ARTEX skills/playbook；运维文档中保留索引 |
| `PLAYBOOK-PROJ008.md` | 149 | proj_008 终态档案/可复用打法、含具体成果 | 历史 + 目标敏感 | 私密归档；不要进入新公共文档 |
| `POSTMORTEM-PROJ008.md` | 186 | proj_008 首日调度复盘 | 历史 | 归档 |
| `REMOTE-PROTOCOL.md` | 79 | Mac↔服务器唯一链路：`cs say`/ssh/cairn MCP 16 工具（`:1-20`） | **过时/明确淘汰** | 删除（或 `archive/`），避免继续被当作操作协议；整合方案 §8A 已决定拆除 |
| `SECURITY-AUDIT-FINAL-2026-12-08.md` | 208 | 旧系统安全审计最终清单 | 历史 | 归档；未闭环风险先建跟踪项 |
| `SECURITY-REMEDIATION-2026-12-08.md` | 167 | 针对 12-05 审计的整改记录 | 历史 | 归档 |
| `SERVER-GITHUB.md` | 58 | 服务器独立 GitHub 身份/隔离（`:1-17` 等） | 仍可能用于宿主机/镜像构建 | 保留并更新的部署/运维文档；移除 Mac 交互说明 |
| `SERVER-OPS.md` | 151 | 服务器运维记录（SSH 机器、密钥分工、掉线、systemd；`：1-16`） | **私有、旧控制面** | 不迁移到新文档；本机/服务器私有归档（当前由 `.git/info/exclude` 排除）；内容中密钥流程与旧 controller 相关部分删除/归档 |
| `SERVER.md` | 239 | Cairn 服务器部署记录：Ubuntu、`/data/cairn+strix`、系统盘/数据盘、Mac 只作入口（`:1-20`） | 过时（部署对象已变） | 重写为 ARTEX + sidecar 部署/运维；旧文件归档 |
| `SIMILAR-PLATFORMS.md` | 99 | 同类外汇平台线索（目标研究，非架构） | 与运维无关 | 移出 `docs/`（放调研/目标资料库），不要留在操作手册 |
| `SOURCES.md` | 43 | 上游 Cairn/Strix 源码存档防删库说明 | 仍有效（迁移/归属） | 保留到归档/溯源；更新当前 fork 与镜像 digest 信息 |
| `security-audit-2026-12-05.md` | 345 | 2026-12-05 全量安全审计（22 项） | 历史 | 归档 |
| `systemd/`（7 个文件） | — | 旧控制面服务：`cairn.service`（`:1-30`）、`cairn-dispatch.service`（`:1-35`）、`cairn-controller-tick.service/.timer`、`cairn-dnsfilter`、`cairn-egress`、`cairn-egress-firewall` | **旧控制面** | 冻结后停止/归档：`cairn-controller-tick*`、`cairn-dispatch` 明确退役；`cairn.service`/egress/dns 仅保留到迁移期，随后由 sidecar/runner/容器网络替代；不要安装进新部署；dns/egress 逻辑可作为 runner 出口隔离的参考 |
| `launchd/com.cairn.mirror-runs.plist` | 21 | Mac 每 10 分钟镜像 `runs/` 的 LaunchAgent | **旧链路** | 删除/卸载；Mac 仅浏览器+SSH 运维，不再同步 runs |

补充：`.git/info/exclude` 仅排除了 `docs/SERVER-OPS.md`；其余文件在私仓受版本控制（`git ls-files docs` 可见），因此删除/改档需在提交历史中留痕；建议用 git mv 到 `archive/` 而不是直接消失。

### 6.2 `ruoji6/ARTEX/docs/`（3 个文件）

| 文件 | 行数 | 内容/用途 | 判定 | 建议 |
|---|---:|---|---|---|
| `ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md` | 642 | **新架构权威方案 v5**：唯一宿主、Claude CLI/Strix/Cairn sidecar、统一工具平面/Gateway、Runtime 挂载点、DB 增量、部署拓扑、旧控制链拆除、路由/预算继承、验收矩阵（`:1-23,223-348,467-642`） | **权威，必须保留** | 移出被 `.gitignore:30` 忽略的 `docs/` 或为该文件例外，纳入版本控制；按 §10 分阶段实施并同步更新实现状态 |
| `jev-integration-review.md` | 25 | Jev/System One 拦截裁判协议核验（模型列表/裁决/置信度/代理；`:1-23`） | 仍有效（功能核验） | 保留；与实现一起维护；可放 `docs/features/` |
| `漏洞流量证据.md` | 99 | 漏洞-流量多证据绑定、自动报告 Agent 流程与 DB 迁移（`:1-7,58`） | 基本有效，**与代码默认值冲突** | 保留但修正：文档 `:5` 说“默认关闭”，代码 `server/manager.go:381` 默认 `true`（前端 `settings/page.tsx:109-116` 也按未设置=true 处理）；二选一改代码或改文档。另确认当前 `/docs` 未入库，需纳入跟踪 |

### 6.3 建议的“删除 / 合并”清单（只建议，不执行）

**A. 建议删除（或从主文档目录移出、仅留 git 历史）：**

1. `ACS/docs/REMOTE-PROTOCOL.md` —— 旧 Mac↔服务器控制链路协议。
2. `ACS/docs/ADR-001-artex-not-integrated.md` —— 与新决策冲突；替换为新 ADR。
3. `ACS/docs/systemd/cairn-controller-tick.service`、`cairn-controller-tick.timer`、`cairn-dispatch.service` —— 旧主控/dispatcher。
4. `ACS/docs/launchd/com.cairn.mirror-runs.plist` —— 旧 Mac 镜像任务。
5. `ACS/docs/SIMILAR-PLATFORMS.md` —— 与运维文档无关（移出，不一定要删数据）。
6. `ACS/docs/SERVER-OPS.md` —— 私有旧运维记录，不入新文档库，**移动**到本机私有归档（当前已不入私仓）。
7. 根 `README.md` / `CLAUDE.md` 中的旧 Mac/`cs`/tunnel/controller 章节 —— 不是删文件，而是**重写替换**；保留安全/隐私/方法论段落并迁移。

**B. 建议合并：**

1. `AGENTS.md` + `ENGINES.md` + `PENTEST-WORKFLOWS.md` + `AGENT_PRIVACY_POLICY.md` + `KALI-TOOLS.md` 中的**方法论/模型选择/技能/隐私/镜像**部分 → ARTEX 的 `skills/`（`cairn-10-layer`、`strix-pentest`、`cairn-compat`、`strix-kali-ad` 等）与 Agent prompts；旧角色与命令章节不留。
2. `SERVER.md` + `SERVER-GITHUB.md` + `KALI-TOOLS.md` → 新 `docs/DEPLOYMENT.md`（ARTEX 主服务 + sidecar/runner + digest/升级/备份/网络/SSH 运维）。
3. 历史类：`COST-POSTMORTEM.md`、`FUND-TARGET-POSTMORTEM.md`、`POSTMORTEM-PROJ008.md`、`PLAYBOOK-PROJ008.md`、`INCIDENT-2026-12-11-COST.md`、3 份安全审计、2 份 AUDIT-*、`GO-REFACTOR-PLAN.md` → 统一搬入 `docs/archive/history/` 并加索引（保留证据链，不参与当前运维）；目标敏感的 Playbook/Postmortem 建议限制访问或移出共享仓库。
4. `SOURCES.md` + 迁移期 Cairn 资料 → 迁移附录；迁完后随 sidecar 退役一起只留归档。
5. `INTERNAL-PIVOT-ROADMAP.md` 的能力路线 → 合并进 ARTEX 后续 roadmap（与整合方案 §10 对齐）。

**C. 建议保留/更新的核心新文档：**

- `docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md`（移出忽略、成为权威）+ 新 ADR（替代 ADR-001）。
- 从旧仓库迁移出的方法论 skills/prompts（供 ARTEX Agent 原生/CLI 使用）。
- 新 `docs/DEPLOYMENT.md`（侧车/runner、digest、升级/回滚、备份、网络、SSH 运维、演练）。
- 现有 ARTEX 功能文档 `jev-integration-review.md`、`漏洞流量证据.md`（修正默认值）。
- 根 `CLAUDE.md` 若仍需要 AI 操作协议，应改为“ARTEX 操作协议（浏览器/API/运维边界）”，删除 Mac 主控/`cs`/隧道/`cairn serve` 角色表（`CLAUDE.md:120-150,168` 等）。

**D. 具体文档-代码不一致（建议修）：**

- `ACS/docs/ADR-001` vs 整合方案 §1 → 决策冲突。
- ARTEX `docs/漏洞流量证据.md:5` vs `server/manager.go:381`（默认值）。
- ARTEX `README.md:214` 与 `docker-compose.yml:107-108` 仍说 `./data` 含 jwt.key；实际 key 在 `/app/jwt.key`（`cmd/artex/main.go:132` + `config/config.go:43-54`）。
- `docker-compose.yml:119-120` 默认 2g vs `.env.example:24-26`/`README.md:144` 默认 4g。
- ARTEX `.gitignore:30` 忽略 `/docs/`，导致新架构方案不入库；旧 `README.md` 却把它作为“实现依据”引用，需要纳入版本控制。
- ACS `README.md:326-342` 的文档索引仍指向旧文档（REMOTE-PROTOCOL、SERVER、systemd、launchd 等），清理后要同步更新索引。

---

## 7. 建议的实施顺序（只列审计结论，不执行）

1. **先定文档与唯一真相**：新 ADR 取代 ADR-001；迁移整合方案入版本库；冻结/归档旧控制文档与 systemd/launchd；重写根 README/CLAUDE。
2. **P0 基础**：`agents.runtime/tool_policy`、统一 ToolResolver 与 per-run MCP Gateway（含 task/agent_run token）、`/mcp` 工具扩展、4 条 runtime 入口；同步修 Docker API 版本协商与 Compose 架构（集成网络、独立 runner 代理、healthcheck）。
3. **P1**：`strix-runner` + `strix-kali` digest、Docker 代理、共享产物卷、MCP 契约/健康/降级、Skill 同步与旧技能迁移、备份纳入。
4. **P2**：Claude CLI `claude_code` 工具/runtime、价格字段、routing/budget、成本账本与 UI、CI 门禁。
5. **P3**：Cairn sidecar + 导入器 + 旧链路停用；之后把 sidecar 转只读退役。
6. **任何阶段**：先补 CI 门禁（Go/deploy/web/静态检查）再做“大改动”，否则无法验证 runtime/路由/隔离回归。

---

### 附：本次静态检索的关键“无/有”结论（可复核）

- 代码中无 `strix`/`cairn` 业务实现（排除 `docs/`、`.git`、`node_modules`）：`grep -rIl` 无命中。
- 代码中无 `claudecode`/`claude_code`/`agent_run`/`integration_run`：仅整合方案命中。
- 无 `integration_runs`/`integration_artifacts`/`integration_links`/`llm_routing_policies`/`llm_routing_state` 的建表/API/前端（`db/schema.sql` 无；`grep` 无）。
- 259 个 Go 测试文件与 17 个前端测试文件存在，但 CI 未运行（见第 5 节）。
- 旧控制链路文档/服务：`ACS/docs/REMOTE-PROTOCOL.md`、`ACS/docs/systemd/cairn-dispatch.service`、`ACS/docs/systemd/cairn-controller-tick.*`、`ACS/docs/launchd/com.cairn.mirror-runs.plist`、`ACS/CLAUDE.md:120-150`、`ACS/README.md:55-62,98-108`。
- 新架构方案当前 git 状态：被 ARTEX `.gitignore:30` 忽略（未跟踪）。

（报告结束）
