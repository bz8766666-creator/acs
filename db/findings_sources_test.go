package db

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestFindingCandidateKeyIsStable(t *testing.T) {
	a := FindingCandidateKey("strix", "run-1/finding-2", "sqli", "SQL 注入", []int64{2, 1})
	b := FindingCandidateKey("STRIX", " run-1/finding-2 ", "x", "y", nil)
	if a != b {
		t.Fatalf("source_ref key must ignore unrelated title/assets: %s != %s", a, b)
	}
	if FindingCandidateKey("strix", "run-1", "sqli", "x", nil) == FindingCandidateKey("strix", "run-2", "sqli", "x", nil) {
		t.Fatal("different source_ref must produce different keys")
	}
	if FindingCandidateKey("strix", "", "sqli", "x", []int64{1}) == FindingCandidateKey("strix", "", "sql", "x", []int64{1}) {
		t.Fatal("semantic fallback must include vulnclass")
	}
}

func TestFindingCandidateDedupPendingAndReproductionGate(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	vc := fmt.Sprintf("__candidate_%d__", time.Now().UnixNano())
	task, err := d.CreateTask("candidate dedup", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM findings WHERE task_id=$1`, task.ID)
		_ = d.DeleteTask(task.ID)
	})
	in := FindingCandidateInput{
		TaskID: task.ID, VulnClass: vc, Name: "candidate", Severity: SeverityHigh,
		Summary: "summary", Evidence: "candidate evidence", Source: FindingSourceStrix,
		SourceRef: "run-1/finding-1",
	}
	id1, inserted, err := d.AddFindingCandidate(in)
	if err != nil || !inserted {
		t.Fatalf("first candidate: id=%d inserted=%v err=%v", id1, inserted, err)
	}
	id2, inserted2, err := d.AddFindingCandidate(in)
	if err != nil || inserted2 || id2 != id1 {
		t.Fatalf("duplicate candidate: id=%d inserted=%v err=%v (want %d/false)", id2, inserted2, err, id1)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM findings WHERE task_id=$1 AND vulnclass=$2`, task.ID, vc).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate polluted findings: count=%d err=%v", count, err)
	}
	f, err := d.GetFinding(id1)
	if err != nil || f == nil || f.Status != FindingPending || f.Source != FindingSourceStrix || f.SourceRef != "run-1/finding-1" {
		t.Fatalf("candidate provenance: %+v err=%v", f, err)
	}
	if _, err := d.SetFindingStatus(id1, FindingConfirmed); !errors.Is(err, ErrFindingStatusTransition) {
		t.Fatalf("external pending->confirmed should require reproduction, got %v", err)
	}
	if _, err := d.SetFindingStatus(id1, FindingInProgress); err != nil {
		t.Fatalf("pending->in_progress: %v", err)
	}
	if _, err := d.SetFindingStatus(id1, FindingConfirmed); err != nil {
		t.Fatalf("in_progress->confirmed: %v", err)
	}
}

func TestExternalCandidateNotCountedByNoResult(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	vc := fmt.Sprintf("__no_result_candidate_%d__", time.Now().UnixNano())
	task, err := d.CreateTask("no-result candidate", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM findings WHERE task_id=$1`, task.ID)
		_ = d.DeleteTask(task.ID)
	})
	if _, _, err := d.AddFindingCandidate(FindingCandidateInput{
		TaskID: task.ID, VulnClass: vc, Name: "candidate", Severity: SeverityHigh,
		Summary: "summary", Source: FindingSourceStrix, SourceRef: "run-no-result",
	}); err != nil {
		t.Fatal(err)
	}
	n, err := d.CountQualifyingFindings(task.ID, "")
	if err != nil || n != 0 {
		t.Fatalf("pending external candidate counted: n=%d err=%v", n, err)
	}
	if _, err := d.AddFinding(task.ID, 0, vc, "native", SeverityHigh, "summary", "evidence", "worker", nil); err != nil {
		t.Fatal(err)
	}
	n, err = d.CountQualifyingFindings(task.ID, "")
	if err != nil || n != 1 {
		t.Fatalf("native finding should count: n=%d err=%v", n, err)
	}
}

func TestFindingStatusTransitionRules(t *testing.T) {
	if err := ValidateFindingStatusTransition(FindingPending, FindingConfirmed, FindingSourceNative); err != nil {
		t.Fatalf("native pending->confirmed should stay allowed: %v", err)
	}
	if err := ValidateFindingStatusTransition(FindingPending, FindingConfirmed, FindingSourceStrix); !errors.Is(err, ErrFindingStatusTransition) {
		t.Fatalf("external candidate pending->confirmed must be rejected, got %v", err)
	}
	if err := ValidateFindingStatusTransition(FindingPending, FindingInProgress, FindingSourceStrix); err != nil {
		t.Fatalf("external pending->in_progress: %v", err)
	}
	if err := ValidateFindingStatusTransition(FindingInProgress, FindingConfirmed, FindingSourceStrix); err != nil {
		t.Fatalf("external in_progress->confirmed: %v", err)
	}
	if err := ValidateFindingStatusTransition(FindingPending, FindingResolved, FindingSourceExternal); !errors.Is(err, ErrFindingStatusTransition) {
		t.Fatalf("external pending->resolved must be rejected, got %v", err)
	}
	if err := ValidateFindingStatusTransition(FindingConfirmed, FindingFixed, FindingSourceExternal); err != nil {
		t.Fatalf("confirmed external -> fixed: %v", err)
	}
}
