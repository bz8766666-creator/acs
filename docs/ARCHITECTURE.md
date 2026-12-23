# ACS 架构与能力评估（ARTEX 主线）

日期：2026-12-23  
状态：当前实现快照（重写版；非 2026-12-15 的缺口清单）  
审计基线：代码 `b143b84`（线上实际构建 `e53637b`，版本 `0.3.49-dev.e53637b`）  
证据：仓库源码、`db/migrations/0001..0012`、服务器只读 API/数据库快照（2026-12-23 17:52 CST）

> 这份文档按**已落地的代码和当前线上配置**重写。上一版 2026-12-15 审计/路线图归档在
> [`docs/audit/ARCHITECTURE-2026-12-15-baseline.md`](./audit/ARCHITECTURE-2026-12-15-baseline.md)，
> 仅用于追溯历史，不再代表现状。主机部署细节见 [SERVER-INSTALL.md](./SERVER-INSTALL.md)。

## 1. 执行摘要

**ARTEX 已经是可运行的、LLM 多 Agent 驱动的渗透测试控制面，而不是只停留在缺口审计阶段。** 规模与实现状态：

- 653 个 Go 源文件、300 个 Go 测试文件、32 个 Next.js 页面、12 个数据库迁移、80 张公共表。
- 10 个内置 Agent 已启用；74 个内建工具全部启用；5 个 MCP server 已登记；1618 个 skill 已加载。
- 2026-12-15 的五个 P0 缺口（运行时挂载、task_scope 强制、MCP gateway、LLM 成本/路由、外部引擎接入）已逐项实现；旧路线图不再适用于当前代码。

| 领域 | 结论 | 边界 |
|---|---|---|
| 任务、目标、意图、双图 | ✅ 成熟 | 单实例控制面；适合授权的安全测试工作流 |
| 原生 Agent + 工具 | ✅ 可用 | 10 个 Agent 全部 `native`；模型绑定未单独固定，统一走全局池 |
| Skill 库 | ✅ 规模已到位，⚠️ 质量与可见性有待整理 | 1618 个；1614 个对 worker/auto/pentest 可见 |
| 证据、流量、发现、复测、报告 | ✅ 主链完整 | “finding high” 不等于已完成独立确认，仍需审核/复测 |
| Docker 沙箱、录制代理、透明网关 | ✅ 对任务启用 | 对话上下文被豁免 task_scope（`e53637b`），不能用任务隔离语义约束对话 |
| Claude Code runner | ✅ 原生 `claude_code` 工具可用 | 一次调用固定一个 profile；没有跨 profile 自动故障转移；旧 session 自动恢复已禁用 |
| Strix runner | ✅ 通过原生 `strix_*` 工具使用 | Strix MCP server 当前没有直接分配给 Agent；由 native wrapper 调用 |
| Cairn | 只读 sidecar 可用；CairnLegacy 是显式不安全回滚 | 旧 Cairn root worker 绕过沙箱/task_scope；`proj_200` 已 stopped |
| 运营：签名更新、备份、升级、监控 | ✅ 已有 | 线上为 host Systemd + Docker runner 混合部署，不是全 Compose |

**结论**：ARTEX 现在具备“从目标到意图、执行、证据、复测和报告”的自主闭环底子，Agent/技能/工具数量足以支撑真实渗透测试流程。它仍不适合作为合规多租户隔离平台；旧 Cairn 回滚链、对话的 task_scope 豁免、海量近重复 skill 和不统一的引擎级模型回退，是当前最需要显式管理的边界。

## 2. 总体架构

```text
浏览器 / API / MCP 客户端（经 Mac SSH 隧道 127.0.0.1:8787）
                         │
                ┌────────▼─────────┐
                │  ARTEX control    │  Go net/http + JWT + SSE
                │  Web/API/MCP      │  内嵌 Next.js 静态资源
                └────────┬─────────┘
                         │
      ┌──────────────────┼──────────────────────────────┐
      │                  │                              │
 ┌────▼─────┐      ┌─────▼─────┐                ┌───────▼────────┐
 │ Manager  │─────▶│ Engine    │─ planner/worker│   PostgreSQL   │
 │ 生命周期 │      │ 调度循环  │◀───────────────│  双图/预算/证据│
 └──────────┘      └─────┬─────┘                └────────────────┘
                         │
       ┌─────────────────┼────────────────────────────┐
       ▼                 ▼                            ▼
  native Agent      `claude_code` 工具          `strix_*` native 工具
  (norma SDK)       Claude runner 容器          Strix runner 容器
       │                 │                            │
       ▼                 ▼                            ▼
  sandbox / Bash    独立 job workspace          Strix Kali sandbox
  记录代理           per-run API key             labelled container
       │                 │                            │
       └─────────── 透明网关 / 录制代理 / task_scope / 黑名单 ──────────┘
                         │
              网络（经审查的出站路径）
```

