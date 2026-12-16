package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StrixPolicy is the per-mode scan policy. Defaults are seeded by
// 0008_strix_integration.sql; the code mirrors them for tests and fail-safe
// behavior when a deployment has not yet applied the migration.
type StrixPolicy struct {
	Mode           string  `json:"mode"`
	ScanMode       string  `json:"scan_mode"`
	MaxTurns       int     `json:"max_turns"`
	MaxBudgetUSD   float64 `json:"max_budget_usd"`
	ReuseHours     float64 `json:"reuse_hours"`
	MaxScansPerDay int     `json:"max_scans_per_day"`
	Enabled        bool    `json:"enabled"`
}

var defaultStrixPolicies = map[string]StrixPolicy{
	"quick":    {Mode: "quick", ScanMode: "quick", MaxTurns: 60, ReuseHours: 6, MaxScansPerDay: 6, Enabled: true},
	"standard": {Mode: "standard", ScanMode: "standard", MaxTurns: 120, ReuseHours: 6, MaxScansPerDay: 6, Enabled: true},
	"deep":     {Mode: "deep", ScanMode: "deep", MaxTurns: 200, ReuseHours: 6, MaxScansPerDay: 6, Enabled: true},
}

// NormalizeStrixMode resolves empty to quick and rejects unknown modes.
func NormalizeStrixMode(mode string) (string, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "quick"
	}
	if _, ok := defaultStrixPolicies[mode]; !ok {
		return "", fmt.Errorf("unknown strix mode %q (want quick/standard/deep)", mode)
	}
	return mode, nil
}

