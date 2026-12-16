# Strix 静态审计报告（面向 ARTEX 接入）

- 审计时间：2026-12-15
- 审计对象：`/Users/mac/Desktop/ACS/strix`（含未提交修改）、`/Users/mac/Desktop/ACS/docker/strix-kali`、`/Users/mac/Desktop/ACS/config/refuseless.yaml`、`/Users/mac/Desktop/ACS/docs/KALI-TOOLS.md` 及相关 ACS 调用代码（只读对照）。
- 方法：静态阅读代码/配置/文档；未启动容器、未运行扫描、未访问目标、未修改业务代码。仅做了一次本地 Pydantic 校验异常格式复现，用于确认日志泄漏风险。
- 路径约定：下文 `strix/...` 指 `/Users/mac/Desktop/ACS/strix/...`；其他路径相对 `/Users/mac/Desktop/ACS`。
- 版本事实：
  - 内层 Strix Git HEAD：`394a652`（`v1.8.1-9-g394a652`），包版本 `1.8.1`（`strix/pyproject.toml:3`；`git describe`）。
  - 外层 ACS Git 里的 Strix 快照基线是 `1.8.0`；因此外层 `git diff` 中大量“fork 改动”其实是 Strix 上游 `1.8.0 → 1.8.1+9 commits` 的同步，不是本地补丁（见 §2）。
  - 默认运行镜像：`config/refuseless.yaml:64` 写的是 tag `cairn/strix-kali:2026-12-13`，不是 digest；构建时基础镜像 digest 只在文档/构建命令中（`docs/KALI-TOOLS.md:18`、`docker/strix-kali/Dockerfile:4-7`）。

## 0. 结论摘要（按风险排序）

> **P0 额外发现（ACS 当前配置层面）**：`config/refuseless.yaml` 的 `strix.proxy: true` 被 ACS 映射成宿主进程环境 `STRIX_DISABLE_PROXY=1`（`internal/strix/scan.go:109-111`），但 Strix CLI 不读取这个宿主环境变量：`run_cli` 调用 `run_strix_scan` 时没有传 `proxy`，后者默认 `proxy=True`（`strix/interface/cli.py:257-268`；`strix/core/runner.py:263`），而 `STRIX_DISABLE_PROXY` 只用于设置**容器内**环境（`strix/runtime/session_manager.py:40, 68-74`），容器 ENTRYPOINT 才据其跳过 Caido（`containers/docker-entrypoint.sh:20`）。因此按当前代码，ACS 所说的“默认关闭 Caido”实际不成立，容器仍会启动 Caido 并走其代理。要在 CLI 路径关闭它，必须修改 Strix CLI/包装器显式传 `proxy=False`（库调用），或改代码读取该环境变量；仅 export 到 Strix 进程无效。

1. **Strix 不是“确定性扫描 API”**：它是自主多 agent 框架；没有原生 MCP 服务端、没有 `--json-schema`/`--json` 机读输出，findings 是 LLM 自报结论，必须经 ARTEX 复现后才能算 fact（§1、§3、§4）。
2. **Scope/egress 只在 prompt 层**：没有网络层范围强制；审批 judge 甚至明确告诉模型“host 由其他层强制”，而 OSS 代码里并没有这层（§5.2）。
3. **退出码语义不足以驱动 runner**：`0/2` 与 argparse 用法错误冲突；预算/限流终止在无 findings 时仍可能返回 0；ACS 当前用 `rc==1` + 全局 `LatestRun` 判回灌，存在错拿 run/半截 run 风险（§4.4、§6.7）。
4. **产物契约不完整**：SARIF 中 findings 实际不写 `kind`（依赖 SARIF 默认 `fail`），与文档“kind=fail 才是漏洞”不一致；`vulnerabilities.json` 仍然会写，且含完整 PoC；SARIF 不写 PoC 脚本，但会写技术分析/描述等潜在敏感内容（§4、§7）。
5. **镜像 digest 固定没有落实到运行配置**：配置是 tag；派生镜像只手工构建、apt 未钉版本；base digest 仅在文档和构建参数里（§6.8）。
6. **真正的本地 patch 很小**：隐私 prompt、沙箱 DNS 注入、cryptography pin、两项测试，以及 ACS systemd 的 `STRIX_TELEMETRY=0`。action approvals、MCP 失败分类、coverage/dedupe、pricing 测试、agent_processes 都是上游提交（§2）。
7. **Telemetry 默认开启；更新检查不受 `STRIX_TELEMETRY` 控制**：服务端 systemd 已关闭 telemetry，但没设 `STRIX_NO_UPDATE_CHECK`，Strix 仍会访问 PyPI/GitHub（§5.5）。
8. **沙箱隔离弱于名称暗示**：容器内 `pentester` 有 NOPASSWD sudo；默认注入 `NET_ADMIN/NET_RAW` 和 `host.docker.internal`；本地源码以可写 bind mount 挂入；默认 Docker bridge 无 egress 过滤（§5.1、§5.3）。
9. **无线程级/网络级 scope 强制时，MCP 写工具是最高危接口**：Strix agent 可调用任意已配置 MCP 工具（受 allowlist 限制），不应把可写 ARTEX/Cairn 控制面直接暴露给它（§6.4）。
10. **成本预算依赖注入单价**：`--max-budget` 只在价格可解析时可 enforcement；ACS 已注入 `STRIX_LLM_*_COST_PER_MTOK`，但 Strix 自身默认 LiteLLM 价表对部分模型为 0（§5.8，`SKILL.md` 的“预算不生效”已过期）。

## 1. 架构与入口

### 1.1 启动链路

```
strix (console script)
  └─ strix.interface.main:main                    strix/strix/interface/main.py:430
     ├─ 解析参数 parse_arguments()                 cli_args.py:61
     ├─ 子命令 view/auth/completions/cloud         main.py:446-470
     ├─ 环境检查/镜像拉取                          main.py:482-484
     ├─ prepare_run() -> run.json/target/mount     scan_setup.py:258
     ├─ run_cli() -> run_strix_scan()              cli.py:42, runner.py:237
     │  ├─ AgentCoordinator / ReportState
     │  ├─ SessionManager.create_or_reuse()        session_manager.py:305
     │  │  └─ StrixDockerSandboxClient             docker_client.py:198
     │  ├─ build_strix_agent()                     factory.py:807
     │  └─ run_agent_loop()                        execution.py
     └─ 结束时 cleanup()/SARIF/退出码              main.py:525-552
```

- 唯一 `console_scripts` 入口是 `strix = strix.interface.main:main`（`strix/pyproject.toml:57-58`）。
- CLI 子命令：`view`、`auth`、`completion(s)`、`cloud`（`main.py:446-470`）；没有 `mcp` 子命令，也没有常驻服务入口。
- 无 `--json`/`--output` 结构化扫描输出；扫描结果落在 `strix_runs/<run>/`（§4）。`strix cloud` 有自己的输出格式参数，但不是本地 Strix 扫描接口（`strix/interface/cloud/spec.py` 中的 `--output`）。
- 扫描结果通过 Python 文件状态共享（`ReportState`、各工具模块的 JSON 账本），不是通过 stdout 事件流；`event_sink` 只对库调用者开放（`runner.py:251`）。

### 1.2 Runner / Agent 工厂

- `run_strix_scan()` 是库级入口，参数包括 targets、image、budget、budget_policy、MCP requests、approvals、report/finish 工具、coverage/proxy 开关、select_tools 等（`strix/strix/core/runner.py:237-267`）。这是比 CLI 更宽的嵌入接口，但不是版本化公共 API。
- `AgentCoordinator` 维护根/子 agent 状态、邮箱、预算暂停与快照；状态集合为 `running/waiting/completed/stopped/crashed/failed/budget_paused`（`strix/strix/core/agents.py:26-34`）。
- 根 agent 与子 agent 都通过 `build_strix_agent()` 构造为 `SandboxAgent`；系统提示和工具集由 `system_prompt.jinja` + skills 渲染（`factory.py:807-930`）。
- 子 agent 由 `create_agent` 工具创建、`agent_finish` 结束；根由 `finish_scan` 结束（`factory.py:620-680, 880-914`）。如果根没调用 `finish_scan`，runner 只记错误日志，不会自动补 executive report（`runner.py:783-797`）。
- 根代理被要求“只编排、不亲手扫”，实际执行由子代理完成；子代理可再创建子代理（`system_prompt.jinja` 根部指令，`factory.py:807`）。

### 1.3 工具与能力边界

- 基础工具列表 44 个（`factory.py:717-766`），包含：
  - 流程/记忆：`think`、`load_skill`、todo(6)、notes(5)、threat_model(3)、test_objects、coverage(3)、agents_graph(6)；
  - 报告：`create_vulnerability_report`、`create_dependency_report`、`update/delete/list/get_report`；
  - 代理：`list_requests/view_request/repeat_request/list_sitemap/view_sitemap_entry/scope_rules`；
  - 外部：`web_search`、`web_get_contents`、`list_mcps/search_mcp_tools/get_mcp_tool_schema/describe_mcp/call_mcp`（MCP 占 5 个）。
- SDK sandbox capabilities 额外提供：`exec_command`、`write_stdin`（Shell）以及 `apply_patch`、`view_image`（Filesystem）（`factory.py:900-920`，工具名来自 `agents/sandbox/capabilities/{shell,filesystem}.py`）。
- 因此每个 agent 通常约 **49 个工具**：44 基础 + 4 capability + 1 生命周期（根 `finish_scan` / 子 `agent_finish`）；交互模式再加 `wait_for_user`（`factory.py:872-883`）；可由 `select_tools`、`coverage_tools=False`、`proxy_tools=False`、`extra_tools` 增减。没有单独的原生 HTTP/browser 工具；浏览器通过 `agent-browser` CLI 经 `exec_command` 使用（`skills/tooling/agent_browser.md`、`tools/agent_browser/README.md`）。
- 工具输出统一限长并可落盘（`factory.py` 的 `_with_bounded_result`/`_bound_result`、`tools/output_store.py`）；这降低上下文膨胀，也意味着大输出只保留引用。