### 2.1 分层

| 层 | 代码位置 | 职责 |
|---|---|---|
| 前端 | `web/`，`server/webui`（内嵌） | 任务、资产、探索/覆盖图、发现、流量、文件、系统配置、对话 |
| HTTP 控制面 | `server/` | REST `/api/*`、JWT、SSE、内部 gateway policy 接口、`/mcp` server |
| Agent 执行 | `agent/` | goals、planner、worker、mainagent、chat、reporter、retester；norma SDK runtime |
| 调度 | `server/engine.go` 等 | 每个任务一个 planner loop + worker 并发、超时/暂停/drain/admission |
| 双图与数据 | `db/`、`db/migrations/` | PostgreSQL 双图、任务、发现、证据、预算、token、路由、触发器 |
| 守卫/审批 | `guard/`、`intercept/` | PreToolUse/PostToolUse hook、task_scope 检查、拦截规则、审批 |
| 沙箱与出站 | `internal/sandbox/`、`traffic/`、`cmd/artex-gateway/` | Docker 沙箱、录制代理、TUN 透明网关、task_scope allowlist/黑名单/SSRF |
| MCP / Skill / 外部引擎 | `mcphttp/`、`server/`、`internal/clauderunner/`、`internal/strixrunner` | MCP client/server、skill 文件与版本、Claude runner、Strix runner |
| 辅助 | `enrich/`、`evidence/`、`report/`、`notify/`、`selfupdate/`、`llmrec/` | 资产补全、证据、报告、通知、签名更新、LLM 录制 |
| 运维 | `deploy/host/`、`scripts/`、`docs/SERVER-INSTALL.md` | systemd、gateway、firewall、runner compose、备份/升级 |

### 2.2 双图与主循环

- **资产图（全局共享）**：`root_domain / subdomain / ip / service / app / endpoint`，企业归属与 canonical key 由程序计算，Agent 只提交原始信息。
- **探索图（每任务独立）**：`goal / intent / fact / finding / hint`，用 `spawns / derived_from / yields / proves` 等边记录血缘；`exploration_anchors` 把节点锚定到资产，从而形成覆盖度与资产反查。
- **闭环**：goals 拆目标 → planner 读图/证据后生成意图 → worker 领取并执行 → 写 fact/finding/hint/证据 → planner 再规划；mainagent 提供人在环路的 hint/意图；reporter、retester、credential_processor 是按发现/操作触发的专业 Agent。
- **执行保障**：目标/结果通过 DB 持久化，不依赖单个 LLM session；暂停/恢复、超时、自动收尾、并发准入、任务删除归档、触发器/定时任务都在控制面内。

## 3. 当前 Agent 配置（线上只读快照）

全部 10 个 Agent 均为 **enabled / runtime=native / `llm_profile_id=NULL`**。也就是说：没有单独 pin 的模型，统一走 ARTEX 全局 3-profile 池。所有 Agent 的 `web_search=false`；`interactive_shell=true` 的是 planner、mainagent、worker、auto、pentest，其余为 false。每个 Agent 当前只有 1 个 prompt 版本。

