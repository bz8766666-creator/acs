-- T1.4: Agent runtime selection and per-agent tool policy. Existing agents stay on
-- native; the runtime value is validated by the backend and resolved on every run,
-- so an unsupported runtime fails explicitly instead of silently using native.
ALTER TABLE agents ADD COLUMN IF NOT EXISTS runtime TEXT NOT NULL DEFAULT 'native';
ALTER TABLE agents ADD COLUMN IF NOT EXISTS tool_policy JSONB NOT NULL DEFAULT '{}'::jsonb;
