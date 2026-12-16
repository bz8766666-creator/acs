package cairnimport

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	_ "modernc.org/sqlite"
)

const legacySchema = `
CREATE TABLE projects (
    id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active',
    bootstrap_enabled INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL,
    reason_worker TEXT, reason_trigger TEXT, reason_started_at TEXT, reason_last_heartbeat_at TEXT
);
CREATE TABLE facts (
    id TEXT NOT NULL, project_id TEXT NOT NULL, description TEXT NOT NULL,
    PRIMARY KEY (id, project_id)
);
CREATE TABLE intents (
    id TEXT NOT NULL, project_id TEXT NOT NULL, to_fact_id TEXT,
    description TEXT NOT NULL, creator TEXT NOT NULL, worker TEXT,
    last_heartbeat_at TEXT, created_at TEXT NOT NULL, concluded_at TEXT,
    PRIMARY KEY (id, project_id)
);
CREATE TABLE intent_sources (
    intent_id TEXT NOT NULL, project_id TEXT NOT NULL, fact_id TEXT NOT NULL,
    PRIMARY KEY (intent_id, project_id, fact_id)
);
CREATE TABLE hints (
    id TEXT NOT NULL, project_id TEXT NOT NULL, content TEXT NOT NULL,
    creator TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY (id, project_id)
);
CREATE TABLE assets (
    id TEXT NOT NULL, project_id TEXT NOT NULL, kind TEXT NOT NULL, value TEXT NOT NULL,
    dedupe_key TEXT NOT NULL, parent_id TEXT, fact_id TEXT, created_at TEXT NOT NULL,
    PRIMARY KEY (id, project_id), UNIQUE (project_id, dedupe_key)
);
CREATE TABLE asset_links (
    id INTEGER PRIMARY KEY AUTOINCREMENT, project_id TEXT NOT NULL, asset_id TEXT NOT NULL,
    ref_kind TEXT NOT NULL, ref_id TEXT NOT NULL, created_at TEXT NOT NULL,
    UNIQUE (project_id, asset_id, ref_kind, ref_id)
);
CREATE TABLE findings (
    id TEXT NOT NULL, project_id TEXT NOT NULL, title TEXT NOT NULL, severity TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'open', description TEXT, asset_id TEXT, evidence_ref TEXT,
    source_fact_id TEXT, retest_of TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
    PRIMARY KEY (id, project_id)
);
CREATE TABLE receipts (
    id TEXT PRIMARY KEY, project_id TEXT NOT NULL, kind TEXT NOT NULL, intent_id TEXT,
    status TEXT NOT NULL, detail TEXT, error TEXT, result TEXT,
    created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
`

func createLegacyDB(t *testing.T, schema, seed string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cairn.db")
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(schema); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	if seed != "" {
		if _, err := d.Exec(seed); err != nil {
			t.Fatalf("seed legacy db: %v", err)
		}
	}
	return path
}