// GetStrixPolicy returns the DB policy, falling back to safe built-in defaults.
func (d *DB) GetStrixPolicy(mode string) (*StrixPolicy, error) {
	mode, err := NormalizeStrixMode(mode)
	if err != nil {
		return nil, err
	}
	p := defaultStrixPolicies[mode]
	err = d.QueryRow(`SELECT mode, scan_mode, max_turns, max_budget_usd, reuse_hours, max_scans_per_day, enabled
		FROM strix_scan_policies WHERE mode=$1`, mode).
		Scan(&p.Mode, &p.ScanMode, &p.MaxTurns, &p.MaxBudgetUSD, &p.ReuseHours, &p.MaxScansPerDay, &p.Enabled)
	if err == sql.ErrNoRows {
		return &p, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// StrixScan is one runner-owned Strix run registered with ARTEX.
type StrixScan struct {
	RunID         string          `json:"run_id"`
	TaskID        int64           `json:"task_id"`
	TokenID       int64           `json:"token_id,omitempty"`
	AgentKey      string          `json:"agent_key,omitempty"`
	IntentID      int64           `json:"intent_id,omitempty"`
	Mode          string          `json:"mode"`
	ScanMode      string          `json:"scan_mode,omitempty"`
	ScopeMode     string          `json:"scope_mode,omitempty"`
	DiffBase      string          `json:"diff_base,omitempty"`
	TargetDigest  string          `json:"target_digest,omitempty"`
	TargetSummary string          `json:"target_summary,omitempty"`
	Targets       []string        `json:"targets,omitempty"`
	LockKey       string          `json:"lock_key,omitempty"`
	Status        string          `json:"status"`
	CostUSD       float64         `json:"cost_usd,omitempty"`
	ArtifactHash  string          `json:"artifact_hash,omitempty"`
	RunJSON       json.RawMessage `json:"run_json,omitempty"`
	CoverageJSON  json.RawMessage `json:"coverage_json,omitempty"`
	ImportedAt    *time.Time      `json:"imported_at,omitempty"`
	Error         string          `json:"error,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

const strixScanCols = `run_id, task_id, COALESCE(token_id,0), COALESCE(agent_key,''), COALESCE(intent_id,0),
	mode, COALESCE(scan_mode,''), COALESCE(scope_mode,''), COALESCE(diff_base,''), COALESCE(target_digest,''),
	COALESCE(target_summary,''), COALESCE(targets,'[]'::jsonb), COALESCE(lock_key,''), status, COALESCE(cost_usd,0),
	COALESCE(artifact_hash,''), COALESCE(run_json,'null'::jsonb), COALESCE(coverage_json,'null'::jsonb),
	imported_at, COALESCE(error,''), created_at, updated_at`

func scanStrixScan(sc interface{ Scan(...any) error }) (*StrixScan, error) {
	s := &StrixScan{}
	var targets []byte
	var runRaw, covRaw []byte
	var imported sql.NullTime
	if err := sc.Scan(&s.RunID, &s.TaskID, &s.TokenID, &s.AgentKey, &s.IntentID, &s.Mode, &s.ScanMode, &s.ScopeMode,
		&s.DiffBase, &s.TargetDigest, &s.TargetSummary, &targets, &s.LockKey, &s.Status, &s.CostUSD, &s.ArtifactHash,
		&runRaw, &covRaw, &imported, &s.Error, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(targets, &s.Targets)
	if len(runRaw) > 0 && string(runRaw) != "null" {
		s.RunJSON = json.RawMessage(runRaw)
	}
	if len(covRaw) > 0 && string(covRaw) != "null" {
		s.CoverageJSON = json.RawMessage(covRaw)
	}
	if imported.Valid {
		t := imported.Time
		s.ImportedAt = &t
	}
	return s, nil
}

// CreateStrixScan registers a runner run before/after the runner accepts it.
func (d *DB) CreateStrixScan(s StrixScan) error {
	targets, _ := json.Marshal(s.Targets)
	var runRaw, covRaw any
	if len(s.RunJSON) > 0 {
		runRaw = string(s.RunJSON)
	}
	if len(s.CoverageJSON) > 0 {
		covRaw = string(s.CoverageJSON)
	}
	_, err := d.Exec(`INSERT INTO strix_scans
		(run_id, task_id, token_id, agent_key, intent_id, mode, scan_mode, scope_mode, diff_base,
		 target_digest, target_summary, targets, lock_key, status, cost_usd, artifact_hash, run_json, coverage_json, imported_at, error)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
		ON CONFLICT (run_id) DO UPDATE SET
		 task_id=EXCLUDED.task_id, token_id=EXCLUDED.token_id, agent_key=EXCLUDED.agent_key, intent_id=EXCLUDED.intent_id,
		 mode=EXCLUDED.mode, scan_mode=EXCLUDED.scan_mode, scope_mode=EXCLUDED.scope_mode, diff_base=EXCLUDED.diff_base,
		 target_digest=EXCLUDED.target_digest, target_summary=EXCLUDED.target_summary, targets=EXCLUDED.targets,
		 lock_key=EXCLUDED.lock_key, status=EXCLUDED.status, cost_usd=EXCLUDED.cost_usd, artifact_hash=EXCLUDED.artifact_hash,
		 run_json=EXCLUDED.run_json, coverage_json=EXCLUDED.coverage_json, imported_at=EXCLUDED.imported_at,
		 error=EXCLUDED.error, updated_at=now()`,
		s.RunID, s.TaskID, nilIfZero(s.TokenID), s.AgentKey, nilIfZero(s.IntentID), s.Mode, s.ScanMode, s.ScopeMode, s.DiffBase,
		s.TargetDigest, s.TargetSummary, string(targets), s.LockKey, s.Status, s.CostUSD, s.ArtifactHash,
		runRaw, covRaw, s.ImportedAt, s.Error)
	return err
}

func nilIfZero(v int64) any {
	if v <= 0 {
		return nil
	}
	return v
}

func (d *DB) GetStrixScan(runID string) (*StrixScan, error) {
	s, err := scanStrixScan(d.QueryRow(`SELECT `+strixScanCols+` FROM strix_scans WHERE run_id=$1`, runID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return s, err
}

func (d *DB) ListStrixScans(taskID int64, limit int) ([]*StrixScan, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.Query(`SELECT `+strixScanCols+` FROM strix_scans
		WHERE ($1=0 OR task_id=$1) ORDER BY created_at DESC, run_id DESC LIMIT $2`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*StrixScan{}
	for rows.Next() {
		s, err := scanStrixScan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// FindReusableStrixScan returns a completed run for the same task/target/mode
// within the reuse window. Reuse is deliberately scoped to the task so one
// tenant's artifacts are never served to another.
func (d *DB) FindReusableStrixScan(taskID int64, targetDigest, mode string, reuseHours float64) (*StrixScan, error) {
	if taskID <= 0 || targetDigest == "" || reuseHours <= 0 {
		return nil, nil
	}
	mode, err := NormalizeStrixMode(mode)
	if err != nil {
		return nil, err
	}
	row := d.QueryRow(`SELECT `+strixScanCols+` FROM strix_scans
		WHERE task_id=$1 AND target_digest=$2 AND mode=$3
		  AND status IN ('done','completed','succeeded')
		  AND created_at >= now() - ($4::double precision * interval '1 second')
		ORDER BY created_at DESC LIMIT 1`, taskID, targetDigest, mode, reuseHours*3600)
	s, err := scanStrixScan(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return s, err
}

func (d *DB) UpdateStrixScanStatus(runID, status, errMsg string) error {
	_, err := d.Exec(`UPDATE strix_scans SET status=$2, error=$3, updated_at=now() WHERE run_id=$1`, runID, status, errMsg)
	return err
}

func (d *DB) MarkStrixScanImported(runID, status, artifactHash string, costUSD float64, runJSON, coverageJSON []byte, errMsg string) error {
	var runRaw, covRaw any
	if len(runJSON) > 0 {
		runRaw = string(runJSON)
	}
	if len(coverageJSON) > 0 {
		covRaw = string(coverageJSON)
	}
	_, err := d.Exec(`UPDATE strix_scans SET status=$2, artifact_hash=$3, cost_usd=$4, run_json=$5, coverage_json=$6,
		imported_at=now(), error=$7, updated_at=now() WHERE run_id=$1`, runID, status, artifactHash, costUSD, runRaw, covRaw, errMsg)
	return err
}

// AcquireStrixLock is the multi-instance target scan lock. Expired locks are
// removed first; a concurrent owner gets false instead of starting a duplicate scan.
func (d *DB) AcquireStrixLock(ctx context.Context, lockKey, runID string, taskID int64, ttl time.Duration) (bool, error) {
	if strings.TrimSpace(lockKey) == "" {
		return false, errors.New("strix lock key is required")
	}
	if ttl <= 0 {
		ttl = 4 * time.Hour
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM strix_locks WHERE expires_at < now()`); err != nil {
		return false, err
	}
	var task any
	if taskID > 0 {
		task = taskID
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO strix_locks(lock_key, run_id, task_id, expires_at)
		VALUES ($1,$2,$3,now() + ($4::double precision * interval '1 second'))
		ON CONFLICT (lock_key) DO NOTHING`, lockKey, runID, task, ttl.Seconds())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (d *DB) SetStrixLockRunID(ctx context.Context, lockKey, runID string) error {
	_, err := d.ExecContext(ctx, `UPDATE strix_locks SET run_id=$2 WHERE lock_key=$1`, lockKey, runID)
	return err
}

func (d *DB) ReleaseStrixLock(ctx context.Context, lockKey, runID string) error {
	if runID == "" {
		_, err := d.ExecContext(ctx, `DELETE FROM strix_locks WHERE lock_key=$1`, lockKey)
		return err
	}
	_, err := d.ExecContext(ctx, `DELETE FROM strix_locks WHERE lock_key=$1 AND (run_id='' OR run_id=$2)`, lockKey, runID)
	return err
}

func (d *DB) RecordStrixLedger(ctx context.Context, taskID int64, runID, mode string, targets []string) error {
	raw, _ := json.Marshal(targets)
	_, err := d.ExecContext(ctx, `INSERT INTO strix_scan_ledger(task_id, run_id, mode, targets) VALUES ($1,$2,$3,$4)`,
		taskID, runID, mode, string(raw))
	return err
}

// StrixScansToday counts scan starts in the current UTC day for one task.
func (d *DB) StrixScansToday(taskID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM strix_scan_ledger
		WHERE task_id=$1 AND created_at >= date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, taskID).Scan(&n)
	return n, err
}

// UpsertStrixCoverage stores one coverage entry linked to its task/run.
func (d *DB) UpsertStrixCoverage(ctx context.Context, taskID int64, runID string, ordinal int, surface, outcome string, entry []byte) error {
	if len(entry) == 0 {
		entry = []byte(`{}`)
	}
	_, err := d.ExecContext(ctx, `INSERT INTO strix_coverage(run_id, task_id, ordinal, surface, outcome, entry)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (run_id, ordinal) DO UPDATE SET surface=EXCLUDED.surface, outcome=EXCLUDED.outcome, entry=EXCLUDED.entry`,
		runID, taskID, ordinal, surface, outcome, string(entry))
	return err
}
