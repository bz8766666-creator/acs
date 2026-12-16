// Package strix parses the untrusted artifacts produced by the Strix runner:
// run.json, coverage.json, findings.sarif and vulnerabilities.json. Parsing is
// bounded and schema-checked; callers must still treat all strings as untrusted.
package strix

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const MaxArtifactBytes = 32 << 20

var KnownArtifacts = []string{"run.json", "coverage.json", "findings.sarif", "vulnerabilities.json"}

type RunInfo struct {
	RunID     string   `json:"run_id"`
	RunName   *string  `json:"run_name"`
	StartTime string   `json:"start_time"`
	EndTime   *string  `json:"end_time"`
	Status    string   `json:"status"`
	Targets   []string `json:"targets"`
	Raw       map[string]any
}

type Usage struct {
	Requests     int
	InputTokens  int
	OutputTokens int
	CostUSD      float64
	ObservedUSD  float64
}

type CoverageEntry struct {
	Surface string
	Outcome string
	Raw     map[string]any
}

type Coverage struct {
	SchemaVersion int
	Summary       map[string]any
	Entries       []CoverageEntry
	Gaps          []any
	Complete      bool
	ScanStatus    string
	ExitReason    string
	Raw           map[string]any
}

type Finding struct {
	ID                string
	Title             string
	VulnClass         string
	Severity          string
	Description       string
	Summary           string
	Impact            string
	TechnicalAnalysis string
	PoC               string
	Evidence          string
	CWE               string
	Confidence        string
	Locations         []string
	RuleID            string
	Raw               map[string]any
}

type Artifacts struct {
	RunID        string
	Run          RunInfo
	Usage        Usage
	Coverage     Coverage
	Findings     []Finding
	Files        map[string][]byte
	Hashes       map[string]string
	ArtifactHash string
	CoverageRaw  []byte
	SarifRaw     []byte
	VulnRaw      []byte
	RunRaw       []byte
}

// LoadArtifacts reads a runner job's run directory from disk.
func LoadArtifacts(dir string) (*Artifacts, error) {
	files := map[string][]byte{}
	for _, name := range KnownArtifacts {
		p := filepath.Join(dir, name)
		f, err := os.Open(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(f, MaxArtifactBytes+1))
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		if len(data) > MaxArtifactBytes {
			return nil, fmt.Errorf("%s exceeds %d bytes", name, MaxArtifactBytes)
		}
		files[name] = data
	}
	return LoadArtifactsFromMap(files)
}

// LoadArtifactsFromMap parses the same artifact set returned by runner strix_pull.
func LoadArtifactsFromMap(files map[string][]byte) (*Artifacts, error) {
	clean := map[string][]byte{}
	for name, data := range files {
		base := filepath.Base(name)
		if !isKnownArtifact(base) {
			continue
		}
		if len(data) > MaxArtifactBytes {
			return nil, fmt.Errorf("%s exceeds %d bytes", base, MaxArtifactBytes)
		}
		clean[base] = data
	}
	runRaw, ok := clean["run.json"]
	if !ok {
		return nil, errors.New("missing run.json")
	}
	run, err := ParseRun(runRaw)
	if err != nil {
		return nil, fmt.Errorf("run.json: %w", err)
	}
	a := &Artifacts{Run: run, RunID: run.RunID, RunRaw: runRaw, Files: clean, Hashes: map[string]string{}}
	for _, name := range KnownArtifacts {
		data, ok := clean[name]
		if !ok {
			continue
		}
		h := sha256.Sum256(data)
		a.Hashes[name] = hex.EncodeToString(h[:])
	}
	a.ArtifactHash = combinedHash(a.Hashes)

	if data, ok := clean["coverage.json"]; ok {
		a.CoverageRaw = data
		cov, err := ParseCoverage(data)
		if err != nil {
			return nil, fmt.Errorf("coverage.json: %w", err)
		}
		a.Coverage = cov
	}
	if data, ok := clean["findings.sarif"]; ok {
		a.SarifRaw = data
		findings, err := ParseSARIF(data)
		if err != nil {
			return nil, fmt.Errorf("findings.sarif: %w", err)
		}
		a.Findings = findings
	}
	if data, ok := clean["vulnerabilities.json"]; ok {
		a.VulnRaw = data
		findings, err := ParseVulnerabilities(data)
		if err != nil {
			return nil, fmt.Errorf("vulnerabilities.json: %w", err)
		}
		// Strix 1.8 prefers SARIF; vulnerabilities.json is only a fallback when
		// no SARIF findings were produced.
		if len(a.Findings) == 0 {
			a.Findings = findings
		}
	}
	a.Usage = usageOf(run.Raw)
	return a, nil
}

