package db

import (
	"database/sql"
	"encoding/json"
	"time"
)

// IntegrationRun is one async MCP tool execution (delivered as a receipt).
// Same table is reserved for future Strix/integration run tracking.
type IntegrationRun struct {
	ID            int64           `json:"id"`
	Kind          string          `json:"kind"`
	Tool          string          `json:"tool"`
	TokenID       int64           `json:"token_id"`
	TokenName     string          `json:"token_name,omitempty"`
	AgentKey      string          `json:"agent_key,omitempty"`
	RunID         string          `json:"run_id,omitempty"`
	TaskID        int64           `json:"task_id,omitempty"`
	State         string          `json:"state"` // running|done|failed
	Args          json.RawMessage `json:"args,omitempty"`
	Result        string          `json:"result,omitempty"`
	ResultIsError bool            `json:"result_is_error"`
	Error         string          `json:"error,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

const integrationRunCols = `id, kind, tool, token_id, token_name, agent_key, run_id, task_id,
state, args, result, result_is_error, error, created_at, updated_at`

func scanIntegrationRun(sc interface{ Scan(...any) error }) (*IntegrationRun, error) {
	var (
		r      IntegrationRun
		taskID sql.NullInt64
		args   []byte
	)
	if err := sc.Scan(&r.ID, &r.Kind, &r.Tool, &r.TokenID, &r.TokenName, &r.AgentKey, &r.RunID, &taskID,
		&r.State, &args, &r.Result, &r.ResultIsError, &r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	if taskID.Valid {
		r.TaskID = taskID.Int64
	}
	if len(args) > 0 {
		r.Args = json.RawMessage(args)
	}
	return &r, nil
}

// CreateIntegrationRun inserts a running receipt and returns its id.
func (d *DB) CreateIntegrationRun(r IntegrationRun) (int64, error) {
	if len(r.Args) == 0 {
		r.Args = json.RawMessage("{}")
	}
	var taskID any
	if r.TaskID > 0 {
		taskID = r.TaskID
	}
	if r.Kind == "" {
		r.Kind = "mcp_tool"
	}
	if r.State == "" {
		r.State = "running"
	}
	var id int64
	err := d.QueryRow(`
INSERT INTO integration_runs(kind, tool, token_id, token_name, agent_key, run_id, task_id, state, args)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb) RETURNING id`,
		r.Kind, r.Tool, r.TokenID, r.TokenName, r.AgentKey, r.RunID, taskID, r.State, string(r.Args)).Scan(&id)
	return id, err
}

// UpdateIntegrationRun records the terminal result of an async run.
func (d *DB) UpdateIntegrationRun(id int64, state, result string, isError bool, errMsg string) error {
	_, err := d.Exec(`UPDATE integration_runs SET state=$2, result=$3, result_is_error=$4, error=$5, updated_at=now() WHERE id=$1`,
		id, state, result, isError, errMsg)
	return err
}

// GetIntegrationRun loads one receipt by id.
func (d *DB) GetIntegrationRun(id int64) (*IntegrationRun, error) {
	r, err := scanIntegrationRun(d.QueryRow(`SELECT `+integrationRunCols+` FROM integration_runs WHERE id=$1`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return r, err
}

// ListIntegrationRuns returns recent receipts for one token, newest first.
func (d *DB) ListIntegrationRuns(tokenID int64, limit int) ([]IntegrationRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.Query(`SELECT `+integrationRunCols+` FROM integration_runs WHERE token_id=$1 ORDER BY id DESC LIMIT $2`, tokenID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IntegrationRun{}
	for rows.Next() {
		r, err := scanIntegrationRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}