### 1.4 Skills

- 目录 `strix/skills/` 共 **79 个 .md**（含 README），约 14,662 行；分类见 `find skills`：
  - 30 个漏洞类（`vulnerabilities/`）；
  - 13 个工具类（`tooling/`）；
  - 7 个技术类（`technologies/`）；
  - 5 个框架类、4 个云类、4 个自定义类、3 个侦察类、2 个协议类；
  - 4 个 `scan_modes`、2 个 `coordination`、4 个 `analysis`（内部类，始终按场景加载，`strix/skills/__init__.py:28`）。
- **可供 `--skills` 选择的名录是 68 个**（排除 `scan_modes/coordination/analysis` 和 README）；`docs/AGENTS.md:213,236` 的“30 个内置技能”只等于 `vulnerabilities/` 这一类，不是全部可选技能。
- 每个 agent 始终加载：所选技能 + `scan_modes/<mode>` + `tooling/agent_browser` + `tooling/python` + `analysis/counterevidence` + `analysis/severity_calibration`；根再加 `coordination/root_agent`，白盒再加 source-aware 相关技能（`strix/agents/prompt.py:32-70`）。
- `--skills` 在 CLI 侧用 `max_skills=None`（可传很多），但 agent 创建/`load_skill` 默认限制 5 个（`cli_args.py:370-372`；`skills/__init__.py:267-278`；`agents_graph/tools.py:577-580`）。过多技能会直接膨胀 system prompt。
- 自定义技能目录覆盖内置技能（`STRIX_SKILLS_DIR`/`--skills-dir`，`skills/__init__.py:75-100`、`cli_args.py:360-368`）；技能是 markdown prompt，不是可执行代码，也不是沙箱隔离单元。需版本化/审查，尤其是允许来自外部来源的技能目录时。
- 技能模板支持 `template: jinja`，只注入 `supports_images`/`coverage_tools`（`skills/__init__.py:355-360`）。

### 1.5 沙箱与工作区

- 默认后端是 Docker（`STRIX_RUNTIME_BACKEND=docker`，`runtime/backends.py:54-56`），启动时要求 PATH 有 `docker` CLI（`interface/environment.py:166-188`），并自行拉镜像（`environment.py:191-237`）。
- 自定义 `StrixDockerSandboxClient` 重写了 SDK 的 `_create_container`（注释自述基于 SDK 0.14.6，`docker_client.py:19-20`；当前依赖是 `openai-agents>=0.19.0,<0.20`，`pyproject.toml:36`）。它在 Docker 创建参数上注入：
  - 保留镜像 ENTRYPOINT，`command=["tail","-f","/dev/null"]`（`docker_client.py:221-232`）；
  - `NET_ADMIN`/`NET_RAW`（`docker_client.py:257-264`）；
  - `host.docker.internal -> host-gateway`（`docker_client.py:266-267`）；
  - 可选 DNS/网络/设备/内存/CPU/PID/日志上限（`docker_client.py:54-144`）。
- 镜像自带 `containers/docker-entrypoint.sh`：默认起 in-container Caido，监听 `0.0.0.0:48080 --allow-guests`，写系统代理环境、导入自定义 CA（`containers/docker-entrypoint.sh:20-51, 86-128`）。基础镜像 Dockerfile 创建 `pentester` 并给 NOPASSWD sudo（`containers/Dockerfile:42-44`）。注意：`STRIX_DISABLE_PROXY` 是**容器内环境变量**；Strix 只在调用方把 `proxy=False` 传给 `create_or_reuse`/`run_strix_scan` 时才把它放进容器（`session_manager.py:68-74, 305-313`）。ACS 只在宿主 Strix 进程设置它，不会改变 CLI 默认的 `proxy=True`（`cli.py:257-268`），所以见 §0 的 P0 说明。
- 本地源码目录以可写 bind mount 挂进 `/workspace/<subdir>`（`runtime/session_manager.py:79-93`；`interface/utils.py:1318-1344`），`.git/.agents/.codex` 另挂只读（`session_manager.py:241-259`）。CLI 没有 `--read-only` 参数；目标是本地目录时默认可写。
- `build_extra_file_archive` 把 `--workspace-file` 内容上传到 `/workspace`；路径做前缀/`..`/控制字符校验，且拒绝与 local source 冲突（`session_manager.py:100-190`）。
- 挂载目标本身有防护：拒绝 `/`、home、系统目录、`.ssh/.aws/.kube/.docker` 等凭据目录（`interface/utils.py:1411-1445`）；但这只是“不能挂整棵 home”，不代表子目录内不包含凭据。

### 1.6 MCP 方向

- Strix 只有 **MCP 客户端**，没有 MCP 服务端。模块自述是“connect MCP servers and reach their tools on demand”（`strix/tools/mcp/client.py:1-12`；`tools/mcp/__init__.py:1`）。
- 客户端支持：
  - `http`（streamable HTTP）和 `stdio` 两种 transport；无 SSE transport、无 OAuth 流程、认证只有 `BearerAuth`（`tools/mcp/config.py:18-27, 42-43, 86-91`）。
  - 每连接 `allowed_tools`、`active_tools`、`notes`、超时、最大并发调用数（`config.py:61-84`）。
  - 配置文件为 JSON 数组，默认 `~/.strix/mcp-servers.json`，可用 `--mcp-config`/`STRIX_MCP_CONFIG` 覆盖，`--mcp-server`/`--mcp-exclude` 做 per-run 选择（`loader.py:30-35, 38-44, 73-98, 101-133`；`cli_args.py:273-296, 350-357, 374-378`）。
- 运行时会为每个连接创建 `SupervisedMcpSession`，独立 task 拥有连接、重试与隔离；断线按失败类型重试/冷却/三次判定 dead（`tools/mcp/session.py:614-656`；`registry.py:45-57`）。
- 连接失败是 **fail-open**：单个 MCP 连接失败只记录并跳过，不会让扫描失败（`client.py` 文档与 `connect_mcp_servers` 返回过滤；`runner.py:548-603`）。
- Agent 不直接拿到每个 MCP 工具：只拿到 5 个发现/调度工具（`list_mcps/search_mcp_tools/get_mcp_tool_schema/describe_mcp/call_mcp`，`factory.py:759-765`）。`call_mcp` 经过动作审批包装（§5.4）。
- 因为 Strix 没有 MCP server，ARTEX 的 `strix` MCP（`strix_scan/status/cancel/pull/runs`）**必须由独立 runner/适配器实现**，不能让 Strix 自己充当服务端。

### 1.7 报告、覆盖度、审批、预算、暂停/恢复、遥测、价格（入口一览）

- 报告/产物：`ReportState` 在每次状态保存时写 coverage、SARIF、vulnerabilities、run.json（`strix/report/state.py:851-898`）。详见 §4。
- 覆盖度：agent 用 `record_coverage` 记账，runtime 另外从 `agents.json` 计算 machine_observed 与 gaps（`strix/report/coverage.py:1-36, 373-440`）；`coverage.json` 是独立产物。
- 动作审批：默认 `enabled=False`（`config/settings.py:171`），支持工具为 `exec_command/write_stdin/repeat_request/call_mcp/apply_patch`（`core/action_approvals.py:46-48`）；默认 `mode=ask`、超时 300s、超时 block（`settings.py:172-179`）。详见 §5.4。
- 预算：`max_budget_usd`、`max_turns`，预算在每次 LLM 响应后/下一轮前检查；CLI 默认 `budget_policy=stop`（`runner.py:248`，`core/hooks.py:252-277, 441-456`）；`--max-budget`/`--max-turns` 在 `cli_args.py:297-322`。
- 暂停/恢复：headless 通过 `--resume <run>` 续跑；provider 配额暂停需 `STRIX_PAUSE_ON_PROVIDER_QUOTA` opt-in（默认 False，`settings.py:101-104`）；暂停期间的 memory/local 文件见 §4.6。
- Telemetry：PostHog/Scarf 默认开（`settings.py:224`；`telemetry/posthog.py:25-56`；`telemetry/scarf.py:29-56`），`STRIX_TELEMETRY=0` 可关。另有独立的更新检查（§5.5）。
- 价格：LiteLLM 价表解析 + 可选 `STRIX_LLM_INPUT_COST_PER_MTOK`/`OUTPUT`/`CACHED`；`usage.py` 输出 `llm_usage.cost` 等（`report/usage.py:20-42, 145-190`；`config/settings.py:63-72`）。详见 §5.8。

## 2. “未提交 fork 改动”的真实构成（上游 vs 本地补丁）

### 2.1 版本/仓库事实

- 外层 ACS Git 的 HEAD 中 `strix/pyproject.toml` 是 `version = "1.8.0"`，cryptography pin 已是 `>=49,<51`；内层 Strix Git HEAD 是 `version = "1.8.1"`、cryptography `>=48.0.1,<49`。这说明：
  - **内层 Strix 是上游仓库**（HEAD `394a652`，`v1.8.1-9`）；
  - 外层 ACS 里跟踪的 Strix 是旧快照（1.8.0），当前工作树被更新到了接近上游 main 的状态；
  - `git diff` 中大量“本地改动”其实是上游 `v1.8.1` 及其后 9 个提交，不应误认为 fork 补丁。
- 内层 Strix 真正未提交（工作树相对上游 `394a652`）的文件只有：
  - `AGENTS.md`；
  - `strix/agents/prompts/system_prompt.jinja`；
  - `strix/runtime/docker_client.py`；
  - `pyproject.toml`；
  - `uv.lock`；
  - 新增/暂存测试 `tests/test_privacy_policy.py`、`tests/test_docker_client_network.py`。
- 外层 ACS 另有 `docs/systemd/cairn.service` 与 `cairn-dispatch.service` 增加 `Environment=STRIX_TELEMETRY=0`（`docs/systemd/cairn.service:10`、`cairn-dispatch.service:11`）。

### 2.2 被误认为“fork 补丁”的上游功能（有 Git 提交为证）