| key | 名称 / 角色 | 主要职责 | 工具数 | Skill 可见 | MCP 可见 |
|---|---|---|---:|---:|---|
| `goals` | 目标拆解 | 把渗透任务目标拆解成可验证子目标 | 2 | 1 | 0 |
| `planner` | 规划 | 读图、证据，决定是否补充探索意图 | 21 | 2 | 0 |
| `mainagent` | 主 | 人机接口：把人的意图写成 hint/高优先级 intent | 30 | 2 | 0 |
| `worker` | 执行 | 领取一条意图并执行，把事实/发现写回图 | 19 | 1614 | 0 |
| `auto` | Auto（平台助手） | 管理任务/资产，亦可创建修改 skill、自定义工具、MCP | 48 | 1614 | 2 个（Cairn、CairnLegacy） |
| `asset_mapper` | 资产梳理 | 汇总公网/边界/内网资产关系 | 2 | 1 | 0 |
| `pentest` | 渗透测试 | 独立完成侦察→攻击面→利用→验证→收尾全链 | 17 | 1614 | 0 |
| `reporter` | 报告撰写 | 发现触发，查证据和过程后写/回写 Markdown 报告 | 18 | 0 | 1 个（browser） |
| `retester` | 漏洞复测 | 从漏洞详情手动启动，独立读取原证据并保存复测结论 | 2 | 0 | 0 |
| `credential_processor` | 凭据整理 | 拆分账号/密码/Token/Cookie，仅分析已上报内容；max_turns=1 | 0 | 0 | 0 |

关键工具绑定（来自 `tools.agents`）：

- `claude_code` 原生工具：**worker / planner / mainagent / auto** 可用；不是独立的外部 runner MCP。
- `strix_scan/status/pull/cancel/runs` 原生工具：**worker / auto / pentest** 可用。
- `record_fact`：mainagent / worker；`report_finding`：mainagent / planner / worker / auto / pentest。
- `spawn_task`、任务创建/暂停/恢复、MCP/自定义工具/skill 管理类工具主要绑定给 auto。
- 触发器：当前仅 1 条 enabled trigger（`reporter`，`on_tool_call=true`）；另有定时任务机制，但当前没有 task_schedules 记录。

> Agent 能力设计的关键点：worker 不只能“打”，还把事实、证据和候选发现写回共享图；planner 不执行主体探测但负责方向；mainagent/auto 把人的意图与平台管理动作接入。工具、skill、MCP 的边界由数据库绑定和运行时解析，而不是靠 prompt 约定。

## 4. Skill 库现状（1618 个）

| 项 | 当前值 |
|---|---|
| 总数 / 体积 | **1618** / **458 MB**（`/opt/artex/skills`） |
| 有标准 YAML frontmatter | 1616（`name`/`description` 各 1616；743 个带 `domain=cybersecurity`） |
| 无 frontmatter 的自定义 skill | 2：`auto-pentest-orchestrator`、`auto-pentest-pipeline` |
| 内置 skill | 5：`api-recon`、`claude-code`、`playwright-cli`、`scopesentry`、`strix-pentest` |
| worker / auto / pentest 可见 | **1614** 个各自可见 |
| planner / mainagent | 2 个（含 `claude-code`） |
| goals / asset_mapper | 1 个；reporter / retester / credential_processor：0 |
| 当前全面不可见的 4 个 | 两个新 `auto-pentest-*` + `playwright-cli` + `scopesentry` |
| 主要标签覆盖（示例） | mitre-attack 64、threat-intelligence 57、penetration-testing 55、threat-hunting 53、red-team 43、cloud-security 37、incident-response 36、active-directory 34、api-security 27、owasp 27 … |

- **生命周期能力**：文件树 CRUD/上传、按 Agent 可见性、`SKILL.md` 编辑、版本历史与回滚、skill usage、missing-skill 统计、`mcps:` 门控。前端已接版本历史 UI。
- **规模来源**：2026-12-22 导入 1642 个归档 skill；2026-12-23 清理 31 个正文完全重复副本后为 1616；之后新增 2 个 `auto-pentest-*` → 1618。现存精确正文重复为 0。
- **质量问题（评估重点）**：还有约 136 组 description 相同的候选、114 个 `anthro-offensive-*` 前缀版本和 14 个长中文前缀版本；未按语义阈值自动删，避免误删更完整的版本。**1614 个 skill 对 worker/auto/pentest 同时可见**，实际使用时主要依赖模型自己选择，覆盖率与噪声之间的治理仍需持续做。
- **新增两个编排 skill** 已写入磁盘但**未分配给任何 Agent**（usage=0）。若不经 visibility 授权，agent 不会看到它们。

## 5. 工具与 MCP

