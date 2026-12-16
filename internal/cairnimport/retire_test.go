package cairnimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

type fakeRetireStore struct {
	run      *db.CairnImportRun
	running  int
	maps     map[string]*db.CairnIDMapRow
	alive    map[int64]bool
	evidence []db.CairnEvidenceEntry
}

func retireMapKey(entity, pid, id string) string { return entity + "\x00" + pid + "\x00" + id }

func (f *fakeRetireStore) LatestCairnImportRun(context.Context, string) (*db.CairnImportRun, error) {
	return f.run, nil
}
func (f *fakeRetireStore) CairnImportRunsRunning(context.Context) (int, error) {
	return f.running, nil
}
func (f *fakeRetireStore) CairnIDMap(_ context.Context, entity, oldProjectID, oldID string) (*db.CairnIDMapRow, error) {
	return f.maps[retireMapKey(entity, oldProjectID, oldID)], nil
}
func (f *fakeRetireStore) CairnTaskAlive(_ context.Context, taskID int64) (bool, error) {
	return f.alive[taskID], nil
}
func (f *fakeRetireStore) ListCairnEvidence(context.Context) ([]db.CairnEvidenceEntry, error) {
	return f.evidence, nil
}

func storedEvidence(t *testing.T, dataDir, content string) (rel, sha string, size int64) {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	sha = hex.EncodeToString(sum[:])
	rel = filepath.Join("cairn-import", "evidence", "blobs", sha[:2], sha)
	writeFile(t, filepath.Join(dataDir, rel), content)
	return rel, sha, int64(len(content))
}