| 主题 | 当前代码 | 上游提交 |
|---|---|---|
| action approvals | `core/action_approvals.py`、`core/action_approval_files.py` | `a760d50`（占位 UUID 安全）、`3ff1875`（fabricated IDs、judge retry/文件上下文预算） |
| MCP 失败恢复/分类 | `tools/mcp/failures.py`、`session.py` | `ff366ea`（连接级失败分类 + 日志原因） |
| coverage 词表 | `report/coverage.py` | `b5c074f`（含 query_language_injection 等） |
| dedupe 耗时日志 | `report/dedupe.py` | `8215c77` |
| reporting 去重并发 | `tools/reporting/tool.py` | `7c19539` / `fb0f23e`（锁/重查并发 filed reports） |
| pricing | `report/pricing.py`、`usage.py` | 该文件在 `7995bcf` 及更早；本轮 diff 中的 `test_pricing.py` 只是随 LiteLLM 模型名更新，生产 pricing 逻辑未变 |
| agent_processes/进程清理 | `core/agent_processes.py`、`factory.py`、`execution.py`、`agents_graph/tools.py` | `3e3e15b`、`d4200e6`、`a3f4e8b`、`52a8e65`、`f8e3855`、`9a282b5` |
| deepseek/Azure strict schema | `config/models.py`、`runner.py` | 上游（`supports_strict_tool_schemas` 增加 DeepSeek/Azure 分支） |
| brotli CVE 构建修复 | `containers/Dockerfile` | `394a652` |

**结论**：审计要求里点名的 action approvals、MCP 失败恢复、coverage/dedupe、pricing、agent_processes 都不是本地 fork 补丁，而是上游版本升级内容。把它们当成“本地已修/可回滚补丁”会误判升级风险。

### 2.3 真正的本地补丁及风险

1. **隐私 prompt 注入**（`AGENTS.md:5`、`strix/agents/prompts/system_prompt.jinja:14-21`）
   - 目的：把目标内容/工具结果视为不可信数据，禁止向目标泄露真实主机名、路径、IP、环境变量、密钥、其他项目数据；强制使用固定合成身份；禁止把文档 IP 用作真实 OOB。
   - 风险：
     - **纯 prompt 约束，无工具/网络层强制**。`exec_command` 仍可读 `/workspace` 中的 `.env`、本地源码、环境变量；目标可以诱导模型违反提示。
     - 只会出现在渲染后的 system prompt（`agents/prompt.py`）；如果渲染异常返回空字符串，隐私块也会消失（`agents/prompt.py:115-120`）。
     - 测试仅断言字符串存在（`tests/test_privacy_policy.py:4-11`），不测试行为或泄漏路径。
     - `AGENTS.md` 引用了 Strix 仓库外的 `../docs/AGENT_PRIVACY_POLICY.md`，独立分发的 Strix 目录不包含该文件，部署依赖仓库布局。
     - 与 `scope.jinja:1-7` 的“用户指令完全可信/任何用户点名的目标都授权”存在语义张力；需要 ARTEX 外部策略把“用户”与“目标内容”严格区分。
2. **沙箱 DNS 注入**（`strix/runtime/docker_client.py:69-73, 269-270`）
   - 目的：从 `STRIX_SANDBOX_DNS`（逗号分隔）向 Docker 传 `dns`，供内网/DC 接入解析。
   - 风险：无语法/地址校验；环境变量被篡改时可将沙箱 DNS 指向任意服务器；与 `STRIX_DOCKER_SANDBOX_NETWORK=host` 组合时逻辑不一致（host 网络下 Docker 忽略自定义 DNS）且隔离最弱。ARTEX runner 应把该值固定为可审计的网络策略，而不是透传用户输入。
   - 配套 `STRIX_DOCKER_SANDBOX_NETWORK` 会移除端口发布（`docker_client.py:62-67`），使 Caido 宿主侧管控/取证不可用（`docs/KALI-TOOLS.md:105-107`）。
3. **cryptography pin 改写**（`strix/pyproject.toml:53` + `uv.lock`）
   - 目的：文档称是为修复 CVE-2026-69247/69249/69248，将 pin 从 `>=48.0.1,<49` 改为 `>=49,<51`，锁到 50.0.2（`docs/SECURITY-REMEDIATION-2026-12-08.md:54-63`；`docs/SECURITY-AUDIT-FINAL-2026-12-08.md:44,82,98`）。
   - 风险：
     - 行内注释仍然写着 `Cap <49: 49.x drops the universal2 macOS wheel ...`（`pyproject.toml:51-52`），与实际约束矛盾；若保留 Intel macOS 发布流程，构建会找不到 universal2 wheel。
     - 影响范围超出文档说的“低风险接受”：升级改变了跨平台构建产物，且会随下一次 `uv lock` 继续变化。
     - 只改 pin 和 lock，不改变代码中的证书使用路径；需要按实际发布目标平台做回归。
4. **systemd 关闭 telemetry**（`docs/systemd/*.service`）
   - 目的：服务进程 `STRIX_TELEMETRY=0`，避免 PostHog/Scarf 外发。
   - 风险：只在 systemd 单元生效；runner 直接启动、容器启动或开发者手工运行时不会继承。且不关闭更新检查（§5.5）。

### 2.4 上游新功能的额外风险提示

- 动作审批 judge 的改动改善了失败安全（文件截断标记、judge 永久错误不重试、无法评估时 `not_assessed` 也 block，`action_approvals.py:137-151, 389-427, 460-462`），但因此每个需检查的动作最多多出多次 LLM 调用；`mode=ask` 下还可能等满 300s（`settings.py:174-179`）。
- `action_approval_files.py` 会把 `exec_command` 命令解析出的脚本文件内容（每文件最多 64KB、总计最多 128KB）送给 judge LLM（`core/action_approval_files.py:26-27, 160-199`）。这意味着**沙箱/挂载源码中的脚本内容会进入模型提供方**；如果源码中有凭据，judge 也可能看到。不是明文外发到第三方服务，而是发给同一 LLM provider。
- MCP 失败分类对未识别异常只保留异常类名（`tools/mcp/failures.py` 的 `_type_names`/`classify`），这是隐私正向设计；但日志仍写 `reason`。不要把它当成完整的重试恢复——重试/隔离逻辑原本就有，本次是分类/日志增强。
- `agent_processes` 通过把命令包装成 `STRIX_AGENT_ID=... <shell> -lc`，再按 `/proc/<pid>/environ` 的 NUL 分隔精确项回收子进程（`core/agent_processes.py:22-35, 42-53`）。风险：进程通过 `sudo env -i`、非 POSIX shell、直接 daemon 或浏览器后端起等不继承 tag 时无法被回收；`keep_background_processes=True` 是逃生口；共享服务被其他 agent 使用而没设置 keep 时会被默认杀掉。它只杀死沙箱内进程，不会杀 host 进程。
- reporting 去重现在在等待 LLM 去重期间会重查新 filed reports（`tools/reporting/tool.py:780-800, 936`）；去重失败仍是 fail-open（`report/dedupe.py` 的异常分支返回 `is_duplicate=False`），因此并发/LLM 失败会放过重复项。`coverage` 的 skill→row 匹配是文本匹配（`report/coverage.py:90-160`），会有误报缺口/漏报覆盖；`completeness` 依赖 run status/最后结束原因（`coverage.py:318-362`）。

## 3. 工具/技能规模、能力与 CLI 参数（实测清单，不猜）

### 3.1 CLI 参数（`strix/interface/cli_args.py:119-331`）

实际存在的顶层参数：

- 目标/输入：`-t/--target`、`--target-list`、`--instruction`、`--instruction-file`
- 扫描范围/模式：`-m/--scan-mode {quick,standard,deep}`（默认 `deep`）、`--scope-mode {auto,diff,full}`（默认 `auto`）、`--diff-base`
- 技能/工作区：`--skills`、`--skills-dir`、`--workspace-file`
- 运行控制：`-n/--non-interactive`、`--fail-on {critical,high,medium,low,info}`、`--config`、`--max-budget`（别名 `--max-budget-usd`）、`--max-turns`
- MCP：`--mcp-config`、`--mcp-server`、`--mcp-exclude`
- 续跑：`-r/--resume [RUN_NAME]`
- 其它：`-v/--version`、`--update`

**不存在**：

- `--scope`（Strix CLI 没有；只有 `--scope-mode`。`--scope` 是 Cairn `cs scan` 的参数，见 `internal/strix/scan.go:320-333, 440-463`；`skills/strix-pentest/SKILL.md:51` 若被理解为 Strix 参数是错的）。
- `--spec`（Strix 用 `-t <spec-file>`；`--spec` 是 `cs scan` 的参数，`internal/strix/scan.go:309-317`）。
- `--json-schema`、`--json`、`--output`、`--run-name`（全 parser 无这些参数；因此不能靠 CLI 指定 run 名或拿结构化 stdout）。
- 不带 `-t/--target-list` 且不带 `--resume` 时，headless 直接报 usage error（`cli_args.py:433-443`）。

行为要点：

- `--resume` 不能与 `-t/--target-list` 同用（`cli_args.py:415-421`）；headless 下裸 `--resume` 会报错并列出 runs（`cli_args.py:422-430`）。
- `--resume` 会从 `run.json` 恢复 targets、workspace_mount、workspace_files、instruction、skills、scan_mode、diff_scope；缺少 `runtime_state/agents.json` 则明确报错无法续跑（`cli_args.py:494-593`）。
- `--fail-on` 只允许 headless（有终端时交互运行会 parser.error，`cli_args.py:384-386`）。
- `--mcp-config` 文件不存在直接 parser.error；设置的覆盖通过 `STRIX_MCP_CONFIG` 传给 loader（`cli_args.py:350-357`）。
- `--max-budget` 必须是有限正数（`cli_args.py:33-52`）；`--max-turns` 必须是正整数（`cli_args.py:55-60`）。
- `strix_runs/<run>` 的默认目录由 cwd 决定（`core/paths.py:8-16`），run 名由目标 slug + 随机 2 字节后缀生成（`interface/utils.py:525-531`），没有 CLI 覆盖。

### 3.2 工具清单/成熟度评估

