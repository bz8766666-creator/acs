package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// TriggerFire is one durable trigger delivery. The scheduler writes it before
// dispatching anything in memory; dedupe_key and the unique conversation link
// make retries after a crash idempotent.
type TriggerFire struct {
	ID         int64      `json:"id"`
	TriggerID  int64      `json:"trigger_id"`
	AgentKey   string     `json:"agent_key"`
	TaskID     int64      `json:"task_id"`
	Title      string     `json:"title"`
	Message    string     `json:"message"`
	TaskDesc   string     `json:"task_description"`
	TaskGoal   string     `json:"task_goal"`
	DedupeKey  string     `json:"dedupe_key"`
	Status     string     `json:"status"`
	Attempts   int        `json:"attempts"`
	LastError  string     `json:"last_error"`
	CreatedAt  time.Time  `json:"created_at"`
	LaunchedAt *time.Time `json:"launched_at,omitempty"`
}

// InsertTriggerFire writes one event delivery. The dedupe key is assigned by
// the caller from the stable trigger id plus the source event id, so the same
// trigger re-scan after a crash is a no-op.
func (d *DB) InsertTriggerFire(ctx context.Context, f *TriggerFire) error {
	if f == nil || f.AgentKey == "" || f.DedupeKey == "" {
		return fmt.Errorf("trigger fire: agent_key and dedupe_key are required")
	}
	_, err := d.ExecContext(ctx, `
INSERT INTO trigger_fires(trigger_id, agent_key, task_id, title, message, task_desc, task_goal, dedupe_key)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (dedupe_key) DO NOTHING`,
		f.TriggerID, f.AgentKey, f.TaskID, f.Title, f.Message, f.TaskDesc, f.TaskGoal, f.DedupeKey)
	return err
}

// ClaimTriggerFires atomically moves queued fires to launching with SKIP
// LOCKED, so two scheduler loops can never claim the same row.
func (d *DB) ClaimTriggerFires(ctx context.Context, limit int) ([]*TriggerFire, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
WITH picked AS (
    SELECT id FROM trigger_fires
    WHERE status='queued'
    ORDER BY id
    FOR UPDATE SKIP LOCKED
    LIMIT $1
)
UPDATE trigger_fires f
SET status='launching', attempts=f.attempts+1, launched_at=now(), last_error=''
FROM picked
WHERE f.id=picked.id
RETURNING f.id, f.trigger_id, f.agent_key, f.task_id, f.title, f.message,
          f.task_desc, f.task_goal, f.dedupe_key, f.status, f.attempts, f.last_error,
          f.created_at, f.launched_at`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*TriggerFire{}
	for rows.Next() {
		f := new(TriggerFire)
		var launched sql.NullTime
		if err := rows.Scan(&f.ID, &f.TriggerID, &f.AgentKey, &f.TaskID, &f.Title, &f.Message,
			&f.TaskDesc, &f.TaskGoal, &f.DedupeKey, &f.Status, &f.Attempts, &f.LastError,
			&f.CreatedAt, &launched); err != nil {
			return nil, err
		}
		if launched.Valid {
			t := launched.Time
			f.LaunchedAt = &t
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// ResetLaunchedTriggerFires runs at startup. A previous process could die after
// claiming a row but before creating the linked conversation; the conversation
// unique index makes the retry safe.
func (d *DB) ResetLaunchedTriggerFires(ctx context.Context) error {
	_, err := d.ExecContext(ctx, `UPDATE trigger_fires
SET status='queued', launched_at=NULL, last_error='requeued after process restart'
WHERE status='launching'`)
	return err
}

// SetTriggerFireStatus records a delivery's progress and last error. done and
// failed set finished_at and are terminal (a failed fire is not silently retried).
func (d *DB) SetTriggerFireStatus(ctx context.Context, id int64, status, errMsg string) error {
	if id <= 0 {
		return nil
	}
	switch status {
	case "queued", "launching", "running", "done", "failed":
	default:
		return fmt.Errorf("trigger fire: invalid status %q", status)
	}
	_, err := d.ExecContext(ctx, `UPDATE trigger_fires
SET status=$2, last_error=$3,
    finished_at=CASE WHEN $2 IN ('done','failed') THEN now() ELSE NULL END
WHERE id=$1`, id, status, errMsg)
	return err
}

// CreateConversationForTriggerFire creates at most one conversation for a fire.
// The unique partial index on conversations.trigger_fire_id is the idempotency
// boundary: if the previous process created the conversation and died before
// marking the fire done, the retry returns created=false and the caller skips.
func (d *DB) CreateConversationForTriggerFire(agentKey, title string, fireID int64) (*Conversation, bool, error) {
	if fireID <= 0 {
		return nil, false, fmt.Errorf("trigger fire: positive id required")
	}
	c, err := scanConv(d.QueryRow(`
INSERT INTO conversations(agent_key, title, trigger_fire_id, llm_profile_id)
VALUES ($1, $2, $3, NULL)
ON CONFLICT (trigger_fire_id) WHERE trigger_fire_id IS NOT NULL DO NOTHING
RETURNING `+convCols, agentKey, title, fireID))
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &c, true, nil
}