- `tools` 表当前 74 条，全部 `kind=builtin` 且 enabled；没有额外的自定义工具记录。主要组：
  - 任务/图/目标：`spawn_task`、`pause_task`、`resume_task`、`list_tasks`、`get_task_graph`、`node_detail`、`graph_overview`、`set_goals`、`add_intent`、`set_constraints` 等；
  - 发现/证据：`report_finding`、`list_findings`、`get_finding_traffic`、`bind_finding_traffic`、`record_intelligence`、`merge_finding_records`、`update_finding_report`；
  - 流量：`traffic_search`、`traffic_get`、`traffic_blob`；
  - 外部引擎：`strix_scan/status/pull/cancel/runs`、`claude_code`；
  - 平台管理：`create_skill`、`create_mcp`、`create_custom_tool`、`set_task_proxy`、任务/代理池、定时任务等。
- **MCP 服务器**（`/api/mcp`，当前 enabled）：

| id | 名称 | 传输 | 工具数 | 当前 Agent 可见性 | 状态 |
|---:|---|---|---:|---|---|
| 1 | ScopeSentry | HTTP | 0 cached | 无 | 已启用但 URL/工具未配置，实际 dormant |
| 2 | browser | stdio | 25 | reporter | 可用（截图/点击/导航等） |
| 4 | Strix | HTTP | 5 | 无直接分配 | 原生 `strix_*` wrapper 已绑定 worker/auto/pentest |
| 5 | Cairn | HTTP | 3（只读） | auto | 只读旧快照 sidecar，`cairn_list/snapshot/stats` |
| 18 | CairnLegacy | SSE | 18 | auto | 旧 Cairn 自主栈（不安全、当前项目 stopped） |

- MCP client 支持 stdio/HTTP/SSE；MCP server `/mcp` 有 token、来源白名单、工具权限、审计。当前 agent_visibility 只配置了上述 server 级可见性，没有 per-tool 过滤条目。
- **能力判断**：Strix 的原生 wrapper 是主路径；Strix MCP server 保留但未直接可见，避免双入口。Cairn sidecar 与 CairnLegacy 是不同系统，名称上已区分。

## 6. 安全与执行边界

### 6.1 已落地边界

- **任务级 task_scope**：任务上下文里，native `Guard` 的 PreToolUse 与自定义 HTTP 工具会对目标 host 做 allowlist 检查；Claude runner 通过 scope-hook endpoint 调用同一校验；透明网关/录制代理也按 sandbox 源身份做 task_scope 检查。任务未登记 scope 时的默认行为是 fail-closed。
- **沙箱**：每个任务在 Docker `artex-sandbox`（172.30.0.0/16，icc=false）内执行；通过 `artex-gateway`（root TUN，172.30.0.1:8788）和 host firewall units 强制隔离；Strix sandbox 已被纳入同一 `artex-sandbox` 并以 label 归属到 task。
- **出站**：SSRF/global egress blacklist/task egress rules 在 gateway；Claude runner 另有 `artex-claude-egress.sh` 的域名 allowlist + 10min 刷新；透明网关的默认 deny 与 scope 规则由 systemd unit 启动时重建。
- **运行隔离**：Claude runner / Strix runner / sidecar 以固定 uid 运行、只读 rootfs、资源/进程限制；runner 之间通过 fixed IP 的 internal 网络访问；`claude_code` 每次 run 只获取短期 MCP token，不拿 ARTEX master/PG DSN。
- **审批/拦截**：guard + intercept 规则 + ask 审批 + LLM fallback judge；证据/流量/发现写入均受权限与审计约束。

### 6.2 必须知道的例外和限制

