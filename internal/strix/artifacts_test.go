package strix

import (
	"strings"
	"testing"
)

func fixtureFiles() map[string][]byte {
	return map[string][]byte{
		"run.json": []byte(`{
			"run_id":"run-test","status":"completed","start_time":"2026-12-15T00:00:00Z",
			"llm_usage":{"requests":3,"input_tokens":300,"output_tokens":50,"cost":1.25},
			"targets_info":[{"target":"https://example.test"}]
		}`),
		"coverage.json": []byte(`{
			"schema_version":1,"summary":{"surfaces_reviewed":2,"gaps":1},
			"completeness":{"complete":true,"scan_status":"completed"},
			"entries":[
				{"surface":"auth","outcome":"reported"},
				{"surface":"cache","outcome":"ruled_out"}
			],"gaps":[{"surface":"admin"}]
		}`),
		"findings.sarif": []byte(`{
			"version":"2.1.0","runs":[{"results":[
				{"kind":"fail","ruleId":"sql_injection","level":"error","message":{"text":"SQL Injection\n\nBoolean-based SQLi in id"},
				 "locations":[{"physicalLocation":{"artifactLocation":{"uri":"/api/orders"}}}],
				 "properties":{"strix":{"id":"v-1","severity":"high","vulnclass":"sqli","impact":"database read","poc":{"description":"id=1' AND 1=1"}}}}
			]}]
		}`),
	}
}

func TestLoadArtifactsParsesAndHashes(t *testing.T) {
	a, err := LoadArtifactsFromMap(fixtureFiles())
	if err != nil {
		t.Fatal(err)
	}
	if a.RunID != "run-test" || a.Run.Status != "completed" {
		t.Fatalf("run=%+v", a.Run)
	}
	if len(a.Findings) != 1 {
		t.Fatalf("findings=%d", len(a.Findings))
	}
	f := a.Findings[0]
	if f.Title != "SQL Injection" || f.VulnClass != "sqli" || f.Severity != "high" || f.ID != "v-1" {
		t.Fatalf("finding=%+v", f)
	}
	if len(f.Locations) != 1 || f.Locations[0] != "/api/orders" {
		t.Fatalf("locations=%v", f.Locations)
	}
	if len(a.Coverage.Entries) != 2 || !a.Coverage.Complete {
		t.Fatalf("coverage=%+v", a.Coverage)
	}
	if a.Usage.CostUSD != 1.25 || a.Usage.InputTokens != 300 {
		t.Fatalf("usage=%+v", a.Usage)
	}
	if a.ArtifactHash == "" || len(a.Hashes) != 3 {
		t.Fatalf("hashes=%v artifact=%q", a.Hashes, a.ArtifactHash)
	}
	// Hash must be stable across file order.
	b, _ := LoadArtifactsFromMap(fixtureFiles())
	if a.ArtifactHash != b.ArtifactHash {
		t.Fatal("artifact hash is not deterministic")
	}
}

func TestLoadArtifactsRequiresValidSchemaAndRun(t *testing.T) {
	if _, err := LoadArtifactsFromMap(map[string][]byte{"coverage.json": []byte(`{"schema_version":1}`)}); err == nil || !strings.Contains(err.Error(), "run.json") {
		t.Fatalf("missing run.json error = %v", err)
	}
	files := fixtureFiles()
	files["run.json"] = []byte(`{"status":"completed"}`)
	if _, err := LoadArtifactsFromMap(files); err == nil {
		t.Fatal("run without run_id must fail")
	}
	files = fixtureFiles()
	files["findings.sarif"] = []byte(`{"version":"1.0","runs":[]}`)
	if _, err := LoadArtifactsFromMap(files); err == nil {
		t.Fatal("unsupported SARIF version must fail")
	}
	files = fixtureFiles()
	files["coverage.json"] = []byte(`{"schema_version":99}`)
	if _, err := LoadArtifactsFromMap(files); err == nil {
		t.Fatal("unsupported coverage schema must fail")
	}
}

func TestVulnerabilitiesFallbackOnlyWithoutSARIF(t *testing.T) {
	files := fixtureFiles()
	delete(files, "findings.sarif")
	files["vulnerabilities.json"] = []byte(`[{"id":"x","title":"IDOR","severity":"critical","description":"order access","vulnclass":"idor"}]`)
	a, err := LoadArtifactsFromMap(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Findings) != 1 || a.Findings[0].Title != "IDOR" || a.Findings[0].Severity != "critical" {
		t.Fatalf("findings=%+v", a.Findings)
	}
	if got := CandidateSourceRef("run-test", a.Findings[0], 0); got != "run-test/x" {
		t.Fatalf("source_ref=%q", got)
	}
}