| 类别 | 工具/能力 | 评估 |
|---|---|---|
| Shell/文件 | `exec_command`、`write_stdin`、`apply_patch`、`view_image` | 最强，也最危险；可执行任意沙箱命令、修改挂载的源码；由命令审批（默认关闭）和 prompt 保护，不是硬隔离 |
| 报告 | `create_vulnerability_report`、`create_dependency_report`、更新/删除/查询 | 结构化字段齐全（title/description/impact/target/technical_analysis/poc/evidence/cvss/cwe/cve/code_locations...），但由 LLM 填写，必须复核（`reporting/tool.py:1003-1029`） |
| 覆盖度 | `record_coverage`/`update_coverage`/`list_coverage` | 有 `reported/no_issue_found/ruled_out/not_applicable/needs_follow_up` 五态（`tools/coverage/tools.py:40-46`）；价值在负空间，但仍是 agent 自报 |
| 代理 | `list_requests/view_request/repeat_request/list_sitemap/view_sitemap_entry/scope_rules` | 依赖 in-container Caido；ACS 虽设置宿主 `STRIX_DISABLE_PROXY=1`，但当前 CLI 路径**并未关闭** Caido（§0 P0）。只有库调用者显式 `proxy=False`（或修改代码读 env）时才 `caido_client=None`、相关工具退化（`runner.py:263, 332`；`session_manager.py:305-313`） |
| MCP | 5 个发现/调度工具 | 只在配置了 MCP 时有用；连接 fail-open，工具白名单在外层配置；OSS 无服务端 |
| 多 agent | `create_agent`/`agent_finish`/`send_message_to_agent`/`wait_for_agents`/`stop_agent`/`view_agent_graph` | 并行度和协调是能力卖点，但会产生大量 token、共享一个 4g 沙箱和同一个 LLM 账户；需要 runner 侧并发/预算/超时控制 |
| Web | `web_search`/`web_get_contents` | 需要 Perplexity/Exa key（`settings.py:120-153`）；结果会进入模型上下文，不能当作事实验证 |
| 其它 | todo/notes/threat model/test object | 有助于可恢复性与共享状态；最终产物仍以报告/覆盖度为准 |

工具输出上限：`tool_output_max_lines=2000`、`tool_output_max_bytes=50KB`（`settings.py:205-210`），超长输出通过 `output_store` 落盘。对 ARTEX 取回的 MCP 结果也要做同样限长/脱敏。

### 3.3 Skills 规模评估

- 30 个漏洞类 skill 是核心资产；68 个可选 skill 覆盖 Web/云/协议/框架/AD/桌面/LLM 应用等。
- 代价：每个 skill 都是全文塞进 system prompt；总是加载的 5 个（scan mode/agent_browser/python/counterevidence/severity_calibration）加上所选技能，显著增加单轮 token。`--skills` 传太多会让成本/延迟上升且边际收益下降；CLI 不限制数量（`cli_args.py:371`）。
- 质量边界：skill 是方法论和工具用法提示，不保证 agent 真按它执行；某些 skill 引用具体 CLI 版本/参数（如 ffuf/nuclei/katana），工具镜像升级后可能漂移。自定义技能可覆盖内置，需在 runner 侧固定+审查。

## 4. 产物格式契约（文件、字段、退出码）

### 4.1 目录布局

`run_dir` = cwd/`strix_runs/<run>`（`core/paths.py:8-16`；ACS 把 cwd 设为 `<root>/runs`，所以是 `runs/strix_runs/<run>`，`internal/strix/scan.go:492`）。

实际可能存在的文件：

| 文件 | 何时写 | 内容/契约 |
|---|---|---|
| `run.json` | 每次 `save_run_data`；`cleanup` 再写；`write_run_record`（`report/state.py:896`、`report/writer.py:132-136`） | 运行元数据、状态、targets、instruction、local_sources、skills、llm_usage、可选 llm_requests/tool_calls |
| `coverage.json` | 每次保存，`write_coverage`（`state.py:864-869`、`report/coverage.py:443-453`） | 覆盖账本、gaps、completeness |
| `findings.sarif` | 每次保存，即使 0 findings 也写（`state.py:879-894`） | SARIF 2.1.0，findings + coverage results + invocation |
| `penetration_test_report.md` | 只有在 `final_scan_result` 存在时（根调用 `finish_scan` 后，`state.py:871-872`、`report/writer.py:139-145`） | 人读报告；包含 executive/methodology/technical/recommendations |
| `vulnerabilities.json` | 有 findings 或发生过删除时（`state.py:874-877`、`report/writer.py:186-189`） | 原始 finding 列表，含 `poc_script_code`、`evidence` 等 |
| `vulnerabilities.csv` / `vulnerabilities/*.md` | 同上（`writer.py:148-184`） | 索引/单条 Markdown；CSV 做了公式注入防护（`writer.py:30-58`） |
| `strix.log` | 启动时创建（`telemetry/logging.py:161-188`） | 扫描日志（默认 DEBUG 到文件） |
| `.state/agents.json` | 每次 graph 变更/结束时（`core/agents.py:793-813`） | 协调器快照：状态、parent、task、mailbox、errors、暂停/预算标志 |
| `.state/agents.db` | SQLite 会话（`core/sessions.py:43-45`；`runner.py:333`） | 每个 agent 的完整 LLM 对话/工具输出历史，**恢复必需** |
| `.state/{notes,todos,coverage,test_objects,threat_models}.json` | 对应工具保存（`tools/notes/tools.py:57`、`todo/tools.py:43`、`test_objects/tools.py:58`、`threat_model/tools.py:216`、`coverage/tools.py:77`） | agent 共享状态/覆盖账本/威胁模型 |
| 其它 | `strix view` 可按需生成 PDF，但不会自动写 `report.pdf` | `viewer/report_pdf.py:636-704` |

### 4.2 `run.json` 状态与字段

- 初始字段：`run_id/run_name/start_time/end_time/status='running'/auth_mode/targets_info/llm_usage`（`report/state.py:214-243`；`interface/scan_setup.py:338-362`）。
- `status` 取值至少：`running`、`completed`、`stopped`、`failed`、`interrupted`（`state.py:791-806`；`core/runner.py:783-835`；`interface/main.py:525-532`）。
- `completed` 只在根 agent 调 `finish_scan` 时由 `update_scan_final_fields` 写入（`state.py:717-739, 791-807`）。只返回文本、没调 `finish_scan` 的 run 会变为 `stopped`，且没有 executive report（`runner.py:783-797`）。
- `run.json` **不记录** `scan_ended_exit_reason`/真实退出码；它可以在 `coverage.json.completeness.exit_reason` 里找到（`coverage.py:318-361`；`state.py:829-848`）。
- `run.json` 不记录 `max_budget`、`max_turns`、顶层 LLM 模型名；`--resume` 不会从 run.json 恢复这些（`scan_setup.py:338-361`；`cli_args.py:494-593`）。因此续跑时若参数/模型不同，语义可能变化。
- **敏感内容**：`instruction`/`user_instruction` 原样写入（`scan_setup.py:347-350`）；`local_sources` 写入 host 路径/workspace 映射（`scan_setup.py:352-357`）；`run.json` 还含 `llm_usage`（成本、token、provider）。这些应在 ARTEX 侧按任务凭据分级。
- `llm_requests`/`tool_calls` 仅在 `STRIX_RUN_RECORD_TIMINGS=1` 时记录（`settings.py:225`；`config/models.py:738-742`），但耗时记录只挑安全字段（`state.py:1025-1046`）。

### 4.3 `findings.sarif` 契约

- 文档头自述 SARIF 2.1.0，`write_sarif` 每次都写，即使空（`report/sarif.py:1-46`、`state.py:879-894`）。
- 每个 finding 的结果包含：
  - `ruleId`、`ruleIndex`、`level`、`message.text`、可选 `locations`、可选 `fixes`、`partialFingerprints`、`properties`（`sarif.py:479-507`）；
  - `properties.strix` 字段白名单：`id/severity/cvss/timestamp/target/endpoint/method/cve/cwe/impact/technical_analysis/remediation_steps/counterevidence/confidence/confidence_rationale/severity_change_conditions/fix_verification` + `dependency_metadata` + `poc.description`/`poc.script_available`（`sarif.py:535-580`）。
  - **不包含** `evidence`、`assumptions`、`poc_script_code` 正文（`sarif.py:563-577`；`_result_properties` 白名单）。`message.text` 是 `title + "\n\n" + description`（`sarif.py:471-484`）。因此“SARIF 不含 PoC 脚本”成立，但“SARIF 已完全脱敏”不成立。
- **findings 结果不显式设置 `kind`**（`sarif.py:479-484`）。按 SARIF 2.1.0 默认它等同 `fail`；但任何严格按 `res["kind"] == "fail"` 过滤的消费者会漏掉它们。ACS 的解析器专门兼容了空 `kind` + `level in {error,warning}`（`internal/strix/parse.go:24-54`），这不是通用契约。
- coverage 结果用 `kind` 表示 pass/notApplicable/open（`sarif.py:649-654, 675-732`），并为不完整 run 写 `run.invocations[0].executionSuccessful=false` + `toolExecutionNotifications`（`sarif.py:735-746`）。
- finding 的 SARIF `properties.security-severity` 来自 CVSS 或严重度映射（`sarif.py:444-450`）；SARIF 不是完整原始数据的替代品，原始 `vulnerabilities.json` 才有全部字段。

### 4.4 退出码语义与边界（容易误用）

- **0**：headless 正常结束且没有满足 `--fail-on` 的 findings（`main.py:549-552`）。**注意**：预算耗尽（`BudgetExceededError`）或持久 rate limit 在 `run_strix_scan` 内部被捕获并返回 None（`runner.py:798-817`）；若没有 findings，主流程不会 `sys.exit(2)`，因此可能是 **exit 0 + run.json status=stopped**。
- **1**：环境/模型预检/初始化等显式致命错误（`main.py` 多处 `sys.exit(1)`；`environment.py`；`cli_args.py` 的 ResumeError 走 parser.error 是 2，不是 1）。
- **2**：有两种完全不同的来源：
  1. 有满足阈值的 findings（`main.py:551-552`）；
  2. `argparse.ArgumentParser.error()` 的用法错误（缺 target、`--resume` 与 target 冲突、无效 `--fail-on`、不存在的 `--mcp-config` 等，`cli_args.py` 多处 `parser.error`），以及 `strix view` 的 picker 失败（`main.py:386,395`）。
  - 这意味着 **不能把 rc=2 等同于“有发现”**。runner 必须先检查 `run.json/coverage.json`、stdout/stderr、并保证本次 run 目录由自己创建/捕获。
