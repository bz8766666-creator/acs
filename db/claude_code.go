package db

import (
	"database/sql"
	"errors"
	"time"
)

// ClaudeSession maps an ARTEX agent/session identity to the Claude CLI session id
// used for --resume.
type ClaudeSession struct {
	SessionKey      string    `json:"session_key"`
	TaskID          int64     `json:"task_id,omitempty"`
	AgentKey        string    `json:"agent_key"`
	ClaudeSessionID string    `json:"claude_session_id"`
	RunID           string    `json:"run_id,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (d *DB) GetClaudeSession(sessionKey string) (*ClaudeSession, error) {
	var s ClaudeSession
	var task sql.NullInt64
	err := d.QueryRow(`SELECT session_key, task_id, agent_key, claude_session_id, run_id, updated_at
		FROM claude_sessions WHERE session_key=$1`, sessionKey).
		Scan(&s.SessionKey, &task, &s.AgentKey, &s.ClaudeSessionID, &s.RunID, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if task.Valid {
		s.TaskID = task.Int64
	}
	return &s, nil
}

func (d *DB) SaveClaudeSession(s ClaudeSession) error {
	var task any
	if s.TaskID > 0 {
		task = s.TaskID
	}
	_, err := d.Exec(`INSERT INTO claude_sessions(session_key, task_id, agent_key, claude_session_id, run_id, updated_at)
		VALUES ($1,$2,$3,$4,$5,now())
		ON CONFLICT (session_key) DO UPDATE SET
		  task_id=EXCLUDED.task_id, agent_key=EXCLUDED.agent_key, claude_session_id=EXCLUDED.claude_session_id,
		  run_id=EXCLUDED.run_id, updated_at=now()`, s.SessionKey, task, s.AgentKey, s.ClaudeSessionID, s.RunID)
	return err
}

// ClaudeRun is the durable per-run record for runtime=claudecode / claude_code.
type ClaudeRun struct {
	ID              int64     `json:"id"`
	RunID           string    `json:"run_id"`
	TaskID          int64     `json:"task_id,omitempty"`
	AgentKey        string    `json:"agent_key,omitempty"`
	IntentID        int64     `json:"intent_id,omitempty"`
	ConversationID  int64     `json:"conversation_id,omitempty"`
	SessionKey      string    `json:"session_key,omitempty"`
	Model           string    `json:"model,omitempty"`
	ProfileID       int64     `json:"profile_id,omitempty"`
	Status          string    `json:"status"`
	CostUSD         float64   `json:"cost_usd"`
	InputTokens     int       `json:"input_tokens"`
	OutputTokens    int       `json:"output_tokens"`
	CacheRead       int       `json:"cache_read"`
	CacheWrite      int       `json:"cache_write"`
	ClaudeSessionID string    `json:"claude_session_id,omitempty"`
	Error           string    `json:"error,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (d *DB) CreateClaudeRun(r ClaudeRun) error {
	_, err := d.Exec(`INSERT INTO claude_runs(run_id, task_id, agent_key, intent_id, conversation_id, session_key, model, profile_id, status)
		VALUES ($1,NULLIF($2,0),$3,NULLIF($4,0),NULLIF($5,0),$6,$7,NULLIF($8,0),$9)
		ON CONFLICT (run_id) DO NOTHING`,
		r.RunID, r.TaskID, r.AgentKey, r.IntentID, r.ConversationID, r.SessionKey, r.Model, r.ProfileID, r.Status)
	return err
}

func (d *DB) FinishClaudeRun(runID, status, sessionID, errMsg string, cost float64, inTok, outTok, cacheRead, cacheWrite int) error {
	_, err := d.Exec(`UPDATE claude_runs SET status=$2, claude_session_id=$3, error=$4, cost_usd=$5,
		input_tokens=$6, output_tokens=$7, cache_read=$8, cache_write=$9, updated_at=now() WHERE run_id=$1`,
		runID, status, sessionID, errMsg, cost, inTok, outTok, cacheRead, cacheWrite)
	return err
}
