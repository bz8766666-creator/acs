package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/strix"
)

func TestStrixPolicyLockAndReuse(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	p, err := d.GetStrixPolicy("quick")
	if err != nil {
		t.Fatal(err)
	}
	if p.ReuseHours != 6 || p.MaxScansPerDay != 6 || p.MaxTurns != 60 {
		t.Fatalf("unexpected quick policy: %+v", p)
	}
	task, err := d.CreateTask("strix policy", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM strix_coverage WHERE task_id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM strix_scan_ledger WHERE task_id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM strix_locks WHERE task_id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM strix_scans WHERE task_id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM findings WHERE task_id=$1`, task.ID)
		_ = d.DeleteTask(task.ID)
	})
	ok, err := d.AcquireStrixLock(context.Background(), "strix:test-target", "", task.ID, time.Minute)
	if err != nil || !ok {
		t.Fatalf("acquire lock: ok=%v err=%v", ok, err)
	}
	ok, err = d.AcquireStrixLock(context.Background(), "strix:test-target", "", task.ID, time.Minute)
	if err != nil || ok {
		t.Fatalf("second lock must fail: ok=%v err=%v", ok, err)
	}
	if err := d.ReleaseStrixLock(context.Background(), "strix:test-target", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateStrixScan(StrixScan{RunID: "run-reuse-" + fmt.Sprint(task.ID), TaskID: task.ID, Mode: "quick", TargetDigest: "digest-1", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	reused, err := d.FindReusableStrixScan(task.ID, "digest-1", "quick", 6)
	if err != nil || reused == nil || reused.RunID != "run-reuse-"+fmt.Sprint(task.ID) {
		t.Fatalf("reuse scan: %+v err=%v", reused, err)
	}
	if reused, err := d.FindReusableStrixScan(task.ID, "digest-1", "quick", 0); err != nil || reused != nil {
		t.Fatalf("reuse disabled: %+v err=%v", reused, err)
	}
	if err := d.RecordStrixLedger(context.Background(), task.ID, "run-reuse-"+fmt.Sprint(task.ID), "quick", []string{"https://example.test"}); err != nil {
		t.Fatal(err)
	}
	if n, err := d.StrixScansToday(task.ID); err != nil || n != 1 {
		t.Fatalf("ledger today=%d err=%v", n, err)
	}
	generated, _ := d.CreateTask("no result", "goal", nil, 0, 0)
	t.Cleanup(func() { _ = d.DeleteTask(generated.ID) })
}

func TestImportStrixArtifactsIdempotentAndCost(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	runID := fmt.Sprintf("run-test-%d", time.Now().UnixNano())
	task, err := d.CreateTask("strix import", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, fmt.Sprint(task.ID))
		_, _ = d.Exec(`DELETE FROM strix_coverage WHERE task_id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM strix_scans WHERE task_id=$1`, task.ID)
		_, _ = d.Exec(`DELETE FROM findings WHERE task_id=$1`, task.ID)
		_ = d.DeleteTask(task.ID)
	})
	files := map[string][]byte{
		"run.json":       []byte(`{"run_id":"` + runID + `","status":"completed","llm_usage":{"requests":1,"input_tokens":10,"output_tokens":5,"cost":0.75}}`),
		"coverage.json":  []byte(`{"schema_version":1,"completeness":{"complete":true},"entries":[{"surface":"auth","outcome":"reported"}]}`),
		"findings.sarif": []byte(`{"version":"2.1.0","runs":[{"results":[{"kind":"fail","ruleId":"sqli","message":{"text":"SQL Injection\n\ntest"},"properties":{"strix":{"severity":"high","id":"v1"}}}]}]}`),
	}
	arts, err := strix.LoadArtifactsFromMap(files)
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.ImportStrixArtifacts(context.Background(), task.ID, runID, arts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Inserted != 1 || res.Coverage != 1 || res.CostUSD != 0.75 {
		t.Fatalf("first import: %+v", res)
	}
	res2, err := d.ImportStrixArtifacts(context.Background(), task.ID, runID, arts)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Inserted != 0 || res2.Duplicates != 1 {
		t.Fatalf("second import not deduped: %+v", res2)
	}
	var source, status string
	if err := d.QueryRow(`SELECT source, status FROM findings WHERE task_id=$1`, task.ID).Scan(&source, &status); err != nil || source != FindingSourceStrix || status != FindingPending {
		t.Fatalf("candidate source/status: %s/%s err=%v", source, status, err)
	}
	var usd float64
	if err := d.QueryRow(`SELECT COALESCE(SUM(usd),0) FROM llm_usage WHERE task_id=$1 AND engine='strix'`, fmt.Sprint(task.ID)).Scan(&usd); err != nil || usd != 0.75 {
		t.Fatalf("strix cost: %v err=%v", usd, err)
	}
}