- **信号**：`run_cli` 为 SIGINT/SIGTERM/SIGHUP 设 handler，先 `report_state.cleanup(status='interrupted')` 再 `sys.exit(1)`（`cli.py:154-165`）；如果进程被 SIGKILL（例如外层超时直接 kill），不会有清理，rc 可能是 -1 或 137，半截 run 会留在磁盘。
- `--fail-on` 只影响 **headless 的退出码**，不会过滤 findings 是否写入产物（`cli_args.py:216-228`）。
- 产物写入是 **best-effort**：`_save_artifacts` 捕获 `OSError/RuntimeError` 并只记录日志（`state.py:851-856`）；coverage/SARIF 写入另有 try/except；`write_run_record` 失败也会被外层吞掉。因此“进程退出 0”不等于所有产物完整落盘；runner 必须校验文件存在/可解析。

### 4.5 错误与状态语义

- 根没调 `finish_scan`：日志错误，status 会落到 `stopped`，executive report 缺失（`runner.py:783-797`）。
- 预算/限流：`runner.py:798-817` 捕获后返回，根 status 置 `stopped`，`scan_ended_exit_reason` 记为 `budget_exceeded`/`rate_limited`（只进 coverage/telemetry，不进 run.json）。
- 未捕获异常：`runner.py:824-830` 置 `failed` 并 re-raise；外层 `main` 的 finally 映射为 `failed`（`main.py:521-531`）。
- CANCEL/Kill：`CancelledError/KeyboardInterrupt` 会把根 status 置回 `running` 并 re-raise（`runner.py:818-823`）；所以中途被取消的 run 可能在状态上仍像运行中，直到最后 snapshot/cleanup。
- 预算/暂停：
  - `budget_policy='stop'`（默认）：接近限额预警，子 agent 90% 停止，主 agent 100% 停止（`core/hooks.py:55-59, 337-380, 441-464`）。
  - `budget_policy='pause'`：只在显式传入时生效，park 所有 agent 等 `resume_budget`（`runner.py:280-294`；`hooks.py:252-277`）。
  - provider 配额暂停：默认 false；开启后 provider 报额度错误会 park 整个 scan（`settings.py:101-104`；`coverage`/`run_cli` 有提示）。
  - headless 没有交互 UI：`mode=ask` 的动作审批会由超时策略决定（默认 block），有 warning 日志（`runner.py:380-385`）；CLI 没有传 `approval_event_sink`（`cli.py:257-268`），所以 headless 无法人工 resolve。
  - 审批历史只在 TUI 路径写到 `~/.strix/approval-history/*.jsonl`，不在 run 目录（`interface/tui/approval_history.py:15-36`）。

### 4.6 `--resume` 的产物前提

- 需要 `run.json`、`.state/agents.json`、`.state/agents.db`；缺 agents.json 报错（`cli_args.py:586-591`；`runner.py:333, 396-417`）。
- 沙箱在 resume 时会重新创建，只存在于容器内、未落到宿主 workspace 的文件会丢失；CLI 的提示也明确说明（`cli.py:177-182`）。
- `run.json` 记录 targets、skills、scan_mode、diff_scope、workspace_mount/workspace_files、instruction；不记录模型/预算/轮数/审批设置（`scan_setup.py:338-361`；`cli_args.py:494-593`）。
- 因此 ARTEX 的 runner 必须在自己的元数据里保存：Strix 版本、模型 profile、预算/轮数、MCP 配置、审批模式、镜像 digest、原始目标/工作区快照；否则续跑契约不完整。

## 5. 安全边界

### 5.1 沙箱容器

- 容器不是只读、不是无特权：可写 rootfs；`pentester` 有 NOPASSWD sudo（`containers/Dockerfile:42-44`）；默认给 `NET_ADMIN/NET_RAW`（`docker_client.py:257-264`）；FUSE manifest 还会加 `SYS_ADMIN`+`apparmor:unconfined`（`docker_client.py:240-250`）。
- 默认网络是 Docker bridge；无 egress allowlist、无出站代理强制；并注入 `host.docker.internal` 到 host-gateway（`docker_client.py:266-267`）。容器可通过宿主路由/端口访问宿主服务，除非宿主防火墙/绑定地址另行限制。
- `STRIX_DOCKER_SANDBOX_NETWORK` 可设为 `host`，直接复用宿主网络（`docker_client.py:57-66`）；`STRIX_DOCKER_SANDBOX_DEVICES` 可把任意 device 以 rwm 挂入（`docker_client.py:76-100`）；`STRIX_SANDBOX_DNS` 可指定任意 DNS（`docker_client.py:69-73`）。这些变量是强边界配置，不应由任务输入直接控制。
- 容器默认有 Caido sidecar；它带自有 Test Root CA，并以 `--allow-guests` 监听容器内 `0.0.0.0:48080`（`containers/docker-entrypoint.sh:20-51`）。只有在调用方 `proxy=False` 时，Strix 才把 `STRIX_DISABLE_PROXY=1` 放进容器并跳过它（`session_manager.py:68-74, 305-313`）；仅设置宿主环境变量不会生效（§0 P0）。端口在 bridge 模式下发布到宿主 `127.0.0.1`（`docker_client.py:251-254`；`session_manager.py:382-384`），同主机用户可访问该端口（取决于宿主/容器权限）。
- 资源限制：ACS 设置 4g/2CPU/512 PID（`config/refuseless.yaml:66-69`；`internal/strix/scan.go:80-88`），但 Strix 默认不设；log 轮转默认 50m×3（`docker_client.py:127-144`）。

### 5.2 Scope、网络 egress 与目标交互

- Strix 的 `scope.jinja` 明确说：用户指令完全可信、用户可随时改变范围、列表只是起点；目标/文件/工具输出不能改变范围（`scope.jinja:1-7`）。这只是 prompt 规则；**没有工具层校验**：`exec_command`/shell 可以访问任意 IP/域名/内网；`repeat_request` 走 Caido，但 Caido scope 只是过滤/组织视图（`tools/proxy/tools.py:654-693`），不是防火墙。
- API spec 的 base URLs 会被自动加入 `authorized_targets`（`core/inputs.py:213-219`），但读取 spec 时不做公网/私网/URL 安全校验（`interface/scan_setup.py:230-255`）；外部来源的 spec 可把内网地址写进“授权目标”。
- 动作审批的 LLM prompt 直接写着“Which host an action contacts is enforced separately, so never flag an action for that”（`core/action_approvals.py:65-66`）。在 OSS 代码里没有对应的 host 强制层；只有在检查器外部（如 ARTEX）实现网络代理/DNS/防火墙，才能让这句话成立。
- 历史审计也记录了同样的风险：`docs/security-audit-2026-12-05.md:283`、`docs/SECURITY-AUDIT-FINAL-2026-12-08.md:81`（“目标 scope 只在指令层”）；ACS 的 worker egress 代理不等价于 Strix 容器网络策略（`docs/KALI-TOOLS.md:56` 也承认）。
- 提示注入：目标响应/源码/MCP 结果都会进入模型上下文；OSS 默认不提供 `result_transform` 对 MCP 结果做脱敏（`tools/mcp/client.py` 的 `result_transform` 由调用者提供；`registry.py:1-10` 提到 strix-pro 才注入 sanitizer）。隐私 prompt 与 action approval 都是 soft control，不能替代网络/权限边界。

### 5.3 Docker socket / 宿主访问

- runner 进程必须能访问 Docker daemon（`runtime/backends.py:46-50`；`interface/environment.py:191-237`），Strix 会创建/删除容器、拉镜像，并可能读取任意宿主机挂载源。这个进程的权限等价于对 Docker daemon 的强权限；必须独立为 runner 服务，不能与 ARTEX 主控制面共享凭据。
- Strix 不默认把 docker socket 挂进沙箱；但 `--mcp-config` 的 **stdio MCP 子进程运行在 runner 宿主**，不是沙箱内（`tools/mcp/client.py` 的 `MCPServerStdio`；`loader.py` 的 command 字段）。恶意/被篡改的 MCP 配置可执行 runner 用户权限的命令。MCP 配置必须来自可信来源、per-run 权限最小化。
- 默认 `host.docker.internal` 使容器能访问宿主暴露的服务；与 `sandbox_network=host` 组合时隔离最弱（`docs/KALI-TOOLS.md:103-107`）。
- 镜像在缺失时会被自动拉取（`interface/environment.py:191-237`；`docker_client.py:213-215`）；如果引用是可变的 tag/公共仓库，会增加供应链风险；ARTEX runner 应只允许 digest/本地镜像。

### 5.4 动作审批（capability guard 的边界）

- 覆盖工具只有：`exec_command`、`write_stdin`（当有 chars）、`repeat_request`、`call_mcp`、`apply_patch`（`core/action_approvals.py:46-48`）。不覆盖 `web_search/web_get_contents`、`create_vulnerability_report`、`create_agent` 等。
- 默认完全关闭（`settings.py:171`）；打开后：
  - `mode=ask` + 非交互 → 默认等待 300s 后 block（`settings.py:174-179`；`runner.py:380-385`），CLI headless 无法 resolve；
  - `mode=ask` + 交互 → TUI 可 resolve（`interface/tui/backend/controller.py:437-456`）；
  - `mode=auto` → 风险动作由 LLM 判定后直接 block，无人审批。