1. **对话无 task_scope**（`e53637b`）：带 conversation id 的交互对话没有任务允许名单，Bash/WebFetch/自定义 HTTP 工具的 task_scope 检查直接放行（仍经 conversation sandbox、录制代理、SSRF/黑名单）。这是为修复“对话被 hook 阻止”而做的显式取舍；任务内的严格 task_scope 未放宽。
2. **旧 Cairn**：`CairnLegacy` 是 root 运行 Python dispatcher + 本机 Claude CLI worker，绕过 task_scope、沙箱和透明网关；是用户明确接受的安全回滚，不属于加固默认面。`proj_200` 当前 stopped；不要对未授权目标启用。
3. **模型路由不完全等价**：`llm_routing_policies` 表为空、默认 policy 0；当前生效的是 `llm_pool_enabled=true` 的 provider 故障转移链。Agent 级 `llm_profile_id`/任务链均为空，所以都用全局池；`claude_code` 每次调用只固定一个 profile，`runtime=claudecode` 没有 per-run 跨 profile 自动故障转移。任务级 tier routing 有一个“pin 的 profile 不走 routing policy”的历史优先级规则，仍需在配置层避免混用。
4. **单实例**：同一个 PostgreSQL 只允许一个 AR TEX 进程；任务/引擎/裁剪状态主要在进程内，重启恢复依赖持久化。没有控制面多副本 HA。
5. **证据确认语义**：报告写好或 self-report 的 severity high 不等于独立确认；状态、review/retest 的结果需要人工或明确流程确认。

## 7. LLM 路由与外部引擎配置（当前）

- **ARTEX 全局 LLM Profile（3 条）**：
  1. `refuseless-tiny`：`qwen4-35b-abliterated`，active/default，priority 60；
  2. `refuseless-fast`：`deepseek-v4.1-flash-abliterated-fast`，priority 50；
  3. `refuseless-cheap`：`deepseek-v4.1-flash-abliterated`，priority 40。
  - `llm_pool_enabled=true`；`llm_pool_bind_fallback=false`；所有 agent 未绑定；没有 `llm_routing_policies` 记录。有效链为 **Qwen → DeepSeek Fast → DeepSeek**（provider 故障/冷却时切换）。
- **Strix runner**：`STRIX_LLM_QUICK=qwen`、`STRIX_LLM_STANDARD=deepseek-v4.1-flash-abliterated-fast`、`STRIX_LLM_DEEP=deepseek-v4.1-flash-abliterated`。这三种模式与 ARTEX 三 profile 同序。
- **Claude Code CLI**：2026-12-23 起，全局 `/root/.claude/settings.json` 映射 default/opus→Qwen、sonnet→DeepSeek Fast、haiku→DeepSeek；`claude_code` 走 ARTEX 自己的 profile 解析（当前任务无 pin 时用 global active Qwen）。自动 resume 旧 runner session 已禁用，每次 run 独立 HOME/workspace；成功才写 session 映射。
- **旧 Cairn 旧路由**：2026-12-23 去掉 GLM/Kimi，旧 `config/refuseless.yaml` 只保留 tiny/fast/cheap；bootstrap/reason/explore/controller 统一的 fallback 顺序为 `tiny→fast→cheap`；`cairn-go init` 生成 `worker-tiny/worker-fast/worker-cheap` 三档。旧 Strix 配置为 default=tiny、standard=fast、deep=cheap。旧 Cairn 的升级是“任务失败次数升档”，并非 ARTEX pool 的 per-call provider 切换。
- **成本账本**：`llm_usage` 记录 provider/agent/engine 级 tokens、USD、profile、run/intent 等；model pool、routing policy、Claude/Strix 成本统一入账。`llm_routing_policies` 和 `llm_routing_state` 表已存在但当前没有启用任何 policy。

## 8. 数据、证据与运行面

- 12 个版本化 migration，覆盖：baseline、agent runtime、MCP gateway、cost ledger、routing、task budget、finding source、Strix、Claude runtime、Cairn import、T6.1 defaults、trigger reliability。
- 核心表：任务/探索图/资产图、findings（含 source/case/retest/report 分支）、traffic 与证据原文、LLM usage、API token、MCP 工具缓存、触发器/定时任务、备份/恢复状态。
- 发现工作流：report_finding → 候选/分组/去重建议 → case review → 复测 → 报告；证据与流量可按 finding 关联；finding 严重度是模型/流程输入，不等于已验证。
- 附加能力：任务文件浏览器/工作空间、coverage graph、工作流轨迹搜索、模型用量/成本界面、系统设置、备份恢复、签名更新。
- **当前线上拓扑**：控制面、gateway、PostgreSQL 是 host systemd（`/opt/artex` 等）；4 个 Docker runner/sidecar 在 `/opt/artex-runners`；防火墙/egress 规则由专用 systemd unit 维护；浏览器经 Mac SSH 隧道访问 8787。详见 [SERVER-INSTALL.md](./SERVER-INSTALL.md)。

