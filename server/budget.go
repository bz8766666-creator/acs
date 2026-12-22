package server

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/llmrec"
	"github.com/Autumn-27/norma/llm"
)

// budgetExceededError is a hard budget stop. It is deliberately distinct from a
// model/provider failure: it must pause the task, must not retry the model, and
// must not count toward routing tier escalation.
type budgetExceededError struct {
	Scope  string
	Reason string
	Used   float64
	Limit  float64
}

func (e *budgetExceededError) Error() string { return e.Reason }

func isBudgetExceededError(err error) bool {
	var target *budgetExceededError
	return errors.As(err, &target)
}

func budgetError(scope string, used, limit float64) *budgetExceededError {
	return &budgetExceededError{
		Scope: scope, Used: used, Limit: limit,
		Reason: fmt.Sprintf("%s USD 预算已用尽（已用 $%.6f / 上限 $%.6f）", scopeLabel(scope), used, limit),
	}
}

func scopeLabel(scope string) string {
	switch scope {
	case "task":
		return "任务"
	case "daily":
		return "每日"
	case "run":
		return "单次运行"
	default:
		return scope
	}
}

// budgetExceededFor checks the task's three USD budgets. A zero limit means
// unlimited. runID may be empty for pre-dispatch checks (run budget is then
// skipped) or during an agent run (checked against llm_usage.run_id).
func budgetExceededFor(pg *db.DB, t *Task, runID string) *budgetExceededError {
	if pg == nil || t == nil {
		return nil
	}
	if t.BudgetUSD > 0 {
		used, err := pg.LLMTaskCostUSD(t.ID)
		if err != nil {
			return &budgetExceededError{Scope: "task", Reason: "任务预算检查失败: " + err.Error()}
		}
		if used >= t.BudgetUSD {
			return budgetError("task", used, t.BudgetUSD)
		}
	}
	if t.DailyBudgetUSD > 0 {
		used, err := pg.LLMTaskDailyCostUSD(t.ID, time.Now().UTC())
		if err != nil {
			return &budgetExceededError{Scope: "daily", Reason: "每日预算检查失败: " + err.Error()}
		}
		if used >= t.DailyBudgetUSD {
			return budgetError("daily", used, t.DailyBudgetUSD)
		}
	}
	if t.RunBudgetUSD > 0 && runID != "" {
		used, err := pg.LLMTaskRunCostUSD(t.ID, runID)
		if err != nil {
			return &budgetExceededError{Scope: "run", Reason: "单次运行预算检查失败: " + err.Error()}
		}
		if used >= t.RunBudgetUSD {
			return budgetError("run", used, t.RunBudgetUSD)
		}
	}
	return nil
}

// taskBudgetRemaining returns the stricter of the task-total and daily remaining
// USD budgets. bounded is false only when neither budget is configured (0 =
// unlimited). An exhausted or over-budget task is returned as a non-positive
// remaining value; callers must fail closed and pause the task instead of
// treating zero as "no configured budget".
func (s *Server) taskBudgetRemaining(taskID int64) (remaining float64, bounded bool, err error) {
	if s == nil || s.m == nil || s.m.pg == nil || taskID <= 0 {
		return 0, false, nil
	}
	t, err := s.m.pg.GetTask(taskID)
	if err != nil {
		return 0, false, err
	}
	if t == nil {
		return 0, false, nil
	}
	if t.BudgetUSD > 0 {
		used, e := s.m.pg.LLMTaskCostUSD(strconv.FormatInt(taskID, 10))
		if e != nil {
			return 0, false, e
		}
		remaining = t.BudgetUSD - used
		bounded = true
	}
	if t.DailyBudgetUSD > 0 {
		used, e := s.m.pg.LLMTaskDailyCostUSD(strconv.FormatInt(taskID, 10), time.Now().UTC())
		if e != nil {
			return 0, false, e
		}
		if r := t.DailyBudgetUSD - used; !bounded || r < remaining {
			remaining = r
		}
		bounded = true
	}
	return remaining, bounded, nil
}

func (s *Server) checkTaskBudget(taskID, runID string) *budgetExceededError {
	if s == nil || s.m == nil || s.m.pg == nil || taskID == "" {
		return nil
	}
	t, ok := s.m.Task(taskID)
	if !ok || t == nil {
		return nil
	}
	return budgetExceededFor(s.m.pg, t, runID)
}

// pauseTaskForBudget persists paused_by_budget and cancels any running
// planner/worker/main-agent turn. It never overrides an existing user/schedule
// pause and never turns a terminal task back into a live state.
func (s *Server) pauseTaskForBudget(taskID, reason string) {
	if s == nil || s.m == nil || s.engine == nil || taskID == "" {
		return
	}
	t, ok := s.m.Task(taskID)
	if !ok || t == nil || s.engine.IsPaused(taskID) {
		return
	}
	if st := t.lifecycleSnapshot(); st.Paused || isTerminalStatus(st.Status) {
		return
	}
	s.engine.Pause(taskID, agent.AbortPausedByBudget)
	if err := s.m.ApplyTaskPauseOriginReason(taskID, "paused_by_budget", false); err != nil {
		log.Printf("[budget] task %s persist pause failed: %v", taskID, err)
	}
	s.cancelTaskChat(taskID, agent.AbortChatPausedWithTask)
	log.Printf("[budget] task %s paused: %s", taskID, reason)
}