const legacySeed = `
INSERT INTO projects(id,title,status,bootstrap_enabled,created_at) VALUES
 ('p001','Legacy project','active',1,'2026-12-01T00:00:00Z');
INSERT INTO facts(id,project_id,description) VALUES
 ('origin','p001','origin from legacy'),
 ('goal','p001','goal from legacy'),
 ('f001','p001','found login form');
INSERT INTO intents(id,project_id,to_fact_id,description,creator,worker,created_at,concluded_at) VALUES
 ('i001','p001','f001','enumerate login','planner','w1','2026-12-01T00:01:00Z','2026-12-01T00:02:00Z'),
 ('i002','p001',NULL,'try admin path','planner',NULL,'2026-12-01T00:03:00Z',NULL);
INSERT INTO intent_sources(intent_id,project_id,fact_id) VALUES
 ('i001','p001','origin'),('i002','p001','f001');
INSERT INTO hints(id,project_id,content,creator,created_at) VALUES
 ('h001','p001','check /login','human','2026-12-01T00:00:30Z');
INSERT INTO assets(id,project_id,kind,value,dedupe_key,parent_id,fact_id,created_at) VALUES
 ('a001','p001','root_domain','Example.COM','root_domain|example.com',NULL,'origin','2026-12-01T00:00:10Z'),
 ('a002','p001','ip','93.184.216.34','ip|93.184.216.34','a001',NULL,'2026-12-01T00:00:11Z'),
 ('a003','p001','service','example.com:443','service|example.com:443','a002',NULL,'2026-12-01T00:00:12Z'),
 ('a004','p001','endpoint','GET /login','endpoint|GET /login','a003',NULL,'2026-12-01T00:00:13Z'),
 ('a005','p001','app','ExampleApp','app|exampleapp',NULL,NULL,'2026-12-01T00:00:14Z'),
 ('a006','p001','ip','not-an-ip','ip|not-an-ip',NULL,NULL,'2026-12-01T00:00:15Z');
INSERT INTO asset_links(project_id,asset_id,ref_kind,ref_id,created_at) VALUES
 ('p001','a001','fact','origin','2026-12-01T00:00:20Z'),
 ('p001','a003','intent','i001','2026-12-01T00:00:21Z'),
 ('p001','a004','finding','v001','2026-12-01T00:00:22Z');
INSERT INTO findings(id,project_id,title,severity,status,description,asset_id,evidence_ref,source_fact_id,retest_of,created_at,updated_at) VALUES
 ('v001','p001','SQL Injection','high','verified','login is injectable','a004','runs/projects/p001/evi.txt','f001',NULL,'2026-12-01T00:10:00Z','2026-12-01T00:11:00Z'),
 ('v002','p001','Info leak','info','open','minor info','', 'projects/p001/missing.txt','',NULL,'2026-12-01T00:12:00Z','2026-12-01T00:12:00Z');
INSERT INTO receipts(id,project_id,kind,intent_id,status,detail,error,result,created_at,updated_at) VALUES
 ('rcpt_1','p001','intent','i001','succeeded','dispatch ok',NULL,'{"ok":true}','2026-12-01T00:04:00Z','2026-12-01T00:05:00Z');
`

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
}

func makeStrixRun(t *testing.T, root, runID, markerProject string) {
	t.Helper()
	dir := filepath.Join(root, runID)
	writeFile(t, filepath.Join(dir, "run.json"),
		`{"run_id":"`+runID+`","status":"completed","llm_usage":{"requests":1,"input_tokens":10,"output_tokens":5,"cost":0.5}}`)
	writeFile(t, filepath.Join(dir, "coverage.json"),
		`{"schema_version":1,"completeness":{"complete":true},"entries":[{"surface":"auth","outcome":"reported"}]}`)
	writeFile(t, filepath.Join(dir, "findings.sarif"),
		`{"version":"2.1.0","runs":[{"results":[{"kind":"fail","ruleId":"sqli","message":{"text":"SQL Injection\n\ntest"},"properties":{"strix":{"severity":"high","id":"v1"}}}]}]}`)
	if markerProject != "" {
		writeFile(t, filepath.Join(dir, ".cairn-pushed-"+markerProject+".json"), `{}`)
	}
}

