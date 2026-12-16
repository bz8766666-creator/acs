-- T4.2: Claude Code runtime session resume and integration run tracking.
CREATE TABLE IF NOT EXISTS claude_sessions (
    session_key     TEXT PRIMARY KEY,
    task_id         BIGINT,
    agent_key       TEXT NOT NULL DEFAULT '',
    claude_session_id TEXT NOT NULL,
    run_id          TEXT NOT NULL DEFAULT '',
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS claude_runs (
    id              BIGSERIAL PRIMARY KEY,
    run_id          TEXT NOT NULL UNIQUE,
    task_id         BIGINT,
    agent_key       TEXT NOT NULL DEFAULT '',
    intent_id       BIGINT,
    conversation_id BIGINT,
    session_key     TEXT NOT NULL DEFAULT '',
    model           TEXT NOT NULL DEFAULT '',
    profile_id      BIGINT,
    status          TEXT NOT NULL DEFAULT 'queued',
    cost_usd        DOUBLE PRECISION NOT NULL DEFAULT 0,
    input_tokens    INTEGER NOT NULL DEFAULT 0,
    output_tokens   INTEGER NOT NULL DEFAULT 0,
    cache_read      INTEGER NOT NULL DEFAULT 0,
    cache_write     INTEGER NOT NULL DEFAULT 0,
    claude_session_id TEXT NOT NULL DEFAULT '',
    error           TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_claude_runs_task ON claude_runs(task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_claude_runs_session ON claude_runs(session_key, created_at DESC);
