-- T2.4: findings provenance, external candidate dedup and source-aware status
-- transitions. Existing agent findings keep source='native'.
ALTER TABLE findings ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'native';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS source_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS dedup_key TEXT NOT NULL DEFAULT '';

-- Only external candidate rows carry a dedup key; native findings and legacy rows
-- use the empty string so the partial index stays small.
CREATE UNIQUE INDEX IF NOT EXISTS idx_findings_candidate_dedup
    ON findings(task_id, dedup_key) WHERE dedup_key <> '';
CREATE INDEX IF NOT EXISTS idx_findings_source ON findings(source, created_at DESC);
