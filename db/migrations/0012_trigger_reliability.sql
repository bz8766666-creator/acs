-- T1.5 trigger/scheduler reliability.
-- 1) triggers can be scoped to one company and/or source task (0 = any).
-- 2) scheduler event/interval fires are written to a durable outbox before any
--    in-memory dispatch; dedupe_key makes re-scanning after a crash harmless.
-- 3) the conversation created for a fire is unique, so a redelivered fire cannot
--    create a second conversation.

ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS company_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE agent_triggers ADD COLUMN IF NOT EXISTS task_id BIGINT NOT NULL DEFAULT 0;

ALTER TABLE conversations ADD COLUMN IF NOT EXISTS trigger_fire_id BIGINT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_conversations_trigger_fire
    ON conversations(trigger_fire_id) WHERE trigger_fire_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS trigger_fires (
    id              BIGSERIAL PRIMARY KEY,
    trigger_id      BIGINT NOT NULL DEFAULT 0,
    agent_key       TEXT NOT NULL,
    task_id         BIGINT NOT NULL DEFAULT 0,
    title           TEXT NOT NULL DEFAULT '',
    message         TEXT NOT NULL DEFAULT '',
    task_desc       TEXT NOT NULL DEFAULT '',
    task_goal       TEXT NOT NULL DEFAULT '',
    dedupe_key      TEXT NOT NULL UNIQUE,
    status          TEXT NOT NULL DEFAULT 'queued'
                    CHECK (status IN ('queued','launching','running','done','failed')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    launched_at     TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_trigger_fires_status_id ON trigger_fires(status, id);
CREATE INDEX IF NOT EXISTS idx_trigger_fires_agent ON trigger_fires(agent_key, id);
