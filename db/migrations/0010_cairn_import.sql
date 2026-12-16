-- T5.2: Cairn legacy import bookkeeping.
-- The importer keeps an explicit old-id -> ARTEX-id map so a rerun never
-- recreates rows, and records where each legacy evidence reference resolved.

CREATE TABLE IF NOT EXISTS cairn_import_runs (
    id          BIGSERIAL PRIMARY KEY,
    mode        TEXT NOT NULL DEFAULT 'apply' CHECK (mode IN ('dry_run','apply')),
    status      TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running','succeeded','failed')),
    source_kind TEXT NOT NULL DEFAULT '',
    source_ref  TEXT NOT NULL DEFAULT '',
    source_hash TEXT NOT NULL DEFAULT '',
    options     JSONB NOT NULL DEFAULT '{}'::jsonb,
    counts      JSONB NOT NULL DEFAULT '{}'::jsonb,
    error       TEXT NOT NULL DEFAULT '',
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_cairn_import_runs_started ON cairn_import_runs(started_at DESC);

CREATE TABLE IF NOT EXISTS cairn_id_map (
    entity          TEXT NOT NULL,
    old_project_id  TEXT NOT NULL,
    old_id          TEXT NOT NULL,
    new_task_id     BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    canonical_table TEXT NOT NULL DEFAULT '',
    canonical_id    BIGINT,
    canonical_ref   TEXT NOT NULL DEFAULT '',
    legacy          JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (entity, old_project_id, old_id)
);
CREATE INDEX IF NOT EXISTS idx_cairn_id_map_task        ON cairn_id_map(new_task_id);
CREATE INDEX IF NOT EXISTS idx_cairn_id_map_canonical   ON cairn_id_map(canonical_table, canonical_id);
CREATE INDEX IF NOT EXISTS idx_cairn_id_map_old_project ON cairn_id_map(old_project_id, old_id);

CREATE TABLE IF NOT EXISTS cairn_evidence (
    entity         TEXT NOT NULL,
    old_project_id TEXT NOT NULL,
    old_id         TEXT NOT NULL,
    ref            TEXT NOT NULL,
    resolved_source TEXT NOT NULL DEFAULT '',
    sha256         TEXT NOT NULL DEFAULT '',
    size_bytes     BIGINT NOT NULL DEFAULT 0,
    stored_path    TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'missing' CHECK (status IN ('ok','missing','unverified')),
    detail         TEXT NOT NULL DEFAULT '',
    checked_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (entity, old_project_id, old_id, ref)
);
CREATE INDEX IF NOT EXISTS idx_cairn_evidence_status      ON cairn_evidence(status);
CREATE INDEX IF NOT EXISTS idx_cairn_evidence_sha         ON cairn_evidence(sha256) WHERE sha256 <> '';
CREATE INDEX IF NOT EXISTS idx_cairn_evidence_old_project ON cairn_evidence(old_project_id, old_id);
