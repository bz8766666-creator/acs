package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestImportCairnProjectIdempotent(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	ns := time.Now().UnixNano()
	pid := fmt.Sprintf("p-test-%d", ns)
	projectName := fmt.Sprintf("Cairn legacy test %d", ns)
	host := fmt.Sprintf("cairn-%d.example", ns)
	ip := fmt.Sprintf("fd00::%x:%x", uint16(ns), uint16(ns>>16))
	endpoint := fmt.Sprintf("/legacy-%d/login", ns)
	created := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	concluded := created.Add(time.Minute)

	var taskID int64
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM cairn_id_map WHERE old_project_id=$1`, pid)
		_, _ = d.Exec(`DELETE FROM cairn_evidence WHERE old_project_id=$1`, pid)
		if taskID > 0 {
			_, _ = d.Exec(`DELETE FROM integration_runs WHERE task_id=$1`, taskID)
			_, _ = d.DeleteTaskCascade(taskID, true, true, true)
		}
	})

	p := &CairnImportProject{
		ProjectID: pid, Title: projectName, Origin: "legacy origin", Goal: "legacy goal",
		Status: "active", CreatedAt: created,
		Facts: []CairnImportFact{
			{ID: "origin", Description: "legacy origin", CreatedAt: created},
			{ID: "goal", Description: "legacy goal", CreatedAt: created},
			{ID: "f001", Description: "found a login form", CreatedAt: created},
		},
		Intents: []CairnImportIntent{
			{ID: "i001", Description: "enumerate login", Creator: "planner", Worker: "w1", ToFactID: "f001", CreatedAt: created, ConcludedAt: &concluded},
			{ID: "i002", Description: "try admin", Creator: "planner", CreatedAt: created},
		},
		IntentSources: []CairnImportIntentSource{{IntentID: "i001", FactID: "origin"}},
		Hints:         []CairnImportHint{{ID: "h001", Content: "check /login", Creator: "human", CreatedAt: created}},
		Assets: []CairnImportAsset{
			{ID: "a001", Kind: "root_domain", Value: host, CreatedAt: created, Type: "root_domain", Domain: host, RootDomain: host},
			{ID: "a002", Kind: "ip", Value: ip, CreatedAt: created, Type: "ip", IP: ip},
			{ID: "a003", Kind: "service", Value: host + ":443", CreatedAt: created, Type: "service", ServiceType: "other", Domain: host, RootDomain: host, Port: 443, ServiceName: "https"},
			{ID: "a004", Kind: "endpoint", Value: "GET " + endpoint, CreatedAt: created, Type: "endpoint", Method: "GET", URL: endpoint},
		},
		AssetLinks: []CairnImportAssetLink{
			{AssetID: "a001", RefKind: "fact", RefID: "origin"},
			{AssetID: "a003", RefKind: "intent", RefID: "i001"},
			{AssetID: "a004", RefKind: "finding", RefID: "v001"},
		},
		Findings: []CairnImportFinding{{
			ID: "v001", Title: "Legacy SQLi", Severity: SeverityHigh, Status: FindingConfirmed,
			Description: "login is injectable", AssetID: "a004", EvidenceRef: "runs/projects/" + pid + "/e.txt",
			SourceFact: "f001", CreatedAt: created, UpdatedAt: concluded,
			EvidenceText: "Legacy Cairn evidence", EvidenceStatus: "ok",
			EvidenceSourcePath: "/legacy/e.txt", EvidenceStoredPath: "cairn-import/evidence/blobs/aa/" + strings.Repeat("a", 64),
			EvidenceSHA256: strings.Repeat("a", 64), EvidenceSize: 10,
		}},
		Receipts: []CairnImportReceipt{{
			ID: "rcpt_1", Kind: "intent", IntentID: "i001", Status: "succeeded",
			Detail: "dispatch ok", Result: `{"ok":true}`, CreatedAt: created, UpdatedAt: concluded,
		}},
	}

	res, err := d.ImportCairnProject(context.Background(), p)
	if err != nil {
		t.Fatalf("import project: %v", err)
	}
	taskID = res.TaskID
	if res.Reused || taskID == 0 {
		t.Fatalf("first import result: %+v", res)
	}
	for name, want := range map[string]int{
		"projects": 1, "tasks": 1, "facts": 3, "intents": 2, "hints": 1,
		"assets": 4, "findings": 1, "receipts": 1, "evidence": 1,
		"nodes": 6, "edges": 3, "anchors": 3, "intent_sources": 1, "asset_links": 3,
	} {
		if got := res.Written[name]; got != want {
			t.Errorf("written[%s] = %d, want %d (all=%v warnings=%v)", name, got, want, res.Written, res.Warnings)
		}
	}
	if len(res.Skipped) != 0 {
		t.Errorf("unexpected skipped: %v", res.Skipped)
	}

	var status, name, description, goal, remark string
	var paused bool
	if err := d.QueryRow(`SELECT status, paused, name, description, goal, remark FROM tasks WHERE id=$1`, taskID).
		Scan(&status, &paused, &name, &description, &goal, &remark); err != nil {
		t.Fatal(err)
	}
	if status != "created" || !paused || name != projectName || description != "legacy origin" || goal != "legacy goal" {
		t.Fatalf("task row = status %q paused %v name %q desc %q goal %q", status, paused, name, description, goal)
	}
	if !strings.Contains(remark, pid) {
		t.Fatalf("task remark = %q, want legacy project id", remark)
	}
	var expID int64
	if err := d.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, taskID).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	var origins, goals int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND state='origin'`, expID).Scan(&origins); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='goal'`, expID).Scan(&goals); err != nil {
		t.Fatal(err)
	}
	if origins != 1 || goals != 1 {
		t.Fatalf("origin/goal nodes = %d/%d", origins, goals)
	}
	var intentState string
	if err := d.QueryRow(`SELECT state FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND payload->>'legacy_cairn_id'='i001'`, expID).Scan(&intentState); err != nil {
		t.Fatal(err)
	}
	if intentState != "done" {
		t.Fatalf("concluded intent state = %q", intentState)
	}
	var source, findingStatus, findingName, evidence, sourceRef string
	var findingID int64
	if err := d.QueryRow(`SELECT id, source, status, name, evidence, source_ref FROM findings WHERE task_id=$1`, taskID).
		Scan(&findingID, &source, &findingStatus, &findingName, &evidence, &sourceRef); err != nil {
		t.Fatal(err)
	}
	if source != FindingSourceImport || findingStatus != FindingConfirmed || findingName != "Legacy SQLi" ||
		!strings.Contains(evidence, "Legacy Cairn evidence") || sourceRef != "cairn:"+pid+"/v001" {
		t.Fatalf("finding row = %s/%s/%s/%q/%q", source, findingStatus, findingName, evidence, sourceRef)
	}
	var mapTask, mapFinding int64
	var mapTable string
	if err := d.QueryRow(`SELECT new_task_id FROM cairn_id_map WHERE entity='project' AND old_project_id=$1 AND old_id=$1`, pid).Scan(&mapTask); err != nil {
		t.Fatal(err)
	}
	if mapTask != taskID {
		t.Fatalf("project map task = %d, want %d", mapTask, taskID)
	}
	if err := d.QueryRow(`SELECT canonical_table, canonical_id FROM cairn_id_map WHERE entity='finding' AND old_project_id=$1 AND old_id='v001'`, pid).
		Scan(&mapTable, &mapFinding); err != nil {
		t.Fatal(err)
	}
	if mapTable != "findings" || mapFinding != findingID {
		t.Fatalf("finding map = %s/%d, want findings/%d", mapTable, mapFinding, findingID)
	}
	var evStatus, evPath string
	if err := d.QueryRow(`SELECT status, stored_path FROM cairn_evidence WHERE entity='finding' AND old_project_id=$1 AND old_id='v001'`, pid).
		Scan(&evStatus, &evPath); err != nil {
		t.Fatal(err)
	}
	if evStatus != "ok" || !strings.Contains(evPath, "cairn-import/evidence/blobs/aa/") {
		t.Fatalf("evidence row = %q %q", evStatus, evPath)
	}
	var runKind, runTool, runState, runID, runResult string
	if err := d.QueryRow(`SELECT kind, tool, state, run_id, result FROM integration_runs WHERE task_id=$1`, taskID).
		Scan(&runKind, &runTool, &runState, &runID, &runResult); err != nil {
		t.Fatal(err)
	}
	if runKind != "cairn_receipt" || runTool != "intent" || runState != "done" || runID != "rcpt_1" || runResult != `{"ok":true}` {
		t.Fatalf("receipt row = %s/%s/%s/%s/%q", runKind, runTool, runState, runID, runResult)
	}

	// A rerun must reuse the project mapping and create no duplicate task/node.
	again, err := d.ImportCairnProject(context.Background(), p)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if !again.Reused || again.TaskID != taskID {
		t.Fatalf("second import result = %+v", again)
	}
	var taskCount, nodeCount, findingCount, mapCount int
	if err := d.QueryRow(`SELECT count(*) FROM tasks WHERE name=$1`, projectName).Scan(&taskCount); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, expID).Scan(&nodeCount); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM findings WHERE task_id=$1`, taskID).Scan(&findingCount); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM cairn_id_map WHERE old_project_id=$1`, pid).Scan(&mapCount); err != nil {
		t.Fatal(err)
	}
	if taskCount != 1 || nodeCount != 7 || findingCount != 1 || mapCount != 13 {
		t.Fatalf("rerun duplicates: tasks=%d nodes=%d findings=%d maps=%d", taskCount, nodeCount, findingCount, mapCount)
	}
}

func TestMapCairnAssetValues(t *testing.T) {
	cases := []struct {
		kind, value, typ, domain, ip, svcType, svcName string
		port                                           int
	}{
		{"root_domain", "Example.COM.", "root_domain", "example.com", "", "", "", 0},
		{"subdomain", "APP.Example.com", "subdomain", "app.example.com", "", "", "", 0},
		{"ip", "198.51.100.7", "ip", "", "198.51.100.7", "", "", 0},
		{"service", "example.com:443", "service", "example.com", "", "other", "https", 443},
		{"service", "https://example.com/login", "service", "", "", "http", "", 0},
		{"service", "10.0.0.5:22", "service", "", "10.0.0.5", "other", "ssh", 22},
		{"app", "ExampleApp", "app", "", "", "", "", 0},
	}
	for _, c := range cases {
		spec, err := MapCairnAsset(c.kind, c.value)
		if err != nil {
			t.Errorf("%s %q: %v", c.kind, c.value, err)
			continue
		}
		if spec.Type != c.typ || spec.Domain != c.domain || spec.IP != c.ip ||
			spec.ServiceType != c.svcType || spec.ServiceName != c.svcName || spec.Port != c.port {
			t.Errorf("%s %q => %+v", c.kind, c.value, spec)
		}
	}
	spec, err := MapCairnAsset("endpoint", "post /api/login")
	if err != nil || spec.Method != "POST" || spec.URL != "/api/login" {
		t.Errorf("endpoint mapping = %+v err=%v", spec, err)
	}
	if _, err := MapCairnAsset("ip", "not-an-ip"); err == nil {
		t.Fatal("invalid ip accepted")
	}
	if _, err := MapCairnAsset("mystery", "x"); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestCairnTaskAndReceiptStateMapping(t *testing.T) {
	for _, tc := range []struct {
		old, status, reason string
		paused              bool
	}{
		{"active", "created", "cairn legacy project; imported paused for review", true},
		{"stopped", "paused", "cairn legacy project stopped", true},
		{"completed", "done", "", false},
		{"", "created", "cairn legacy project; imported paused for review", true},
	} {
		status, paused, reason := cairnTaskStatus(tc.old)
		if status != tc.status || paused != tc.paused || reason != tc.reason {
			t.Errorf("task status %q => %q/%v/%q", tc.old, status, paused, reason)
		}
	}
	for _, tc := range []struct {
		old, state string
		isErr      bool
	}{
		{"accepted", "running", false},
		{"running", "running", false},
		{"succeeded", "done", false},
		{"failed", "failed", true},
		{"cancelled", "failed", true},
	} {
		state, isErr := cairnReceiptState(tc.old)
		if state != tc.state || isErr != tc.isErr {
			t.Errorf("receipt state %q => %q/%v", tc.old, state, isErr)
		}
	}
}

func TestCairnImportRunAndMap(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	ctx := context.Background()
	runID, err := d.CreateCairnImportRun(ctx, CairnImportRun{
		Mode: "apply", SourceKind: "sqlite", SourceRef: "/legacy/cairn.db",
		SourceHash: "abc123", Options: json.RawMessage(`{"dry_run":false}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM cairn_import_runs WHERE id=$1`, runID) })
	if err := d.FinishCairnImportRun(ctx, runID, "succeeded", json.RawMessage(`{"projects":{"written":1}}`), ""); err != nil {
		t.Fatal(err)
	}
	var status, kind, ref, hash, counts string
	if err := d.QueryRow(`SELECT status, source_kind, source_ref, source_hash, counts::text FROM cairn_import_runs WHERE id=$1`, runID).
		Scan(&status, &kind, &ref, &hash, &counts); err != nil {
		t.Fatal(err)
	}
	if status != "succeeded" || kind != "sqlite" || ref != "/legacy/cairn.db" || hash != "abc123" ||
		!strings.Contains(counts, `"projects"`) {
		t.Fatalf("import run row = %s/%s/%s/%s/%s", status, kind, ref, hash, counts)
	}
	if _, err := d.CreateCairnImportRun(ctx, CairnImportRun{Mode: "bogus"}); err == nil {
		t.Fatal("invalid cairn import mode was accepted")
	}
	pid := fmt.Sprintf("p-map-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM cairn_id_map WHERE old_project_id=$1`, pid) })
	if err := d.SaveCairnIDMap(ctx, CairnIDMapRow{
		Entity: "strix_run", OldProjectID: pid, OldID: "run-1",
		CanonicalTable: "strix_scans", CanonicalRef: "run-1",
		Legacy: json.RawMessage(`{"run_id":"run-1"}`),
	}); err != nil {
		t.Fatal(err)
	}
	row, err := d.CairnIDMap(ctx, "strix_run", pid, "run-1")
	if err != nil || row == nil {
		t.Fatalf("map lookup: row=%+v err=%v", row, err)
	}
	if row.CanonicalTable != "strix_scans" || row.CanonicalRef != "run-1" || row.NewTaskID != 0 ||
		!strings.Contains(string(row.Legacy), "run-1") {
		t.Fatalf("map row = %+v", row)
	}
	missing, err := d.CairnIDMap(ctx, "strix_run", pid, "run-missing")
	if err != nil || missing != nil {
		t.Fatalf("missing map = %+v err=%v", missing, err)
	}
}

