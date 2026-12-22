package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/llmpool"
	"github.com/Autumn-27/norma/llm"
)

// routingOutcomeProvider records the overall outcome of one LLM call for tier
// routing. It wraps the tier's failover pool, so quota/provider errors already
// tried every profile in the tier and circuit-broken them; the routing state
// only escalates for non-quota model failures.
type routingOutcomeProvider struct {
	inner     llm.Provider
	onOutcome func(context.Context, error)
}

func (p *routingOutcomeProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for ev, err := range p.inner.Stream(ctx, req) {
			if err != nil {
				yield(ev, err)
				p.onOutcome(ctx, err)
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
		p.onOutcome(ctx, nil)
	}
}

func (p *routingOutcomeProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	msg, stop, usage, err := p.inner.Complete(ctx, req)
	p.onOutcome(ctx, err)
	return msg, stop, usage, err
}

// routingCritical is the single critical-path predicate shared with budget
// enforcement (T2.3): operator explicit > blocked dependency > repeated failure.
// "Operator explicit" is either an intent payload critical=true or an intent
// priority at/above the policy's critical_priority; "blocked dependency" is an
// explicit payload flag; "repeated failure" is the persisted failure count.
func routingCritical(policy *db.LLMRoutingPolicy, intent *db.Node, state *db.LLMRoutingState) (bool, string) {
	if policy == nil {
		return false, ""
	}
	if intent != nil {
		var payload struct {
			Critical          bool `json:"critical"`
			BlockedDependency bool `json:"blocked_dependency"`
		}
		_ = json.Unmarshal(intent.Payload, &payload)
		if payload.Critical {
			return true, "operator_explicit"
		}
		if policy.CriticalPriority > 0 && intent.Priority >= policy.CriticalPriority {
			return true, "operator_priority"
		}
		if payload.BlockedDependency {
			return true, "blocked_dependency"
		}
	}
	if policy.CriticalFailures > 0 && state != nil && state.ConsecutiveFailures >= policy.CriticalFailures {
		return true, "repeated_failure"
	}
	return false, ""
}

// currentRoutingSelection loads the policy/state and resolves the tier + critical
// reason. It has no side effects; outcomes are persisted after the call.
func (s *Server) currentRoutingSelection(taskID, intentID int64, agentKey string, policyID int64, task *Task) (*db.LLMRoutingPolicy, int, bool, string, *db.LLMRoutingState, error) {
	policy, err := s.m.pg.GetLLMRoutingPolicy(policyID)
	if err != nil {
		return nil, 0, false, "", nil, err
	}
	if policy == nil {
		return nil, 0, false, "", nil, fmt.Errorf("LLM routing policy #%d not found", policyID)
	}
	state, err := s.m.pg.GetLLMRoutingState(taskID, intentID, agentKey)
	if err != nil {
		return nil, 0, false, "", nil, err
	}
	tier := 0
	if state != nil && state.PolicyID == policy.ID {
		tier = state.TierIndex
	}
	if tier < 0 {
		tier = 0
	}
	if tier >= len(policy.Tiers) {
		tier = len(policy.Tiers) - 1
	}
	var intent *db.Node
	if task != nil && task.Store != nil && intentID > 0 {
		intent, _ = task.Store.GetNode(intentID)
	}
	critical, reason := routingCritical(policy, intent, state)
	if critical {
		tier = len(policy.Tiers) - 1
	}
	return policy, tier, critical, reason, state, nil
}

// routingProvider builds an ordered failover pool for one policy tier. Profiles
// in the tier are tried in policy order and share the process-wide health
// circuit breaker; pricing/usage recording stays with providerForProfile.
func (s *Server) routingProvider(policy *db.LLMRoutingPolicy, tier int) (llm.Provider, agent.Config, int64, error) {
	if policy == nil || tier < 0 || tier >= len(policy.Tiers) {
		return nil, agent.Config{}, 0, fmt.Errorf("routing tier out of range")
	}
	ids := policy.Tiers[tier].ProfileIDs
	var (
		members []*llmpool.Member
		cfg     agent.Config
		firstID int64
		haveCfg bool
	)
	for i, pid := range ids {
		p, err := s.m.pg.ProfileByID(pid)
		if err != nil || p == nil || p.Format == "jev" {
			continue
		}
		prov, pcfg, ok := s.providerForProfile(pid)
		if !ok {
			continue
		}
		if !haveCfg {
			cfg, haveCfg, firstID = pcfg, true, p.ID
		}
		members = append(members, &llmpool.Member{
			ID: p.ID, Name: p.Name, Model: p.Model, Format: p.Format,
			Priority: p.Priority, Active: p.IsDefault, Rank: len(ids) - i,
			WindowTokens: pcfg.CompactionWindow(), Prov: prov,
		})
	}
	if len(members) == 0 {
		return nil, agent.Config{}, 0, fmt.Errorf("routing policy tier %d has no usable LLM profiles", tier)
	}
	pool := llmpool.New(members, s.llmHealth)
	if pool == nil {
		return nil, agent.Config{}, 0, fmt.Errorf("routing policy tier %d has no usable LLM profiles", tier)
	}
	return pool, cfg, firstID, nil
}

func (s *Server) recordRoutingOutcome(policy *db.LLMRoutingPolicy, taskID, intentID int64, agentKey string, tier int, critical bool, criticalReason string, profileID int64) func(context.Context, error) {
	return func(ctx context.Context, err error) {
		if err != nil {
			// Cancellation/timeout and quota/provider credit errors are not tier
			// failures: cancellation is not a model failure, and 402/quota is
			// handled independently by the provider circuit breaker.
			if ctx != nil && ctx.Err() != nil {
				return
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || isBudgetExceededError(err) || isQuotaExhaustedError(err) {
				return
			}
		}
		success := err == nil
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		// Persist synchronously: tier state is small and must survive an immediate
		// restart; a failed write is logged but never breaks the model call.
		if _, aerr := s.m.pg.ApplyLLMRoutingOutcome(policy, taskID, intentID, agentKey, tier, critical, criticalReason, profileID, success, msg); aerr != nil {
			log.Printf("[routing] apply outcome task=%d intent=%d agent=%s: %v", taskID, intentID, agentKey, aerr)
		}
	}
}

// routingSelectionProvider is the current() helper for a task-level policy. It
// returns (provider, cfg, error) and knows how to persist the outcome itself.
func (r *taskLLMRuntime) routingSelectionProvider(task *Task, pt *db.Task, intentID int64, policyID int64) (llm.Provider, agent.Config, bool, error) {
	policy, tier, critical, reason, _, err := r.s.currentRoutingSelection(taskIDOf(pt), intentID, r.agentKey, policyID, task)
	if err != nil {
		return nil, agent.Config{}, false, err
	}
	prov, cfg, profileID, err := r.s.routingProvider(policy, tier)
	if err != nil {
		return nil, agent.Config{}, false, err
	}
	prov = &routingOutcomeProvider{inner: prov, onOutcome: r.s.recordRoutingOutcome(policy, pt.ID, intentID, r.agentKey, tier, critical, reason, profileID)}
	return prov, cfg, true, nil
}

func taskIDOf(t *db.Task) int64 {
	if t == nil {
		return 0
	}
	return t.ID
}

// --- admin API (JWT/Basic protected like all /api routes) ---

func (s *Server) listLLMRoutingPolicies(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	items, err := pg.ListLLMRoutingPolicies()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"policies": items})
}