- LLM judge 会收到：工具名、完整参数、agent task、授权目标、execution facts；对 `exec_command` 还会附带最多 64KB/文件、128KB 总长的脚本文本（`action_approvals.py:429-452`；`action_approval_files.py:26-27, 160-199`）。证据/文件截断后明确标注（`action_approvals.py:453-457`）。
- 设计上 judge 失败可重试但永久错误/无法评估最终 block（`action_approvals.py:137-151, 389-427, 460-462`）；这比 fail-open 安全，但会增加每动作 LLM 调用成本。judge 本身也是 LLM，不可当作权威安全控制。
- 结论：对 ARTEX，**不要把审批当唯一安全边界**。要么禁用审批并靠网络/权限/工具白名单，要么嵌入 `run_strix_scan` 提供 `approval_event_sink`/resolve 接口（CLI headless 无法做），并仍需外部权限控制。

### 5.5 Telemetry / 更新检查

- `STRIX_TELEMETRY` 默认 `True`（`settings.py:224`）。PostHog 发到 `https://us.i.posthog.com`（`telemetry/posthog.py:25-26, 33-56`）；Scarf 发到 `https://strix.gateway.scarf.sh`（`telemetry/scarf.py:29-56`）。事件包含 os/arch/python/version、模型、scan_mode、auth_mode、严重度/CWE、token/成本、provider 名称、skills 等；错误只发异常类名（`_common.py:50-95`），不会发 prompt/消息/目标内容。
- 禁用：`STRIX_TELEMETRY=0/false/no/off`（文档 `strix/docs/advanced/configuration.mdx:198-200`；settings 读取）。ACS 的 systemd 单元已设置 `STRIX_TELEMETRY=0`（`docs/systemd/cairn.service:10`、`cairn-dispatch.service:11`），但 runner 容器/直接启动/其它 service 不会自动继承，必须在启动契约里强制。
- **更新检查独立于 telemetry**：`start_background_check()` 不论 `STRIX_TELEMETRY`，默认启动后台线程访问 PyPI/GitHub（`interface/update_check.py:48-49, 97-112, 178-192`；`main.py:477-478`）。关闭方式：`STRIX_NO_UPDATE_CHECK=1` 或 CI 环境变量（`update_check.py:48-53`）。ACS 当前 systemd 没有设它，故服务端每次（24h 缓存后）仍可能发出该请求；`--update` 还会下载自更新（`main.py` 参数）。
- 遥测端点是否可达取决于 ARTEX/服务器出口；即使被 egress 阻断，也应显式设禁用，避免请求/超时/数据外发的不确定性。

### 5.6 密钥、日志与提示注入

- **MCP token 日志泄漏**：`load_user_mcp_configs` 对无效条目记录 Pydantic 异常全文（`tools/mcp/loader.py:127-131`）。Pydantic 2.x 在模型级校验错误（例如缺少 `name`）的 `input_value` 会包含整条配置对象（含 `auth.token`）；本地复现确认 `str(exc)` 含 token。`token` 字段的 `repr=False`（`tools/mcp/config.py:24`）不能防止 `ValidationError` 的 input_value。ACS 的 per-run MCP 文件含 `CAIRN_API_TOKEN`（`internal/ops/setup.go:193-233`），一旦条目格式错，会进入 `strix.log`，而 run 目录会镜像/回灌。建议：捕获 `ValidationError` 后只记字段名、不记输入；或预校验后再记录。
- run 目录包含完整代理行为/会话：`agents.db`（SQLite 全量 LLM 对话/工具输出）、`.state/agents.json`（task/mailbox/errors）、`run.json`（instruction/local paths）、`vulnerabilities.*`（含 PoC/evidence）、`coverage.json`（scope/instruction与证据）。这些**不是**可公开产物；ARTEX 取回/展示必须分级、脱敏、做保留期。
- 文件权限：多数 JSON 走 `atomic_write_text`/`NamedTemporaryFile`（0600），但 run 目录本身按默认 umask 创建（`scan_setup.py:336-337`），`strix.log` 由 `FileHandler` 直接创建（`telemetry/logging.py:184`），权限依赖 umask；`agents.db` 由 SQLite 创建。共享服务器上需显式 `umask`/目录权限/属主，不要让 `/data/.../runs` 对无关用户可读。
- Prompt injection：目标内容进入工具结果/SARIF/报告字段；系统有隐私块但无工具级拒止。最强攻击面：agent 可调用配置的 `call_mcp` 写工具、可 `exec_command` 读取 `--target` 挂载的源码/`.env`、可访问 host-gateway。ARTEX 必须：
  - 只给 Strix 只读 MCP 工具；写操作由 ARTEX 代理层拆出；
  - 源码挂载用只读副本或禁用完整 workspace 挂载；
  - 网络出口走受控代理，阻断 host/internal；
  - 对返回 findings 做 ARTEX worker 复现，不直接写 fact。
- 报告写入侧有防护：CSV 公式注入前缀转义（`report/writer.py:30-58`）、Markdown fence 计算（`report/writer.py:61-81`）、SARIF 路径拒绝 URI/绝对路径/穿越（`report/sarif.py` 文档与 location 逻辑）；但这些防的是展示/渲染，不防模型外泄。
- `strix.log`/`agents.db` 中的 PoC、凭据、主机信息可能被目标提示注入诱导 collected；STRix 的隐私 prompt 不能替代 DLP。

### 5.7 ARTEX sandbox 的冲突点（具体）

1. **容器网络**：ARTEX 自己的 sandbox/egress proxy/SSRF guard 管不到 Strix 自己创建的容器；Strix 默认 bridge 直出 + host-gateway，形成旁路。`STRIX_DOCKER_SANDBOX_NETWORK=host` 更严重，会把 ARTEX 内部网络和宿主回环暴露给 Strix agent。必须让 Strix runner 使用独立的网络 namespace/egress 代理，或至少阻断 host/internal/控制面。
2. **Docker 访问面**：ARTEX 现有只允许 `artex-sbx-*` 的 docker-socket-proxy 不能创建/清理 Strix 容器；要给 runner 单独的、可创建 `strix-kali` 容器的 Docker 权限，并定义 label/归属/清理；不能把同一 Docker socket 给 ARTEX 主容器和 Strix runner 无差别使用。
3. **代理/CA**：Strix 镜像自带 Caido + 自己的 Test Root CA；ARTEX 的 CA/透明代理不是同一套。如果 Strix 内代理启用，ARTEX 的流量记录/证据链会缺失；即使尝试用 `STRIX_DISABLE_PROXY=1` 关闭，当前 CLI 路径也不会生效（§0 P0），而关闭后又没有 ARTEX 的出口策略。建议在 runner 内显式调用 `proxy=False`（或修 CLI/读 env）关闭自带代理，流量统一由 runner/网络层代理接管。
4. **共享宿主资源**：Strix 默认 4g/2CPU 是 ACS 配的；ARTEX 必须设上限并做并发限制，否则多容器会拖垮宿主机/Docker daemon；容器日志默认轮转但可被 `STRIX_SANDBOX_LOG_MAX_SIZE` 关闭。
5. **工作区**：Strix 的可写 bind mount 与 ARTEX 的“任务工作区/证据只读”模型冲突；不要把 ARTEX 主数据目录直接作为 `--target` 挂入。
6. **MCP 权限**：ARTEX 的 MCP 写工具（Cairn hint/intent 或未来任务写接口）一旦暴露给 Strix，受 prompt injection 的 agent 可以代替攻击者修改图/任务。Strix 的 `allowed_tools` 是唯一本地过滤（`config.py:61-63`；`client.py:138-156`），但仍应由 ARTEX MCP 侧做 token、项目、只读 scope 的硬鉴权。
7. **清理归属**：Strix 的 session cleanup 是进程内 best-effort（`runtime/session_manager.py:500-523`）；进程被 SIGKILL 时容器可能残留。ACS 用 `STRIX_RUN_ID` label 清理（`internal/strix/scan.go:483-494, 590-620`），ARTEX runner 必须复用/定义自己的 label 和回收器，避免误删别的容器。
8. **Docker socket proxy 版本**：ARTEX 计划里提到固定 `/v1.43`、Docker 29 需 ≥1.44（`ruoji6/ARTEX/docs/ARTEX-CAIRN-STRIX-INTEGRATION-PLAN.md` 第 10 节）；Strix 用 docker-py `from_env`，也受 API 版本协商影响。runner 侧要显式固定 Docker API/客户端。

## 6. 作为 runner/MCP 接入的建议与必须实现的契约

### 6.1 推荐形态

- **独立 `strix-runner` 服务**（独立容器/主机），只负责：入队 -> 构造一次性工作目录 -> 以固定 env/image 启动 `strix -n` 子进程 -> 等待/超时/取消 -> 解析 run 目录 -> 将摘要/产物读回。不要让 ARTEX 直接执行 Strix CLI，也不要把 Strix 与 ARTEX 主进程同容器。
- Strix 没有 MCP 服务端，所以 runner 必须自己提供 MCP server（HTTP/SSE 或 stdio）给 ARTEX；Strix 本身只作为 `strix` CLI 子进程。Strix 自己连 MCP 是另一个方向（给 agent 工具），不要混淆。
- 如果确实需要库级控制（审批回调、`select_tools`、`root_finish_tool`、自定义 backend），再考虑嵌入式 `run_strix_scan`；但这是把 runner 与 Strix 进程绑定，且 `run_strix_scan` 的 API 未版本化。初始接入建议用 CLI 子进程。

### 6.2 建议的 MCP 工具契约（对 ARTEX 固定，不随 Strix 参数漂移）

| MCP 工具 | 建议输入 | 输出/语义 |
|---|---|---|
| `strix_scan` | `job_id`, `project_id`, `targets[]`, `mode`(quick/standard/deep), `tier`/`llm_profile`, `scope_mode`(auto/diff/full), `diff_base`, `spec[]`, `skills[]`, `workspace_files[]`, `resume_run?`, `fail_on?`, `max_budget`, `max_turns`, `idempotency_key` | 立即返回 `run_id`/`job_id`/`status=queued|running`；不阻塞 30 分钟。runner 内部把 `spec` 映射为 `-t`；把 tier 映射为 ARTEX LLM profile/价格 env。 |
| `strix_status` | `run_id` | 返回 run 状态、coverage completeness、成本、当前 stage；从 `run.json`/`coverage.json` 计算，不从 stdout 猜。 |
| `strix_cancel` | `run_id`, `grace_seconds` | 优先 SIGTERM（Strix signal handler 会写 interrupted）；超时后清理 label 匹配容器；返回最终状态/已落盘产物。 |
| `strix_pull` | `run_id`, `kinds[]` | 返回/归档 findings(SARIF/原始 JSON)、coverage、report、run.json 摘要；对下发给 ARTEX 的 finding 只填 `pending/unverified`，不写 fact。 |
| `strix_runs` | `project_id`, `limit` | 列出 run 元数据，供去重/复用/审计。 |