func isKnownArtifact(name string) bool {
	for _, x := range KnownArtifacts {
		if x == name {
			return true
		}
	}
	return false
}

func combinedHash(hashes map[string]string) string {
	names := make([]string, 0, len(hashes))
	for n := range hashes {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s\x00%s\x00", n, hashes[n])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func ParseRun(raw []byte) (RunInfo, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return RunInfo{}, err
	}
	if m == nil {
		return RunInfo{}, errors.New("run.json must be an object")
	}
	run := RunInfo{Raw: m}
	run.RunID, _ = m["run_id"].(string)
	if run.RunID == "" {
		return RunInfo{}, errors.New("run_id is required")
	}
	if v, ok := m["run_name"]; ok {
		s, _ := v.(string)
		if s != "" {
			run.RunName = &s
		}
	}
	run.StartTime, _ = m["start_time"].(string)
	if v, ok := m["end_time"].(string); ok && v != "" {
		run.EndTime = &v
	}
	run.Status, _ = m["status"].(string)
	if run.Status == "" {
		return RunInfo{}, errors.New("status is required")
	}
	if targets, ok := m["targets_info"].([]any); ok {
		for _, t := range targets {
			if tm, ok := t.(map[string]any); ok {
				if s, ok := tm["target"].(string); ok && s != "" {
					run.Targets = append(run.Targets, s)
				}
			}
		}
	}
	return run, nil
}

func ParseCoverage(raw []byte) (Coverage, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return Coverage{}, err
	}
	if m == nil {
		return Coverage{}, errors.New("coverage.json must be an object")
	}
	c := Coverage{Raw: m, Summary: map[string]any{}}
	if v, ok := m["schema_version"].(float64); ok {
		c.SchemaVersion = int(v)
	}
	if c.SchemaVersion > 0 && c.SchemaVersion != 1 {
		return Coverage{}, fmt.Errorf("unsupported coverage schema_version %d", c.SchemaVersion)
	}
	if s, ok := m["summary"].(map[string]any); ok {
		c.Summary = s
	}
	if entries, ok := m["entries"].([]any); ok {
		for _, e := range entries {
			if em, ok := e.(map[string]any); ok {
				c.Entries = append(c.Entries, CoverageEntry{
					Surface: str(em["surface"]),
					Outcome: strings.ToLower(str(em["outcome"])),
					Raw:     em,
				})
			}
		}
	}
	if gaps, ok := m["gaps"].([]any); ok {
		c.Gaps = gaps
	}
	if comp, ok := m["completeness"].(map[string]any); ok {
		c.Complete, _ = comp["complete"].(bool)
		c.ScanStatus = str(comp["scan_status"])
		c.ExitReason = str(comp["exit_reason"])
	}
	return c, nil
}

