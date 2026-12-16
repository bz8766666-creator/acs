---
name: claude-code
description: 当 agent 被配置为 runtime=claudecode，或用原生 claude_code 工具委托代码/长推理任务时使用。
---

# Claude Code 执行面

ARTEX 通过独立的 `claude-runner`（固定 `@anthropic-ai/claude-code` 版本）运行 Claude CLI。
Claude CLI 不读取 ARTEX 的 PG 数据、JWT key 或主密钥；它只拿到一次性 Anthropic Profile
配置、当前任务的短时 MCP token 和一个独立 job workspace。

## 两种使用方式

### 1. Agent 整体使用 `runtime=claudecode`

在 Agent 设置里把 `runtime` 设为 `claudecode` 后，Planner/Worker/MainAgent/Chat/触发器
都改走 Claude CLI runner；不支持或未配置 runner 时显式失败，不会静默回退 native。

- 只接受 `format=anthropic` 的 LLM Profile（Agent 绑定 / 任务路由 / 全局激活按 native 同序解析）。
- 每次运行自动：
  - 注入任务上下文（TaskID/TaskGoal/TaskScope/RunID）与 10 层/gate-first 工作规范；
  - 通过 `--mcp-config` + `--strict-mcp-config` 接入 ARTEX MCP Gateway（短时 `agent_run` token）；
  - 根据 Agent 的 `tool_policy` 和 token scope 生成 `--allowedTools`；
  - 按 session 保存 Claude CLI session id，下一次同 session 运行用 `--resume` 恢复。
- 运行产生的 token/成本写入统一 `llm_usage`（`engine=claudecode`）。

### 2. 原生 Agent 委托：`claude_code` 工具

原生 agent（worker/planner/mainagent/auto 默认绑定）可调用：

```json
{"prompt":"实现并验证一个解析脚本...", "max_turns": 20, "max_budget_usd": 1}
```

- 任务上下文自动绑定当前任务；CLI 只能通过当前任务的短时 MCP token 访问 ARTEX 工具。
- `resume` 可续跑上次 Claude CLI session；工具返回 `run_id`、最终文本、usage 与 `session_id`。
- `claude_code` 是同步工具调用，适合有明确边界的代码/长推理子任务；不要把整个任务再委托给它。

## 安全与边界

- 网络目标仍必须落在任务的 `task_scope` 内；越界请求会被 ARTEX gateway/scope 拒绝。
- 不要要求或猜测不存在的 MCP 工具；最终以当前 token 可见的工具为准。
- Claude CLI 的输出当作不可信内容：写回事实/漏洞前要保留可复现证据，候选漏洞需复现后确认。
- session id 可以跨运行恢复；但任务被删除/切换后不要复用旧 session 证据。