## 9. 能力矩阵

| 能力 | 状态 | 说明 / 证据 |
|---|---|---|
| 目标拆解、意图、任务并发与回收 | ✅ 已实现 | 10 Agent、Engine、DB 图状态、失败/超时/暂停 |
| 资产图 + 探索图 + 覆盖度 | ✅ 已实现 | `exploration_anchors`、coverage API、`coverage=5/7` 实跑样例 |
| 原生工具执行（74 个） | ✅ 已实现 | 全部 enabled；按 `tools.agents` 过滤 |
| Web 控制台/API/SSE | ✅ 已实现 | 32 页面、认证、设置、任务/发现/资产/系统 |
| MCP client + server | ✅ 已实现 | 5 server；token、scope、来源白名单、审计 |
| Skill 库/版本/可见性 | ✅ 有实现；⚠️ 数据治理 | 1618 个；精确重复已清；近重复+可见性仍需整理 |
| Docker 沙箱/录制代理/透明网关 | ✅ 对任务强制 | 任务范围的 allowlist/SSRF/黑名单；host firewall units |
| Claude Code 能力委托 | ✅ 可用 | `claude_code` 工具；独立 runner；每次 profile 固定；无自动跨 profile failover |
| Strix 扫描编排 | ✅ 可用 | native `strix_*`；per-mode模型；任务范围 egress；MCP server未直接分配 |
| Cairn 只读迁移 | ✅ 可用 | 3 个读取工具，只读快照 |
| 旧 Cairn 自主扫描 | ⚠️ 已恢复但高风险 | root worker，绕过 scope/sandbox；project stopped；非默认安全基线 |
| 自动报告/复测/凭据整理 | ✅ 工具已接；数据仍需审 | reporter/retester/credential_processor 已启用 |
| 模型路由/成本/预算 | ✅ 主体已实现 | 3-profile pool、usage USD、预算字段；policy 表未启用 |
| 签名更新/备份/版本回滚 | ✅ 已实现 | 需按 [UPGRADE-MATRIX.md](./UPGRADE-MATRIX.md)；live 0.3.49-dev hotfix |
| 合规多租户/强隔离 | ❌ 不能宣称 | 单实例、对话 scope 豁免、旧 Cairn 回滚链、海量共享 skill |

## 10. 结论与下一步（按优先级）

1. **把安全边界讲清楚并固定**：旧 Cairn 保持默认 stopped；对话 `task_scope` 豁免要有审计和限权；不要把该部署标为合规多租户。
2. **整理 Skill**：对剩余 136 组同 description / 114 个前缀候选做人工/语义审阅；给新 `auto-pentest-*` 决定是否授权；不要把 1614 个 skill 无差别当“高能力”指标。
3. **统一路由语义**：当前三套引擎都只用 AR TEX 三条模型，但旧 Cairn 是失败升档、Claude Code 是单 profile、ARTEX pool 是 provider failover；若需要真正统一，应补 `claude_code`/Strix 的 per-run failover，而不是只改模型名。`llm_routing_policies` 已实现但尚未配置。
4. **MCP 收敛**：ScopeSentry 要么配置 URL/工具并授权，要么删除/禁用；Strix MCP server 与 native `strix_*` 保留单一主路径；Cairn/CairnLegacy 的工具命名已区分。
5. **验证能力而非热度**：finding high/pending 与“已确认”分离；对 #6 等 finding 要求最小可复现证据/复测；用 task_scope + 成功复现作为出口标准。
6. **持续回归**：当前 300 个测试文件覆盖广，但整链路仍需在真实 runner/沙箱上做端到端 smoke（工具授权、scope 阻断、gateway、成本入账、备份恢复）。

---
*本次重写的数据依据：仓库当前文件/迁移/路由、线上 `/api/agents`、`/api/skills`、各 agent visibility、`/api/mcp`、`/api/llm/profiles`、`/api/llm/pool`、PostgreSQL `agents/tools/agent_skill_visibility/agent_visibility`。动态数值是 2026-12-23 17:52 CST 的快照，会随运行变化。*