func (s *Server) saveLLMRoutingPolicy(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var p db.LLMRoutingPolicy
	if err := decode(r, &p); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := db.ValidateLLMRoutingPolicy(&p); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	for _, tier := range p.Tiers {
		for _, id := range tier.ProfileIDs {
			prof, err := pg.ProfileByID(id)
			if err != nil || prof == nil {
				writeErr(w, 400, fmt.Sprintf("LLM 配置 #%d 不存在", id))
				return
			}
			if prof.Format == "jev" {
				writeErr(w, 400, "Jev System One 配置只能用于拦截判定，不能用于路由档位")
				return
			}
		}
	}
	id, err := pg.SaveLLMRoutingPolicy(&p)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": id})
}

func (s *Server) deleteLLMRoutingPolicy(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, _ := pathInt(r, "id")
	if id <= 0 {
		writeErr(w, 400, "invalid policy id")
		return
	}
	if err := pg.DeleteLLMRoutingPolicy(id); err != nil {
		writeErr(w, 404, "routing policy not found")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) taskRoutingState(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	taskID, ok := canonicalTaskID(r.PathValue("id"))
	if !ok {
		writeErr(w, 400, "invalid task id")
		return
	}
	// canonicalTaskID returns string; parse for the DB key.
	id, _ := strconv.ParseInt(taskID, 10, 64)
	states, err := pg.ListLLMRoutingStates(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"states": states})
}

func (s *Server) setTaskRoutingPolicy(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	taskID, ok := canonicalTaskID(r.PathValue("id"))
	if !ok {
		writeErr(w, 400, "invalid task id")
		return
	}
	id, _ := strconv.ParseInt(taskID, 10, 64)
	var body struct {
		PolicyID *int64 `json:"routing_policy_id"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if body.PolicyID != nil && *body.PolicyID > 0 {
		p, err := pg.GetLLMRoutingPolicy(*body.PolicyID)
		if err != nil || p == nil {
			writeErr(w, 400, "LLM routing policy not found")
			return
		}
	}
	if err := pg.SetTaskRoutingPolicy(id, body.PolicyID); err != nil {
		writeErr(w, 404, "task not found")
		return
	}
	if t, ok := s.m.Task(taskID); ok {
		t.RoutingPolicyID = body.PolicyID
	}
	writeJSON(w, 200, map[string]any{"ok": true, "routing_policy_id": body.PolicyID})
}

var _ = strings.TrimSpace