func TestDryRunCountsEvidenceAndStrix(t *testing.T) {
	dbPath := createLegacyDB(t, legacySchema, legacySeed)
	work := t.TempDir()
	evidenceContent := "proof-of-sqli\n"
	writeFile(t, filepath.Join(work, "runs", "projects", "p001", "evi.txt"), evidenceContent)
	strixRoot := filepath.Join(work, "strix_runs")
	makeStrixRun(t, strixRoot, "run-abc", "p001")
	dataDir := filepath.Join(t.TempDir(), "data")
	evidenceDir := filepath.Join(dataDir, "cairn-import", "evidence")

	src, err := OpenSQLiteSource(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	im, err := New(nil, src, Options{
		DryRun:       true,
		EvidenceRoot: work,
		EvidenceDir:  evidenceDir,
		DataDir:      dataDir,
		StrixRunsDir: strixRoot,
		Now:          func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := im.Run(context.Background())
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("dry-run errors: %v", rep.Errors)
	}
	if rep.Mode != "dry_run" || rep.SourceHash == "" {
		t.Fatalf("report mode/hash: %+v", rep)
	}
	for table, want := range map[string]int64{
		"projects": 1, "facts": 3, "intents": 2, "intent_sources": 2, "hints": 1,
		"assets": 6, "asset_links": 3, "findings": 2, "receipts": 1,
	} {
		if rep.TableExpected[table] != want || rep.TableRead[table] != want {
			t.Errorf("table %s expected/read = %d/%d, want %d", table, rep.TableExpected[table], rep.TableRead[table], want)
		}
	}
	wantCounts := map[string][3]int{ // read, written, skipped
		"projects": {1, 1, 0}, "tasks": {0, 1, 0},
		"facts": {3, 3, 0}, "intents": {2, 2, 0}, "intent_sources": {2, 2, 0},
		"hints": {1, 1, 0}, "assets": {6, 5, 1}, "asset_links": {3, 3, 0},
		"findings": {2, 2, 0}, "receipts": {1, 1, 0},
		"nodes": {0, 7, 0}, "edges": {0, 4, 0}, "anchors": {0, 3, 0}, "evidence": {0, 2, 0},
		"strix_runs": {1, 1, 0}, "strix_findings": {1, 1, 0},
		"strix_coverage": {1, 1, 0}, "strix_artifacts": {3, 3, 0},
	}
	for name, want := range wantCounts {
		c := rep.Counts[name]
		if c == nil {
			t.Errorf("missing counter %s", name)
			continue
		}
		if c.Read != want[0] || c.Written != want[1] || c.Skipped != want[2] {
			t.Errorf("counter %s = read %d written %d skipped %d, want %v", name, c.Read, c.Written, c.Skipped, want)
		}
	}
	if rep.Evidence.Refs != 2 || rep.Evidence.Copied != 1 || rep.Evidence.Missing != 1 ||
		rep.Evidence.Unverified != 0 || rep.Evidence.Bytes != int64(len(evidenceContent)) {
		t.Fatalf("evidence report: %+v", rep.Evidence)
	}
	if len(rep.Projects) != 1 || rep.Projects[0].Status != "dry_run" {
		t.Fatalf("project report: %+v", rep.Projects)
	}
	if len(rep.StrixRuns) != 1 || rep.StrixRuns[0].Status != "dry_run" ||
		rep.StrixRuns[0].RunID != "run-abc" || rep.StrixRuns[0].Findings != 1 ||
		rep.StrixRuns[0].Coverage != 1 || rep.StrixRuns[0].Artifacts != 3 {
		t.Fatalf("strix report: %+v", rep.StrixRuns)
	}
	foundInvalid := false
	for _, w := range rep.Warnings {
		if strings.Contains(w, "not-an-ip") {
			foundInvalid = true
		}
	}
	if !foundInvalid {
		t.Fatalf("expected invalid-asset warning, got %v", rep.Warnings)
	}
	if _, err := os.Stat(evidenceDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create evidence dir: %v", err)
	}
}

func TestEvidenceResolverContainmentAndCopy(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	writeFile(t, outsideFile, "outside")
	rel := filepath.Join("runs", "projects", "p1", "e.txt")
	writeFile(t, filepath.Join(root, rel), "evidence body")
	dataDir := filepath.Join(t.TempDir(), "data")
	dst := filepath.Join(dataDir, "cairn-import", "evidence")
	r, err := newEvidenceResolver(Options{EvidenceRoot: root, EvidenceDir: dst, DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.resolve("p1", rel)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || !res.Copied || res.Existing || res.SHA256 == "" || res.StoredPath == "" {
		t.Fatalf("first resolve: %+v", res)
	}
	if strings.HasPrefix(res.StoredPath, string(filepath.Separator)) || !strings.HasPrefix(res.StoredPath, "cairn-import/evidence/blobs/") {
		t.Fatalf("stored path not relative to data dir: %q", res.StoredPath)
	}
	storedFull := filepath.Join(dataDir, filepath.FromSlash(res.StoredPath))
	got, err := os.ReadFile(storedFull)
	if err != nil || string(got) != "evidence body" {
		t.Fatalf("copied evidence: %q err=%v", got, err)
	}
	again, err := r.resolve("p1", rel)
	if err != nil {
		t.Fatal(err)
	}
	if again.Status != "ok" || again.Copied || !again.Existing || again.SHA256 != res.SHA256 {
		t.Fatalf("second resolve: %+v", again)
	}
	out, err := r.resolve("p1", outsideFile)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "unverified" {
		t.Fatalf("outside absolute ref status = %q (%s)", out.Status, out.Detail)
	}
	link := filepath.Join(root, "runs", "projects", "p1", "link.txt")
	if err := os.Symlink(outsideFile, link); err == nil {
		res, err := r.resolve("p1", filepath.Join("runs", "projects", "p1", "link.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "unverified" {
			t.Fatalf("symlink escape status = %q (%s)", res.Status, res.Detail)
		}
	}
	miss, err := r.resolve("p1", "runs/projects/p1/nope.txt")
	if err != nil {
		t.Fatal(err)
	}
	if miss.Status != "missing" {
		t.Fatalf("missing evidence status = %q", miss.Status)
	}
}

func TestMappingTables(t *testing.T) {
	statuses := map[string]string{
		"open": "pending", "verified": "confirmed", "fixed": "fixed",
		"false_positive": "false_positive", "retest_pending": "pending",
		"wontfix": "risk_accepted", "unknown": "pending",
	}
	for in, want := range statuses {
		got := MapLegacyFindingStatus(in)
		if got != want {
			t.Errorf("status %q -> %q, want %q", in, got, want)
		}
		if !db.ValidFindingStatus(got) {
			t.Errorf("status %q mapped to invalid ARTEX status %q", in, got)
		}
	}
	severities := map[string]string{"critical": "critical", "high": "high", "medium": "medium", "low": "low", "info": "low", "": "low"}
	for in, want := range severities {
		if got := MapLegacyFindingSeverity(in); got != want {
			t.Errorf("severity %q -> %q, want %q", in, got, want)
		}
	}
}

func TestDryRunHashMismatch(t *testing.T) {
	dbPath := createLegacyDB(t, `CREATE TABLE projects (
        id TEXT PRIMARY KEY, title TEXT NOT NULL, status TEXT NOT NULL, bootstrap_enabled INTEGER NOT NULL,
        created_at TEXT NOT NULL, reason_worker TEXT, reason_trigger TEXT, reason_started_at TEXT, reason_last_heartbeat_at TEXT);`, "")
	src, err := OpenSQLiteSource(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	im, err := New(nil, src, Options{DryRun: true, ExpectSHA256: "deadbeef"})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := im.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("hash mismatch not detected: err=%v", err)
	}
	if rep == nil || len(rep.Errors) == 0 {
		t.Fatalf("hash mismatch report: %+v", rep)
	}
}

func TestStrixMarkersAndRunDirs(t *testing.T) {
	root := t.TempDir()
	makeStrixRun(t, root, "run-1", "p2")
	writeFile(t, filepath.Join(root, "run-1", ".cairn-pushed-p1.json"), `{}`)
	dirs, err := listStrixRunDirs(root)
	if err != nil || len(dirs) != 1 {
		t.Fatalf("run dirs = %v err=%v", dirs, err)
	}
	markers := readStrixProjectMarkers(dirs[0])
	if len(markers) != 2 || markers[0] != "p1" || markers[1] != "p2" {
		t.Fatalf("markers = %v", markers)
	}
	single, err := listStrixRunDirs(dirs[0])
	if err != nil || len(single) != 1 || single[0] != dirs[0] {
		t.Fatalf("single run dir = %v err=%v", single, err)
	}
}
