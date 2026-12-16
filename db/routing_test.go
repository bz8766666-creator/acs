package db

import (
	"fmt"
	"testing"
	"time"
)

func TestRoutingPolicyStateTransitionsPersist(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	policy := &LLMRoutingPolicy{
		Name: "t-routing-" + fmt.Sprint(time.Now().UnixNano()),
		Tiers: []LLMRoutingTier{
			{Name: "low", ProfileIDs: []int64{1}},
			{Name: "high", ProfileIDs: []int64{2}},
		},
		EscalateAfter: 2, DowngradeAfter: 2, CriticalPriority: 9, CriticalFailures: 3,
	}
	pid, err := d.SaveLLMRoutingPolicy(policy)
	if err != nil {
		t.Fatal(err)
	}
	policy.ID = pid
	t.Cleanup(func() { _ = d.DeleteLLMRoutingPolicy(pid) })
	task, err := d.CreateTask("routing state test", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	if err := d.SetTaskRoutingPolicy(task.ID, &pid); err != nil {
		t.Fatal(err)
	}
	// Fresh intent starts at low tier.
	st, err := d.GetLLMRoutingState(task.ID, 77, "worker")
	if err != nil || st != nil {
		t.Fatalf("fresh state = %+v err=%v", st, err)
	}
	applied, err := d.ApplyLLMRoutingOutcome(policy, task.ID, 77, "worker", 0, false, "", 1, false, "boom-1")
	if err != nil || applied.TierIndex != 0 || applied.ConsecutiveFailures != 1 {
		t.Fatalf("after fail 1: %+v err=%v", applied, err)
	}
	applied, err = d.ApplyLLMRoutingOutcome(policy, task.ID, 77, "worker", 0, false, "", 1, false, "boom-2")
	if err != nil || applied.TierIndex != 1 || applied.ConsecutiveFailures != 0 {
		t.Fatalf("after fail 2 (escalate): %+v err=%v", applied, err)
	}
	// Reload through a fresh DB handle-equivalent query: state is persisted.
	st, err = d.GetLLMRoutingState(task.ID, 77, "worker")
	if err != nil || st == nil || st.TierIndex != 1 {
		t.Fatalf("reload state: %+v err=%v", st, err)
	}
	applied, err = d.ApplyLLMRoutingOutcome(policy, task.ID, 77, "worker", 1, false, "", 2, true, "")
	if err != nil || applied.TierIndex != 1 || applied.ConsecutiveSuccess != 1 {
		t.Fatalf("after success 1: %+v err=%v", applied, err)
	}
	applied, err = d.ApplyLLMRoutingOutcome(policy, task.ID, 77, "worker", 1, false, "", 2, true, "")
	if err != nil || applied.TierIndex != 0 || applied.ConsecutiveSuccess != 0 {
		t.Fatalf("after success 2 (downgrade): %+v err=%v", applied, err)
	}
	// A new intent does not inherit the previous intent's state.
	st, err = d.GetLLMRoutingState(task.ID, 78, "worker")
	if err != nil || st != nil {
		t.Fatalf("new intent state = %+v err=%v", st, err)
	}
}
