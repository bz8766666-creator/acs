-- T3.2: durable Strix scan registry, target locks, daily ledger and coverage.
CREATE TABLE IF NOT EXISTS strix_scan_policies (
    mode                TEXT PRIMARY KEY,
    scan_mode           TEXT NOT NULL,
    max_turns           INTEGER NOT NULL DEFAULT 60,
    max_budget_usd      DOUBLE PRECISION NOT NULL DEFAULT 0,
    reuse_hours         DOUBLE PRECISION NOT NULL DEFAULT 6,
    max_scans_per_day   INTEGER NOT NULL DEFAULT 6,
    enabled             BOOLEAN NOT NULL DEFAULT true,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO strix_scan_policies(mode, scan_mode, max_turns, max_budget_usd, reuse_hours, max_scans_per_day)
VALUES ('quick', 'quick', 60, 0, 6, 6),
       ('standard', 'standard', 120, 0, 6, 6),
       ('deep', 'deep', 200, 0, 6, 6)
ON CONFLICT (mode) DO NOTHING;

CREATE TABLE IF NOT EXISTS strix_scans (
    run_id           TEXT PRIMARY KEY,
    task_id          BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    token_id         BIGINT,
    agent_key        TEXT NOT NULL DEFAULT '',
    intent_id        BIGINT,
    mode             TEXT NOT NULL DEFAULT 'quick',
    scan_mode        TEXT NOT NULL DEFAULT 'quick',
    scope_mode       TEXT NOT NULL DEFAULT '',
    diff_base        TEXT NOT NULL DEFAULT '',
    target_digest    TEXT NOT NULL DEFAULT '',
    target_summary   TEXT NOT NULL DEFAULT '',
    targets          JSONB NOT NULL DEFAULT '[]',
    lock_key         TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'queued',
    cost_usd         DOUBLE PRECISION NOT NULL DEFAULT 0,
    artifact_hash    TEXT NOT NULL DEFAULT '',
    run_json         JSONB,
    coverage_json    JSONB,
    imported_at      TIMESTAMPTZ,
    error            TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_strix_scans_task ON strix_scans(task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_strix_scans_digest ON strix_scans(task_id, target_digest, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_strix_scans_status ON strix_scans(status, updated_at DESC);

CREATE TABLE IF NOT EXISTS strix_locks (
    lock_key     TEXT PRIMARY KEY,
    run_id       TEXT NOT NULL DEFAULT '',
    task_id      BIGINT,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_strix_locks_expires ON strix_locks(expires_at);

CREATE TABLE IF NOT EXISTS strix_scan_ledger (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL,
    run_id      TEXT NOT NULL DEFAULT '',
    mode        TEXT NOT NULL DEFAULT '',
    targets     JSONB NOT NULL DEFAULT '[]',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_strix_ledger_task_day ON strix_scan_ledger(task_id, created_at DESC);

CREATE TABLE IF NOT EXISTS strix_coverage (
    id          BIGSERIAL PRIMARY KEY,
    run_id      TEXT NOT NULL,
    task_id     BIGINT NOT NULL,
    ordinal     INTEGER NOT NULL DEFAULT 0,
    surface     TEXT NOT NULL DEFAULT '',
    outcome     TEXT NOT NULL DEFAULT '',
    entry       JSONB NOT NULL DEFAULT '{}'::jsonb,
    asset_id    BIGINT,
    finding_id  BIGINT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_strix_coverage_run_ordinal ON strix_coverage(run_id, ordinal);
CREATE INDEX IF NOT EXISTS idx_strix_coverage_task ON strix_coverage(task_id, created_at DESC);