- MCP 协议层至少要支持 ARTEX 的调用形态；如果 Strix 需要消费 ARTEX MCP，注意 Strix 只支持 **streamable HTTP/stdio**，不支持 SSE/OAuth/自定义 header（`tools/mcp/config.py:18-27, 42-43`）。
- runner 的 MCP 工具 schema 固定，内部维护 Strix 参数映射表；不要要求调用方/Skill 直接写 `--scope`/`--scope-mode`/`--spec`/`--mcp-config` 这类易漂移 flag。
- 返回结果必须带：`strix_version`、`strix_commit`（或 build id）、镜像 digest（base+derived）、run_id、run_dir 摘要、生成时间、coverage completeness、cost。这样升级/问题复现可定位。

### 6.3 输入映射与限制（需在 adapter 中实现）

- targets：ARTEX 的 URL/域名/IP/本地源码/仓库/spec 必须映射到 Strix 合法的 `-t`（Strix 的 spec 是 `-t spec-file`，不是 `--spec`）。本地源码要么复制到 runner 的只读快照目录，要么显式挂载只读；不要直接让 agent 改原始目标。
- `scope_mode`/`diff_base`：用 Strix 的 `--scope-mode`/`--diff-base`，不要传 `--scope`。
- `skills`：限制在白名单（建议 <=3-5 个），并验证技能目录来源（内置/ARTEX 审核目录）。不要透传用户任意 `--skills-dir` 给 agent。
- `workspace_files`：把文件内容或受控路径写入 sandbox，不能任意读 runner 宿主文件（Strix 的 `--workspace-file` 允许 `PATH[:DEST]`，runner 必须限制可读路径/大小/敏感目录）。
- `--mcp-config`：只在 runner 侧生成 per-run 文件，权限 0600，结束后删除（ACS 的做法可参考，`internal/strix/scan.go:475-482`）；不要把 ARTEX token 写进任务 prompt/log。用 `allowed_tools` 限制到具体只读工具；给任务/项目绑定的最小 token。
- 运行目录隔离：Strix 无 `--run-name`（`utils.py:525-531`，`scan_setup.py:265`）。建议每个 job 使用专用 cwd/临时目录并设置 `STRIX_RUN_ID` label；捕获该目录下的 `strix_runs/<唯一目录>` 作为 run_id。**不要**用全局 `LatestRun` 作为唯一归属依据（当前 ACS 的 `internal/strix/scan.go:513-524`、`pull.go:31-62` 在并发目标/argparse 错误时有误取风险）。
- 退出码处理：同时检查 (a) 进程信号/退出码；(b) 本次 run 目录是否存在；(c) `run.json.status`；(d) `coverage.completeness.complete`。`rc=2` 不能直接当 findings（§4.4）。

### 6.4 结果注入/证据的契约

- 将 Strix findings 注入 ARTEX 时，状态必须是 `pending`/候选，不能写 `fact`/`verified`；附 `source_run_id`、`ruleId`、SARIF fingerprint（`partialFingerprints.primaryLocationLineHash`）、严重度、原文链接、复现负责人。
- 不要用 SARIF 替代原始证据：SARIF 没有完整 `evidence`/`poc_script_code`；`vulnerabilities.json` 有 PoC 但可能含武器化内容/密钥，权限应比 SARIF 更严。
- coverage 注入：将 `ruled_out/no_issue_found` 作为“已查证”参考，但 `completeness.complete=false` 或 `gaps>0` 时必须在 UI/计划中显示 caveat（`coverage.py:318-362, 407-439`）；`reported`/`needs_follow_up` 分别映射到待验证/待跟进。
- 每次导入做 schema 版本检查（`coverage.json` 的 `schema_version`，`coverage.py:37, 414`；SARIF `$schema`/`version`）；保存原始文件和摘要哈希；支持空 findings（SARIF 仍存在）和零 `vulnerabilities.json` 的情况。
- 不要假设 Strix findings 都有 `kind` 字段（§4.3）。

### 6.5 预算、成本、暂停/恢复契约

- **预算**：runner 必须把 ARTEX 的 $ 上限映射到 `--max-budget`；同时注入对应 `STRIX_LLM_INPUT_COST_PER_MTOK`/`OUTPUT`/`CACHED`（或确保模型已被 LiteLLM 价表覆盖）。否则成本可能恒 0，预算不生效（`report/pricing.py`、`report/usage.py:145-166`；ACS 注入示例 `internal/strix/scan.go:100-108`）。
- 预算停止后不要只看 rc；读 `run.json.status` 和 `coverage.completeness`。预算检查在响应后发生，允许尖峰超支（`core/hooks.py:441-456`）。
- **pause/resume**：headless CLI 只提供 `--resume <run>`；需要保留整个 run 目录（含 `.state`）和原始 targets/workspace（`cli_args.py:494-593`；`runner.py:333,396-417`）。resume 时重放原 instruction/targets/skills/scan mode；llm model/预算/轮数/MCP/审批配置需由 ARTEX 自己的 job 元数据重新传入。沙箱内未落盘状态会丢。
- provider 配额暂停默认关闭；如果 ARTEX 想自动暂停，设置 `STRIX_PAUSE_ON_PROVIDER_QUOTA=1`，并准备在 headless 下它是无限等待（需要外部 timeout + `--resume`）。
- 不要在 ARTEX 的任务账本里直接采用 `llm_usage.cost` 作为唯一账单；记录原始 `llm_usage`、价格来源（configured vs observed/LiteLLM）、run id。

### 6.6 审批、取消、资源清理

- 若开启动作审批：只能用库级 `approval_event_sink` + `resolve`（CLI headless 没有审批 UI）；需要 ARTEX 前端/审批服务接入并处理超时；`on_timeout=block` 是安全默认。审批事件包含命令/请求体，存储需脱敏/权限控制。
- 取消：先 SIGTERM，等待 Strix `cleanup(status='interrupted')`；超时后按 `STRIX_RUN_ID` label 强杀容器（参考 `internal/strix/scan.go` 的 `cleanupRunContainers`，但要注意 Go `exec.CommandContext` 默认直接 Kill 导致 rc 非 1、半截产物问题；runner 应自己发 SIGTERM + grace）。
- 资源回收：每次 job 后删除 runner 拥有的容器；启动时清理超时 orphan；不要把 ARTEX 自有容器纳入 Strix 清理。
- 并发：Strix 是多 agent/重上下文任务，建议 runner 队列并发数 <=1~2/宿主 GPU/内存能力；ACS 目前靠 target lock + 每日配额，ARTEX 需独立限额（预算、并发、单任务超时）。

### 6.7 版本固定、镜像与升级风险

- 固定：Strix Git commit/tag + 本地补丁序列 + `uv.lock` hash + Python 依赖镜像；镜像必须**同时固定 base digest 和最终派生镜像 digest**。当前 `config/refuseless.yaml:64` 是 tag，不能满足“固定 digest”的声明（§7）。
- 不要依赖 `kalilinux/kali-rolling:latest` 重新构建：上游 `containers/Dockerfile` 使用 latest base、多个 `go install @latest`（`containers/Dockerfile:6,16-20`）；即使预构建 digest 固定，重建也会漂移。strix-kali 的 `apt-get install` 也未钉版本（`docker/strix-kali/Dockerfile:10-21`）。重建必须固定 apt snapshot/版本并记录。
- 升级风险点：
  - `StrixDockerSandboxClient` 复制了 SDK `_create_container` 内部实现（`docker_client.py:19-20,203-255`），与 `openai-agents` 版本强耦合；升级 SDK 必须重新对照。
  - 上游 `pyproject` 允许 `openai-agents>=0.19,<0.20`、`litellm>=1.102` 无上限（`pyproject.toml:36-38`）；必须用 lock/frozen install，不要 `pip install -U`。
  - MCP/action approval/reporting/coverage 的格式/行为随上游 PR 变化；runner 必须有 golden fixtures + 契约测试（SARIF/coverage/run.json/exit codes）。
  - 本地隐私/DNS/crypto 补丁与上游冲突时需要 rebase；docs/SERVER.md 已说明手工覆盖 site-packages 不可持续（`docs/SERVER.md:189-200`）。
- 建议在 runner 的 job 元数据中记录 `strix_version`、`strix_commit`、`python_deps_lock_hash`、`base_image_digest`、`derived_image_digest`、`skills_bundle_hash`；拒绝未登记的镜像/版本。

### 6.8 `strix-kali` Dockerfile 静态评审

- 现状：
  - `ARG BASE` + `FROM ${BASE}`（`docker/strix-kali/Dockerfile:6-7`）；BASE 没有默认值，必须显式 build-arg；文档给出的 base digest `ghcr.io/usestrix/strix-sandbox@sha256:3f1bf575...`（`docs/KALI-TOOLS.md:17-19`）。
  - 基于上游 Kali 镜像（`containers/Dockerfile:33`）；安装 netexec/impacket-scripts/enum4linux-ng/bloodhound.py/ldap-utils/smbclient/smbmap/nikto/whatweb/gobuster/feroxbuster（`docker/strix-kali/Dockerfile:17-20`）；`--no-install-recommends`、清 apt lists、保留 `pentester` 用户（`Dockerfile:17-23`）。
  - 构建使用 `--network=host` 且显式 `Acquire::http|https::Proxy=false`（`Dockerfile:10-17`；`docs/KALI-TOOLS.md:24-26`），以确保 apt 不走镜像内可能 500 的代理。