func ParseSARIF(raw []byte) ([]Finding, error) {
	var doc struct {
		Version string `json:"version"`
		Runs    []struct {
			Results []map[string]any `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Version == "" {
		return nil, errors.New("SARIF version is required")
	}
	if !strings.HasPrefix(doc.Version, "2.") {
		return nil, fmt.Errorf("unsupported SARIF version %q", doc.Version)
	}
	out := []Finding{}
	idx := 0
	for _, run := range doc.Runs {
		for _, res := range run.Results {
			kind := str(res["kind"])
			level := str(res["level"])
			msg := textOf(res["message"])
			if kind != "fail" && !(kind == "" && (level == "error" || level == "warning") && msg != "") {
				continue
			}
			meta := map[string]any{}
			if props, ok := res["properties"].(map[string]any); ok {
				if sm, ok := props["strix"].(map[string]any); ok {
					meta = sm
				}
			}
			title, desc := splitMsg(msg)
			if title == "" {
				title = firstNonEmpty(str(meta["title"]), str(res["ruleId"]), "(untitled)")
			}
			sev := normalizeSeverity(firstNonEmpty(str(meta["severity"]), map[string]string{"error": "high", "warning": "medium", "note": "low"}[level]))
			ruleID := str(res["ruleId"])
			vulnclass := firstNonEmpty(str(meta["vulnclass"]), ruleID, "strix")
			f := Finding{
				ID:                firstNonEmpty(str(meta["id"]), str(res["id"]), ruleID, fmt.Sprintf("%d", idx)),
				Title:             strings.TrimSpace(title),
				VulnClass:         vulnclass,
				Severity:          sev,
				Description:       strings.TrimSpace(firstNonEmpty(str(meta["description"]), desc)),
				Summary:           strings.TrimSpace(firstNonEmpty(str(meta["summary"]), desc, title)),
				Impact:            str(meta["impact"]),
				TechnicalAnalysis: str(meta["technical_analysis"]),
				PoC:               nested(meta, "poc", "description"),
				Evidence:          str(meta["evidence"]),
				CWE:               str(meta["cwe"]),
				Confidence:        str(meta["confidence"]),
				Locations:         locations(res),
				RuleID:            ruleID,
				Raw:               res,
			}
			out = append(out, f)
			idx++
		}
	}
	return out, nil
}

func ParseVulnerabilities(raw []byte) ([]Finding, error) {
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		var wrap map[string]any
		if err2 := json.Unmarshal(raw, &wrap); err2 != nil {
			return nil, err
		}
		if v, ok := wrap["vulnerabilities"].([]any); ok {
			list = mapsOf(v)
		} else if v, ok := wrap["findings"].([]any); ok {
			list = mapsOf(v)
		} else {
			return nil, errors.New("vulnerabilities.json must be an array or contain vulnerabilities/findings")
		}
	}
	out := make([]Finding, 0, len(list))
	for i, m := range list {
		f := Finding{
			ID:                firstNonEmpty(str(m["id"]), str(m["ruleId"]), fmt.Sprintf("%d", i)),
			Title:             firstNonEmpty(str(m["title"]), str(m["name"]), "(untitled)"),
			VulnClass:         firstNonEmpty(str(m["vulnclass"]), str(m["ruleId"]), "strix"),
			Severity:          normalizeSeverity(firstNonEmpty(str(m["severity"]), "low")),
			Description:       firstNonEmpty(str(m["description"]), str(m["summary"])),
			Summary:           firstNonEmpty(str(m["summary"]), str(m["description"]), str(m["title"])),
			Impact:            str(m["impact"]),
			TechnicalAnalysis: str(m["technical_analysis"]),
			PoC:               firstNonEmpty(nested(m, "poc", "description"), str(m["poc"])),
			Evidence:          str(m["evidence"]),
			CWE:               str(m["cwe"]),
			Confidence:        str(m["confidence"]),
			RuleID:            str(m["ruleId"]),
			Raw:               m,
		}
		if locs := locationsOf(m); len(locs) > 0 {
			f.Locations = locs
		}
		out = append(out, f)
	}
	return out, nil
}

func mapsOf(in []any) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, v := range in {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func usageOf(m map[string]any) Usage {
	u := Usage{}
	raw, ok := m["llm_usage"].(map[string]any)
	if !ok {
		return u
	}
	u.Requests = intNum(raw["requests"])
	u.InputTokens = intNum(raw["input_tokens"])
	u.OutputTokens = intNum(raw["output_tokens"])
	u.CostUSD = floatNum(raw["cost"])
	u.ObservedUSD = floatNum(raw["observed_cost"])
	if u.CostUSD <= 0 && u.ObservedUSD > 0 {
		u.CostUSD = u.ObservedUSD
	}
	return u
}

func intNum(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}

func floatNum(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func textOf(v any) string {
	if m, ok := v.(map[string]any); ok {
		return str(m["text"])
	}
	return ""
}

func nested(m map[string]any, k, k2 string) string {
	if x, ok := m[k].(map[string]any); ok {
		return str(x[k2])
	}
	return ""
}

func locations(res map[string]any) []string {
	return locationsOf(res)
}

func locationsOf(item map[string]any) []string {
	var out []string
	locs, _ := item["locations"].([]any)
	for _, l := range locs {
		lm, _ := l.(map[string]any)
		uri := ""
		if pl, ok := lm["physicalLocation"].(map[string]any); ok {
			if al, ok := pl["artifactLocation"].(map[string]any); ok {
				uri = str(al["uri"])
			}
		}
		if uri == "" {
			if ll, ok := lm["logicalLocations"].([]any); ok && len(ll) > 0 {
				if m, ok := ll[0].(map[string]any); ok {
					uri = str(m["name"])
				}
			}
		}
		if uri != "" {
			out = append(out, uri)
		}
	}
	if len(out) == 0 {
		if s := str(item["location"]); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func splitMsg(msg string) (string, string) {
	if i := strings.Index(msg, "\n\n"); i >= 0 {
		return msg[:i], msg[i+2:]
	}
	return msg, ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func normalizeSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical"
	case "high", "error":
		return "high"
	case "medium", "warning", "moderate":
		return "medium"
	case "low", "note", "info", "informational":
		return "low"
	default:
		return "low"
	}
}

// CandidateSourceRef returns a stable Strix reference; importer dedup uses this
// combined with run id.
func CandidateSourceRef(runID string, f Finding, index int) string {
	id := strings.TrimSpace(f.ID)
	if id == "" {
		id = strconv.Itoa(index)
	}
	return runID + "/" + id
}