func TestVerifyRetirementChecksImportAndEvidence(t *testing.T) {
	dbPath := createLegacyDB(t, legacySchema, legacySeed)
	src, err := OpenSQLiteSource(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	info, err := src.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	rel, sha, size := storedEvidence(t, dataDir, "proof-of-sqli\n")
	store := &fakeRetireStore{
		run:   &db.CairnImportRun{ID: 7, Mode: "apply", Status: "succeeded", SourceHash: info.SHA256},
		maps:  map[string]*db.CairnIDMapRow{retireMapKey("project", "p001", "p001"): {NewTaskID: 42}},
		alive: map[int64]bool{42: true},
		evidence: []db.CairnEvidenceEntry{
			{Entity: "finding", OldProjectID: "p001", OldID: "v001", Ref: "runs/projects/p001/evi.txt",
				Status: "ok", StoredPath: rel, SHA256: sha, SizeBytes: size},
			{Entity: "finding", OldProjectID: "p001", OldID: "v002", Ref: "projects/p001/missing.txt",
				Status: "missing"},
		},
	}
	rep, err := VerifyRetirement(context.Background(), src, store, RetireOptions{
		DataDir: dataDir, AllowMissingEvidence: true,
		Now: func() time.Time { return time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("retirement verification failed: %v", rep.Failures)
	}
	if rep.ImportRunID != 7 || rep.Projects != 1 || rep.MappedProjects != 1 || rep.SourceHash != info.SHA256 {
		t.Fatalf("report summary: %+v", rep)
	}
	if rep.Evidence.Total != 2 || rep.Evidence.OK != 1 || rep.Evidence.Missing != 1 ||
		rep.Evidence.FilesChecked != 1 || rep.Evidence.FilesVerified != 1 || rep.Evidence.FilesMissing != 0 {
		t.Fatalf("evidence report: %+v", rep.Evidence)
	}
	// Strict mode must reject the missing evidence.
	strict, err := VerifyRetirement(context.Background(), src, store, RetireOptions{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if strict.OK || len(strict.Failures) == 0 {
		t.Fatalf("strict mode accepted missing evidence: %+v", strict)
	}
	// A corrupted stored file must fail even when missing evidence is allowed.
	writeFile(t, filepath.Join(dataDir, rel), "tampered")
	corrupt, err := VerifyRetirement(context.Background(), src, store, RetireOptions{
		DataDir: dataDir, AllowMissingEvidence: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if corrupt.OK || corrupt.Evidence.FilesCorrupt != 1 {
		t.Fatalf("corrupt evidence not detected: %+v", corrupt)
	}
}

func TestVerifyRetirementRejectsUnmappedOrStaleImport(t *testing.T) {
	dbPath := createLegacyDB(t, legacySchema, legacySeed)
	src, err := OpenSQLiteSource(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	info, err := src.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Project map missing, task dead, running import, and stale hash.
	store := &fakeRetireStore{
		run:     &db.CairnImportRun{ID: 1, Mode: "apply", Status: "failed", SourceHash: "stale"},
		running: 1,
		maps:    map[string]*db.CairnIDMapRow{},
		alive:   map[int64]bool{},
	}
	rep, err := VerifyRetirement(context.Background(), src, store, RetireOptions{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("failed retired snapshot was accepted")
	}
	joined := strings.Join(rep.Failures, " | ")
	for _, want := range []string{"succeeded", "不一致", "running", "没有导入任务映射", "证据引用没有导入记录"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failure list missing %q: %s", want, joined)
		}
	}
	// A successful run with a live mapping/evidence but a different hash is still rejected.
	store.run = &db.CairnImportRun{ID: 2, Mode: "apply", Status: "succeeded", SourceHash: info.SHA256}
	store.running = 0
	store.maps[retireMapKey("project", "p001", "p001")] = &db.CairnIDMapRow{NewTaskID: 42}
	store.alive[42] = true
	rep, err = VerifyRetirement(context.Background(), src, store, RetireOptions{DataDir: t.TempDir(), AllowMissingEvidence: true})
	if err != nil {
		t.Fatal(err)
	}
	// The source fixture has two finding evidence refs and no evidence rows, so it
	// still fails completeness, but the successful run itself is no longer flagged.
	if strings.Contains(strings.Join(rep.Failures, "|"), "最近一次 apply 导入状态") {
		t.Fatalf("successful run was still rejected: %v", rep.Failures)
	}
}

func TestVerifyRetirementStrixRuns(t *testing.T) {
	schema := `CREATE TABLE projects (
        id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT NOT NULL, bootstrap_enabled INTEGER NOT NULL,
        created_at TEXT NOT NULL, reason_worker TEXT, reason_trigger TEXT, reason_started_at TEXT, reason_last_heartbeat_at TEXT);`
	dbPath := createLegacyDB(t, schema, "INSERT INTO projects(id,title,status,bootstrap_enabled,created_at) VALUES ('p001','Legacy','active',1,'2026-12-01T00:00:00Z');")
	src, err := OpenSQLiteSource(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	info, err := src.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	runsRoot := t.TempDir()
	makeStrixRun(t, runsRoot, "run-abc", "p001")
	dataDir := t.TempDir()
	store := &fakeRetireStore{
		run: &db.CairnImportRun{ID: 3, Mode: "apply", Status: "succeeded", SourceHash: info.SHA256},
		maps: map[string]*db.CairnIDMapRow{
			retireMapKey("project", "p001", "p001"):      {NewTaskID: 42},
			retireMapKey("strix_run", "p001", "run-abc"): {},
		},
		alive: map[int64]bool{42: true},
	}
	for _, name := range []string{"run.json", "coverage.json", "findings.sarif"} {
		data, err := os.ReadFile(filepath.Join(runsRoot, "run-abc", name))
		if err != nil {
			t.Fatal(err)
		}
		rel, sha, size := storedEvidence(t, dataDir, string(data))
		store.evidence = append(store.evidence, db.CairnEvidenceEntry{
			Entity: "strix_run", OldProjectID: "p001", OldID: "run-abc", Ref: name,
			Status: "ok", StoredPath: rel, SHA256: sha, SizeBytes: size,
		})
	}
	rep, err := VerifyRetirement(context.Background(), src, store, RetireOptions{
		DataDir: dataDir, StrixRunsDir: runsRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.StrixRuns != 1 || rep.StrixRunsMapped != 1 || rep.StrixArtifacts != 3 {
		t.Fatalf("strix retirement report: %+v", rep)
	}
	// Removing the strix_run map must block retirement.
	delete(store.maps, retireMapKey("strix_run", "p001", "run-abc"))
	bad, err := VerifyRetirement(context.Background(), src, store, RetireOptions{
		DataDir: dataDir, StrixRunsDir: runsRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if bad.OK || len(bad.StrixRunsUnmapped) != 1 {
		t.Fatalf("unmapped strix run accepted: %+v", bad)
	}
}
