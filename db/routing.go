package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// LLMRoutingTier is one ordered tier in a routing policy. ProfileIDs are tried
// in order within the tier; the provider chain still applies the shared health
// circuit breaker and failover among them.
type LLMRoutingTier struct {
	Name       string  `json:"name"`
	ProfileIDs []int64 `json:"profile_ids"`
}

// LLMRoutingPolicy selects a tier (low -> high) for a task/agent/intent based
// on persisted outcomes. It is independent of the task LLM quota failover chain.
type LLMRoutingPolicy struct {
	ID               int64            `json:"id"`
	Name             string           `json:"name"`
	Description      string           `json:"description"`
	Tiers            []LLMRoutingTier `json:"tiers"`
	EscalateAfter    int              `json:"escalate_after"`
	DowngradeAfter   int              `json:"downgrade_after"`
	CriticalPriority int              `json:"critical_priority"`
	CriticalFailures int              `json:"critical_failures"`
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
}

// LLMRoutingState is persisted per (task, intent, agent). intent_id=0 is used
// for task-level roles (planner/mainagent); worker intents get their own row so
// a fresh successful intent starts at the lowest tier.
type LLMRoutingState struct {
	TaskID              int64     `json:"task_id"`
	IntentID            int64     `json:"intent_id,omitempty"`
	AgentKey            string    `json:"agent_key,omitempty"`
	PolicyID            int64     `json:"policy_id"`
	TierIndex           int       `json:"tier_index"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	ConsecutiveSuccess  int       `json:"consecutive_successes"`
	Attempts            int       `json:"attempts"`
	Critical            bool      `json:"critical"`
	CriticalReason      string    `json:"critical_reason,omitempty"`
	LastProfileID       int64     `json:"last_profile_id,omitempty"`
	LastError           string    `json:"last_error,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// ValidateLLMRoutingPolicy canonicalises and validates a policy. Zero thresholds
// get the documented defaults; explicit negative values are rejected.
func ValidateLLMRoutingPolicy(p *LLMRoutingPolicy) error {
	p.Name = strings.TrimSpace(p.Name)
	p.Description = strings.TrimSpace(p.Description)
	if p.Name == "" {
		return fmt.Errorf("routing policy name is required")
	}
	if len(p.Tiers) == 0 {
		return fmt.Errorf("routing policy must have at least one tier")
	}
	for i := range p.Tiers {
		p.Tiers[i].Name = strings.TrimSpace(p.Tiers[i].Name)
		if p.Tiers[i].Name == "" {
			p.Tiers[i].Name = fmt.Sprintf("tier-%d", i+1)
		}
		if len(p.Tiers[i].ProfileIDs) == 0 {
			return fmt.Errorf("routing tier %q has no profiles", p.Tiers[i].Name)
		}
		seen := map[int64]bool{}
		ids := make([]int64, 0, len(p.Tiers[i].ProfileIDs))
		for _, id := range p.Tiers[i].ProfileIDs {
			if id <= 0 {
				return fmt.Errorf("routing tier %q has an invalid profile id", p.Tiers[i].Name)
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		p.Tiers[i].ProfileIDs = ids
	}
	if p.EscalateAfter < 0 || p.DowngradeAfter < 0 || p.CriticalFailures < 0 || p.CriticalPriority < 0 {
		return fmt.Errorf("routing thresholds cannot be negative")
	}
	if p.EscalateAfter == 0 {
		p.EscalateAfter = 2
	}
	if p.DowngradeAfter == 0 {
		p.DowngradeAfter = 2
	}
	if p.CriticalFailures == 0 {
		p.CriticalFailures = 3
	}
	if p.CriticalPriority == 0 {
		p.CriticalPriority = 9
	}
	return nil
}

const routingPolicyCols = `id,name,description,tiers,escalate_after,downgrade_after,critical_priority,critical_failures,created_at,updated_at`

func scanRoutingPolicy(sc interface{ Scan(...any) error }) (*LLMRoutingPolicy, error) {
	var p LLMRoutingPolicy
	var tiers []byte
	if err := sc.Scan(&p.ID, &p.Name, &p.Description, &tiers, &p.EscalateAfter, &p.DowngradeAfter, &p.CriticalPriority, &p.CriticalFailures, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	if len(tiers) > 0 {
		if err := json.Unmarshal(tiers, &p.Tiers); err != nil {
			return nil, err
		}
	}
	if p.Tiers == nil {
		p.Tiers = []LLMRoutingTier{}
	}
	return &p, nil
}

func (d *DB) ListLLMRoutingPolicies() ([]*LLMRoutingPolicy, error) {
	rows, err := d.Query(`SELECT ` + routingPolicyCols + ` FROM llm_routing_policies ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*LLMRoutingPolicy{}
	for rows.Next() {
		p, err := scanRoutingPolicy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) GetLLMRoutingPolicy(id int64) (*LLMRoutingPolicy, error) {
	p, err := scanRoutingPolicy(d.QueryRow(`SELECT `+routingPolicyCols+` FROM llm_routing_policies WHERE id=$1`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return p, err
}

// SaveLLMRoutingPolicy inserts (ID==0) or updates a policy and returns its id.
func (d *DB) SaveLLMRoutingPolicy(p *LLMRoutingPolicy) (int64, error) {
	if err := ValidateLLMRoutingPolicy(p); err != nil {
		return 0, err
	}
	raw, _ := json.Marshal(p.Tiers)
	if p.ID == 0 {
		var id int64
		err := d.QueryRow(`INSERT INTO llm_routing_policies(name,description,tiers,escalate_after,downgrade_after,critical_priority,critical_failures)
VALUES ($1,$2,$3::jsonb,$4,$5,$6,$7) RETURNING id`,
			p.Name, p.Description, string(raw), p.EscalateAfter, p.DowngradeAfter, p.CriticalPriority, p.CriticalFailures).Scan(&id)
		return id, err
	}
	res, err := d.Exec(`UPDATE llm_routing_policies SET name=$1,description=$2,tiers=$3::jsonb,escalate_after=$4,downgrade_after=$5,critical_priority=$6,critical_failures=$7,updated_at=now() WHERE id=$8`,
		p.Name, p.Description, string(raw), p.EscalateAfter, p.DowngradeAfter, p.CriticalPriority, p.CriticalFailures, p.ID)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, sql.ErrNoRows
	}
	return p.ID, nil
}

func (d *DB) DeleteLLMRoutingPolicy(id int64) error {
	res, err := d.Exec(`DELETE FROM llm_routing_policies WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetTaskRoutingPolicy assigns or clears a task's routing policy (nil = clear).
func (d *DB) SetTaskRoutingPolicy(taskID int64, policyID *int64) error {
	var id any
	if policyID != nil && *policyID > 0 {
		id = *policyID
	}
	res, err := d.Exec(`UPDATE tasks SET routing_policy_id=$2 WHERE id=$1 AND deleted_at IS NULL`, taskID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

const routingStateCols = `task_id,intent_id,agent_key,policy_id,tier_index,consecutive_failures,consecutive_successes,attempts,critical,critical_reason,COALESCE(last_profile_id,0),COALESCE(last_error,''),updated_at`

func scanRoutingState(sc interface{ Scan(...any) error }) (*LLMRoutingState, error) {
	var s LLMRoutingState
	if err := sc.Scan(&s.TaskID, &s.IntentID, &s.AgentKey, &s.PolicyID, &s.TierIndex, &s.ConsecutiveFailures, &s.ConsecutiveSuccess, &s.Attempts, &s.Critical, &s.CriticalReason, &s.LastProfileID, &s.LastError, &s.UpdatedAt); err != nil {
		return nil, err
	}
	return &s, nil
}

// GetLLMRoutingState returns nil when no state exists yet (a fresh intent starts
// at tier 0).
func (d *DB) GetLLMRoutingState(taskID, intentID int64, agentKey string) (*LLMRoutingState, error) {
	s, err := scanRoutingState(d.QueryRow(`SELECT `+routingStateCols+` FROM llm_routing_state WHERE task_id=$1 AND intent_id=$2 AND agent_key=$3`, taskID, intentID, agentKey))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return s, err
}

func (d *DB) ListLLMRoutingStates(taskID int64) ([]LLMRoutingState, error) {
	rows, err := d.Query(`SELECT `+routingStateCols+` FROM llm_routing_state WHERE task_id=$1 ORDER BY intent_id,agent_key`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LLMRoutingState{}
	for rows.Next() {
		s, err := scanRoutingState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// ApplyLLMRoutingOutcome persists one call outcome and advances/downgrades the
// tier. A fresh state row starts at selectedTier (normally 0). Cancellation and
// quota/provider-credit errors must be filtered by the caller before calling
// this: 402/quota is handled by the provider circuit breaker, not tier routing.
func (d *DB) ApplyLLMRoutingOutcome(policy *LLMRoutingPolicy, taskID, intentID int64, agentKey string, selectedTier int, critical bool, criticalReason string, profileID int64, success bool, errMsg string) (LLMRoutingState, error) {
	if policy == nil {
		return LLMRoutingState{}, fmt.Errorf("routing policy is nil")
	}
	top := len(policy.Tiers) - 1
	if top < 0 {
		top = 0
	}
	if selectedTier < 0 {
		selectedTier = 0
	}
	if selectedTier > top {
		selectedTier = top
	}
	tx, err := d.Begin()
	if err != nil {
		return LLMRoutingState{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	st, err := scanRoutingState(tx.QueryRow(`SELECT `+routingStateCols+` FROM llm_routing_state WHERE task_id=$1 AND intent_id=$2 AND agent_key=$3 FOR UPDATE`, taskID, intentID, agentKey))
	switch {
	case err == sql.ErrNoRows:
		st = &LLMRoutingState{TaskID: taskID, IntentID: intentID, AgentKey: agentKey, PolicyID: policy.ID, TierIndex: selectedTier}
	case err != nil:
		return LLMRoutingState{}, err
	case st.PolicyID != policy.ID:
		st = &LLMRoutingState{TaskID: taskID, IntentID: intentID, AgentKey: agentKey, PolicyID: policy.ID, TierIndex: selectedTier}
	}
	if st.TierIndex < 0 || st.TierIndex > top {
		st.TierIndex = selectedTier
	}
	st.Attempts++
	if success {
		st.ConsecutiveFailures = 0
		st.ConsecutiveSuccess++
		if st.TierIndex > 0 && st.ConsecutiveSuccess >= policy.DowngradeAfter {
			st.TierIndex--
			st.ConsecutiveSuccess = 0
		}
		st.LastError = ""
	} else {
		st.ConsecutiveSuccess = 0
		st.ConsecutiveFailures++
		if st.TierIndex < top && st.ConsecutiveFailures >= policy.EscalateAfter {
			st.TierIndex++
			st.ConsecutiveFailures = 0
		}
		st.LastError = strings.TrimSpace(errMsg)
	}
	st.Critical = critical
	st.CriticalReason = criticalReason
	st.LastProfileID = profileID
	var profile any
	if profileID > 0 {
		profile = profileID
	}
	_, err = tx.Exec(`INSERT INTO llm_routing_state(task_id,intent_id,agent_key,policy_id,tier_index,consecutive_failures,consecutive_successes,attempts,critical,critical_reason,last_profile_id,last_error,updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
ON CONFLICT (task_id,intent_id,agent_key) DO UPDATE SET
policy_id=EXCLUDED.policy_id, tier_index=EXCLUDED.tier_index, consecutive_failures=EXCLUDED.consecutive_failures,
consecutive_successes=EXCLUDED.consecutive_successes, attempts=EXCLUDED.attempts, critical=EXCLUDED.critical,
critical_reason=EXCLUDED.critical_reason, last_profile_id=EXCLUDED.last_profile_id, last_error=EXCLUDED.last_error, updated_at=now()`,
		taskID, intentID, agentKey, policy.ID, st.TierIndex, st.ConsecutiveFailures, st.ConsecutiveSuccess, st.Attempts, critical, criticalReason, profile, st.LastError)
	if err != nil {
		return LLMRoutingState{}, err
	}
	if err := tx.Commit(); err != nil {
		return LLMRoutingState{}, err
	}
	return *st, nil
}
