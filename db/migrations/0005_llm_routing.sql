-- T2.2: persistent LLM routing policies and per-task/intent tier state.
-- Policies are independent of task_llm_profiles (the quota failover chain) and
-- select a tier (low -> high) based on persisted outcomes.
CREATE TABLE IF NOT EXISTS llm_routing_policies (
    id                BIGSERIAL PRIMARY KEY,
    name              TEXT NOT NULL UNIQUE,
    description       TEXT NOT NULL DEFAULT '',
    -- Ordered low -> high: [{"name":"economy","profile_ids":[1,2]}, ...]
    tiers             JSONB NOT NULL DEFAULT '[]'::jsonb,
    escalate_after    INTEGER NOT NULL DEFAULT 2,
    downgrade_after   INTEGER NOT NULL DEFAULT 2,
    critical_priority INTEGER NOT NULL DEFAULT 9,
    critical_failures INTEGER NOT NULL DEFAULT 3,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE tasks ADD COLUMN IF NOT EXISTS routing_policy_id BIGINT REFERENCES llm_routing_policies(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_routing_policy ON tasks(routing_policy_id) WHERE routing_policy_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS llm_routing_state (
    task_id                BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    intent_id              BIGINT NOT NULL DEFAULT 0,
    agent_key              TEXT NOT NULL DEFAULT '',
    policy_id              BIGINT NOT NULL REFERENCES llm_routing_policies(id) ON DELETE CASCADE,
    tier_index             INTEGER NOT NULL DEFAULT 0,
    consecutive_failures   INTEGER NOT NULL DEFAULT 0,
    consecutive_successes  INTEGER NOT NULL DEFAULT 0,
    attempts               INTEGER NOT NULL DEFAULT 0,
    critical               BOOLEAN NOT NULL DEFAULT false,
    critical_reason        TEXT NOT NULL DEFAULT '',
    last_profile_id        BIGINT,
    last_error             TEXT NOT NULL DEFAULT '',
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, intent_id, agent_key)
);
CREATE INDEX IF NOT EXISTS idx_llm_routing_state_policy ON llm_routing_state(policy_id);
