-- T2.1: LLM profile prices and a unified cost ledger on llm_usage.
-- Prices are USD per 1M tokens; 0 means "not configured" and yields USD=0 for
-- that component. llm_usage keeps an immutable snapshot of the price used for
-- each call so historical cost stays explainable after profile edits.
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS input_cost_per_mtok DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS output_cost_per_mtok DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS cached_input_cost_per_mtok DOUBLE PRECISION NOT NULL DEFAULT 0;

-- llm_usage is normally ensured by EnsureLLMUsageTable; create it here too so the
-- ALTERs below work on a fresh database before the server reaches that code.
CREATE TABLE IF NOT EXISTS llm_usage (
    id             BIGSERIAL PRIMARY KEY,
    ts             TIMESTAMPTZ NOT NULL DEFAULT now(),
    task_id        TEXT,
    exploration_id BIGINT,
    worker         TEXT,
    model          TEXT,
    profile_name   TEXT,
    latency_ms     INTEGER,
    input_tokens   INTEGER NOT NULL DEFAULT 0,
    output_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_read     INTEGER NOT NULL DEFAULT 0,
    cache_write    INTEGER NOT NULL DEFAULT 0,
    status         TEXT
);
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS usd DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS profile_id BIGINT;
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS agent_key TEXT;
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS run_id TEXT;
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS intent_id BIGINT;
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS engine TEXT NOT NULL DEFAULT 'native';
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS price_source TEXT NOT NULL DEFAULT '';
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS input_cost_per_mtok DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS output_cost_per_mtok DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE llm_usage ADD COLUMN IF NOT EXISTS cached_input_cost_per_mtok DOUBLE PRECISION NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_llm_usage_task  ON llm_usage(task_id);
CREATE INDEX IF NOT EXISTS idx_llm_usage_model ON llm_usage(task_id, model);
CREATE INDEX IF NOT EXISTS idx_llm_usage_exp   ON llm_usage(exploration_id);
CREATE INDEX IF NOT EXISTS idx_llm_usage_ts    ON llm_usage(ts DESC);
CREATE INDEX IF NOT EXISTS idx_llm_usage_profile ON llm_usage(profile_id);
CREATE INDEX IF NOT EXISTS idx_llm_usage_agent ON llm_usage(agent_key, ts DESC);
CREATE INDEX IF NOT EXISTS idx_llm_usage_run ON llm_usage(run_id) WHERE run_id IS NOT NULL AND run_id <> '';
CREATE INDEX IF NOT EXISTS idx_llm_usage_engine ON llm_usage(engine, ts DESC);