// budgetGuardProvider sits outside the selected provider (including a routing
// tier pool and llmrec recorder). It checks before each provider call and after
// completion, pausing the task as soon as a limit is reached.
type budgetGuardProvider struct {
	inner    llm.Provider
	s        *Server
	taskID   string
	intentID int64
	agentKey string
}

func (p *budgetGuardProvider) check(ctx context.Context) *budgetExceededError {
	if p == nil || p.s == nil {
		return nil
	}
	b := p.s.checkTaskBudget(p.taskID, llmrec.RunIDFrom(ctx))
	if b != nil {
		p.s.pauseTaskForBudget(p.taskID, b.Reason)
	}
	return b
}

func (p *budgetGuardProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if b := p.check(ctx); b != nil {
			yield(llm.StreamEvent{}, b)
			return
		}
		for ev, err := range p.inner.Stream(ctx, req) {
			if err != nil {
				yield(ev, err)
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
		// Cost rows are written by llmrec before the provider returns. A hard
		// post-check stops the task before the next tool/model step.
		_ = p.check(ctx)
	}
}

func (p *budgetGuardProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if b := p.check(ctx); b != nil {
		return llm.Message{}, "", llm.Usage{}, b
	}
	msg, stop, usage, err := p.inner.Complete(ctx, req)
	if err == nil {
		_ = p.check(ctx)
	}
	return msg, stop, usage, err
}

func (r *taskLLMRuntime) budgetProvider(prov llm.Provider, intentID int64) llm.Provider {
	if prov == nil {
		return prov
	}
	return &budgetGuardProvider{inner: prov, s: r.s, taskID: r.taskID, intentID: intentID, agentKey: r.agentKey}
}

// Engine pre-dispatch checks catch a task that is already over budget before it
// claims another intent or starts another planner round. The provider guard
// catches budget exhaustion during a run.
func (e *Engine) taskBudgetExceeded(t *Task) *budgetExceededError {
	if e == nil || e.m == nil || t == nil {
		return nil
	}
	return budgetExceededFor(e.m.pg, t, "")
}

func (e *Engine) pauseTaskForBudget(t *Task, reason string) {
	if e == nil || e.m == nil || t == nil || e.IsPaused(t.ID) {
		return
	}
	if st := t.lifecycleSnapshot(); st.Paused || isTerminalStatus(st.Status) {
		return
	}
	e.Pause(t.ID, agent.AbortPausedByBudget)
	if err := e.m.ApplyTaskPauseOriginReason(t.ID, "paused_by_budget", false); err != nil {
		log.Printf("[budget] task %s persist pause failed: %v", t.ID, err)
	}
	log.Printf("[budget] task %s paused before dispatch: %s", t.ID, reason)
}

// taskBudgetStatus is the queryable budget state: limits, usage so far, and the
// persisted pause reason (paused_by_budget when enforcement stopped the task).
func (s *Server) taskBudgetStatus(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "invalid task id")
		return
	}
	t, ok := s.m.Task(strconv.FormatInt(id, 10))
	if !ok || t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	total, err := pg.LLMTaskCostUSD(t.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	daily, err := pg.LLMTaskDailyCostUSD(t.ID, time.Now().UTC())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	run := 0.0
	if runID != "" {
		run, err = pg.LLMTaskRunCostUSD(t.ID, runID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	st := t.lifecycleSnapshot()
	resp := map[string]any{
		"task_id": t.ID, "budget_usd": t.BudgetUSD, "daily_budget_usd": t.DailyBudgetUSD,
		"run_budget_usd": t.RunBudgetUSD, "used_usd": total, "daily_used_usd": daily,
		"paused": st.Paused, "pause_reason": st.PauseReason,
	}
	if runID != "" {
		resp["run_id"], resp["run_used_usd"] = runID, run
	}
	writeJSON(w, 200, resp)
}

func (s *Server) setTaskBudgets(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "invalid task id")
		return
	}
	var body struct {
		BudgetUSD      *float64 `json:"budget_usd"`
		DailyBudgetUSD *float64 `json:"daily_budget_usd"`
		RunBudgetUSD   *float64 `json:"run_budget_usd"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.SetTaskBudgets(id, body.BudgetUSD, body.DailyBudgetUSD, body.RunBudgetUSD); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if t, ok := s.m.Task(strconv.FormatInt(id, 10)); ok && t != nil {
		if body.BudgetUSD != nil {
			t.BudgetUSD = *body.BudgetUSD
		}
		if body.DailyBudgetUSD != nil {
			t.DailyBudgetUSD = *body.DailyBudgetUSD
		}
		if body.RunBudgetUSD != nil {
			t.RunBudgetUSD = *body.RunBudgetUSD
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