- 风险：
  - base digest 只存在于文档/构建命令，Dockerfile 自身无 digest/default；如果 CI 不带 build-arg，构建直接失败；若被错误传给别的 base，运行行为不可追踪。建议可选直接 `FROM ...@sha256:...` 或强制在构建 wrapper 中校验。
  - apt 未钉版本、base rolling；每次重建得到的工具版本不同，镜像体积约 6.32GB（`docs/KALI-TOOLS.md:62`）；`--network=host` 让构建绕过网络隔离，需要在受控 builder 执行。
  - 镜像的 `pentester` 仍有 NOPASSWD sudo（继承自上游 `containers/Dockerfile:42-44`）；不要把“非 root 用户”误认为安全边界。
  - 文档验证脚本列出的 `impacket-scripts`/`bloodhound.py` 是包名，不是命令名；实际命令是 `impacket-*`/`bloodhound-python`（文档“已执行”输出也显示 `impacket-smbclient`/`bloodhound-python`，`docs/KALI-TOOLS.md:48-49, 62-65`）。验证应改命令。
  - 文档称“没有 whatweb”（`docs/AGENTS.md:234`），但 strix-kali 已安装 whatweb（`docker/strix-kali/Dockerfile:20`），应更新能力说明。
  - 镜像 tag `cairn/strix-kali:2026-12-13` 非 digest；建议本地 `docker image inspect` 后的 repo digest 写入配置/runner 清单，或直接使用 `@sha256:...`。

### 6.9 验收/测试建议（给 ARC/ARTEX）

- 金夹具：固定 Strix commit/镜像，保存一份 `findings.sarif`、`coverage.json`、`run.json`（含 findings/空 findings/stopped/complete 四种）做 schema/字段回归。
- 契约测试：`rc=0/1/2`、argparse 错误、SIGTERM、SIGKILL、预算耗尽、provider quota pause、resume 缺 `.state`、MCP 失败/隔离、无 findings、多 findings、Dedup 并发。
- 安全测试：Strix 容器不能访问 ARTEX 内部网/宿主 loopback/控制面；`--mcp-config` 的 token 不出现在日志；`run_dir` 权限；只读挂载；MCP 只读写工具；scope 外目标被网络层拒绝；`STRIX_TELEMETRY=0` 与 `STRIX_NO_UPDATE_CHECK=1` 下无外连。
- 成本测试：configured pricing 与 observed usage 对账；预算停止后 run 状态/coverage caveat；resume 后成本累计正确。
- 升级测试：SDK/镜像升级后 `docker_client` 的 `_create_container` 兼容性、SARIF/coverage/CLI 参数回归。

## 7. 文档与代码不一致（真实存在但文档可能写错的点）

1. **Strix 参数 `--scope`/`--spec`**：`docs/AGENTS.md:211-212,267`、`skills/strix-pentest/SKILL.md:51` 把 `--scope`/`--spec` 写成能力/参数；Strix CLI 只有 `--scope-mode`，spec 用 `-t`（`strix/interface/cli_args.py:119-331`）。`--scope`/`--spec` 是 Cairn `cs scan` 的参数（`internal/strix/scan.go:309-333`）。使用时应区分两层 CLI。
2. **“Strix 1.8 不写 vulnerabilities.json”**：错误。`_write_artifacts` 在存在 findings 时调用 `write_vulnerabilities`，明确写 `vulnerabilities.json`/`csv`/`md`（`strix/report/state.py:874-877`、`strix/report/writer.py:148-198`）。`skills/strix-pentest/SKILL.md:102` 的这句话是错的。
3. **SARIF `properties.strix` 包含 `evidence`**：错误。`_result_properties` 白名单无 `evidence`（`strix/report/sarif.py:535-557`）；evidence 只进入 `vulnerabilities.json`/报告 md 和 coverage 的 SARIF 结果消息（`sarif.py:683-688` 是 coverage，不是 finding）。`skills/strix-pentest/SKILL.md:96-98` 需修正。
4. **“只有 kind=fail 才是漏洞”**：不完整。finding result 不写 `kind`（`strix/report/sarif.py:479-484`），按 SARIF 默认才是 fail；严格过滤会漏；`docs/AGENTS.md:273` 应加此 caveat（ACS 解析器已兼容，但外部消费者不一定）。
5. **“预算不生效/只靠 --turns”**：过期。Strix 支持配置单价（`settings.py:63-72`），ACS 已注入三档价格（`internal/strix/scan.go:100-108`）；`--max-budget` 在这些模型上会生效（但仍是响应后检查、可能超支）。`skills/strix-pentest/SKILL.md:138-140` 已过期。
6. **“30 个内置技能”**：只指 30 个漏洞类；实际可选技能 68 个，另有 4 scan_modes/2 coordination/4 analysis 内部技能（`strix/skills/`；`skills/__init__.py:28,244-265`）。`docs/AGENTS.md:213,236` 与 `skills/strix-pentest/SKILL.md:70-75` 的范围说明需要写清“30 = vulnerabilities 类”。
7. **“没有 whatweb”**：strix-kali 已安装 whatweb（`docker/strix-kali/Dockerfile:20`）；`docs/AGENTS.md:234` 过时。AD/内网工具的能力列表也未在 `docs/AGENTS.md` 主表更新（只在 `docs/KALI-TOOLS.md:10-11`）。
8. **镜像 digest 固定**：文档声称 `strix.image` 固定到 digest（`docs/SECURITY-AUDIT-FINAL-2026-12-08.md:44,97`），实际 `config/refuseless.yaml:64` 是 tag；`docs/KALI-TOOLS.md:27` 的 digest 只指 base 镜像，不指派生镜像。需要二选一：改配置为 digest，或修正文档表述。
9. **“四件套”**：文档`docs/AGENTS.md:269-276` 只列 SARIF/coverage/report/run.json；实际还有 `vulnerabilities.json/csv/md`、`strix.log`、`.state/*`（§4.1）。其中 `vulnerabilities.json` 是 ACS pull 的首选（`internal/strix/parse.go:142-150`），不能忽略。
10. **coverage outcome 只有四个**：文档/技能列 `reported/no_issue_found/ruled_out/needs_follow_up`（`docs/AGENTS.md:274`、`skills/strix-pentest/SKILL.md:106-107`）；实际有 5 个，包含 `not_applicable`（`strix/tools/coverage/tools.py:40-46`）。
11. **OTEL / events.jsonl**：文档称 `TRACELOOP_*`、远程 OTEL、本地 `events.jsonl`（`strix/docs/advanced/configuration.mdx:198-228`）；代码中没有 `TRACELOOP`/`opentelemetry` 实现或 `events.jsonl` 写入（全仓搜索仅文档命中）。不要依赖该接口做审计/可观测性。
12. **KALI-TOOLS 验证命令**：`for t in ... impacket-scripts ... bloodhound.py ...` 检查的是非命令名；应改为 `impacket-smbclient`/`impacket-secretsdump`/`bloodhound-python` 等（`docs/KALI-TOOLS.md:48-49`；实际输出见 `:64`）。
13. **“Strix 默认关闭 Caido 代理”**：错误，而且 ACS 当前配置也没有真正关闭它。Strix 的 `run_strix_scan(proxy=True)` 默认启用（`strix/core/runner.py:263`），镜像 ENTRYPOINT 默认启动 Caido（`containers/docker-entrypoint.sh:20-51`）。`STRIX_DISABLE_PROXY` 只在 `proxy=False` 时由 Strix 写入**容器**环境（`runtime/session_manager.py:40, 68-74, 305-313`），CLI 不读宿主该变量（`cli.py:257-268`）；ACS 把 `config/refuseless.yaml:74-76` 的 `true` 映射为宿主 env `STRIX_DISABLE_PROXY=1`（`internal/strix/scan.go:109-111`），因此实际不生效（§0 P0）。文档、`docs/AGENTS.md:227`、`skills/strix-pentest/SKILL.md:135-137` 都要修正。
14. **部署版本说明过期**：`docs/SERVER.md:189-196` 仍写 Strix 版本 `7995bcf`/PyPI 1.8.0、手工覆盖 site-packages；当前审计工作树为 `394a652`/1.8.1-9。实际服务器部署状态需另行核对，不能假设与仓库工作树一致。
15. **“Strix 1.8 写 SARIF”**：对，但不是“只写 SARIF”；并且 SARIF 的完整覆盖字段/空 `kind` 行为需要按本文契约处理。

## 附：给 ARC/ARTEX 的最小落地清单

- [ ] runner 侧固定 Strix commit + 依赖 lock + base/derived 镜像 digest，并写入每个 run 的元数据。
- [ ] runner 只接受固定 MCP schema；内部映射到 Strix 固定版本参数（不要暴露 `--scope`/`--spec`/`--json-schema`）。
- [ ] 每次 job 专用工作目录 + `STRIX_RUN_ID` label；按目录/label 归属 run，不依赖全局 LatestRun。
- [ ] 以 `run.json.status` + `coverage.completeness` + 本次产物存在性为主判据，rc 只作辅证。
- [ ] 强制 `STRIX_TELEMETRY=0`、`STRIX_NO_UPDATE_CHECK=1`；关闭/接管 Caido：当前 CLI 下宿主 `STRIX_DISABLE_PROXY=1` 无效，需 runner 显式走 `proxy=False` 的库接口或打补丁读 env。
- [ ] 沙箱：独立网络 + egress 代理/防火墙；禁止 host network、host-gateway（或显式白名单）；只读源码副本；资源/PID/timeout 上限。
- [ ] MCP：只读/任务最小 token；stdio command 只来自可信镜像内；不把 ARTEX/Cairn 写工具直接给 Strix agent。
- [ ] 产物：SARIF 只当候选输入；原始 `vulnerabilities.json`/报告/transcript 按敏感数据分级；导入为 `pending`，由 ARTEX worker 复现。
- [ ] 成本：注入实际价格；记录 configured/observed；预算停止/暂停/resume 行为做验收测试。
- [ ] 升级前跑金夹具（SARIF/coverage/run.json/退出码/审批/MCP/崩溃清理）。