func TestCairnRetirementDBHelpers(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	ctx := context.Background()
	runID, err := d.CreateCairnImportRun(ctx, CairnImportRun{
		Mode: "apply", SourceKind: "sqlite", SourceRef: "test", SourceHash: "hash1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM cairn_import_runs WHERE id=$1`, runID) })
	running, err := d.CairnImportRunsRunning(ctx)
	if err != nil || running < 1 {
		t.Fatalf("running import count = %d err=%v", running, err)
	}
	if err := d.FinishCairnImportRun(ctx, runID, "succeeded", json.RawMessage(`{"projects":{"written":1}}`), ""); err != nil {
		t.Fatal(err)
	}
	latest, err := d.LatestCairnImportRun(ctx, "apply")
	if err != nil || latest == nil || latest.ID != runID || latest.Status != "succeeded" ||
		latest.SourceHash != "hash1" || !strings.Contains(string(latest.Counts), "projects") {
		t.Fatalf("latest import run = %+v err=%v", latest, err)
	}

	task, err := d.CreateTask("cairn retire helper", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	alive, err := d.CairnTaskAlive(ctx, task.ID)
	if err != nil || !alive {
		t.Fatalf("created task alive = %v err=%v", alive, err)
	}

	pid := fmt.Sprintf("p-retire-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM cairn_evidence WHERE old_project_id=$1`, pid) })
	if err := d.RecordCairnEvidence(ctx, CairnEvidenceRecord{
		Entity: "finding", OldProjectID: pid, OldID: "v1", Ref: "e.txt",
		Status: "ok", StoredPath: "cairn-import/evidence/blobs/aa/" + strings.Repeat("a", 64),
		SHA256: strings.Repeat("a", 64), SizeBytes: 5,
	}); err != nil {
		t.Fatal(err)
	}
	entries, err := d.ListCairnEvidence(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Entity == "finding" && e.OldProjectID == pid && e.OldID == "v1" {
			found = true
			if e.Status != "ok" || e.SizeBytes != 5 || e.StoredPath == "" {
				t.Fatalf("evidence entry = %+v", e)
			}
		}
	}
	if !found {
		t.Fatal("recorded cairn evidence not listed")
	}
	if err := d.DeleteTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if alive, err := d.CairnTaskAlive(ctx, task.ID); err != nil || alive {
		t.Fatalf("deleted task alive = %v err=%v", alive, err)
	}

	ro, err := OpenReadOnly(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })
	if _, err := ro.ExecContext(ctx, `INSERT INTO cairn_import_runs(mode, status) VALUES ('apply','running')`); err == nil {
		t.Fatal("read-only connection accepted an INSERT")
	}
}
