-- T1.6: MCP Gateway token binding, run-scoped tokens, audit attribution, and async
-- integration receipts. Existing API tokens default to kind='api' and have no
-- agent/task/run binding, preserving current behavior.
ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'api';
ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS agent_key TEXT NOT NULL DEFAULT '';
ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS task_id BIGINT;
ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS run_id TEXT NOT NULL DEFAULT '';

ALTER TABLE mcp_audit_log ADD COLUMN IF NOT EXISTS agent_key TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_audit_log ADD COLUMN IF NOT EXISTS run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_audit_log ADD COLUMN IF NOT EXISTS task_id BIGINT;

-- One row per async MCP tool execution (receipt). State transitions are
-- running -> done|failed; long jobs are polled/watch-ed rather than holding the
-- MCP HTTP request open.
CREATE TABLE IF NOT EXISTS integration_runs (
    id             BIGSERIAL PRIMARY KEY,
    kind           TEXT NOT NULL DEFAULT 'mcp_tool',
    tool           TEXT NOT NULL,
    token_id       BIGINT NOT NULL DEFAULT 0,
    token_name     TEXT NOT NULL DEFAULT '',
    agent_key      TEXT NOT NULL DEFAULT '',
    run_id         TEXT NOT NULL DEFAULT '',
    task_id        BIGINT,
    state          TEXT NOT NULL DEFAULT 'running',
    args           JSONB NOT NULL DEFAULT '{}'::jsonb,
    result         TEXT NOT NULL DEFAULT '',
    result_is_error BOOLEAN NOT NULL DEFAULT false,
    error          TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_integration_runs_token ON integration_runs(token_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_integration_runs_task ON integration_runs(task_id, id DESC) WHERE task_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_integration_runs_token_created ON integration_runs(token_id, id DESC);
