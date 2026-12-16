package cairnimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/cairnsidecar"
)

// Importer migrates a read-only legacy snapshot into ARTEX.
type Importer struct {
	db       *db.DB
	src      Source
	opts     Options
	resolver *evidenceResolver
	now      time.Time
	runID    int64
}

// New validates the options and builds an importer. A non-dry-run requires an
// open ARTEX database.
func New(database *db.DB, src Source, opts Options) (*Importer, error) {
	if src == nil {
		return nil, errors.New("cairn import requires a source")
	}
	if !opts.DryRun && database == nil {
		return nil, errors.New("cairn import requires an ARTEX database unless dry-run")
	}
	resolver, err := newEvidenceResolver(opts)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	return &Importer{db: database, src: src, opts: opts, resolver: resolver, now: now}, nil
}

func checkedTables() []string {
	out := make([]string, 0, len(ImportedTables)+1)
	out = append(out, "projects")
	out = append(out, ImportedTables...)
	return out
}

func (im *Importer) addWarning(rep *Report, format string, args ...any) {
	if len(rep.Warnings) >= 500 {
		return
	}
	rep.Warnings = append(rep.Warnings, fmt.Sprintf(format, args...))
}

func (im *Importer) optionsJSON() json.RawMessage {
	m := map[string]any{
		"dry_run":               im.opts.DryRun,
		"expect_sha256":         im.opts.ExpectSHA256,
		"evidence_root":         im.opts.EvidenceRoot,
		"evidence_dir":          im.opts.EvidenceDir,
		"strix_runs_dir":        im.opts.StrixRunsDir,
		"strix_default_project": im.opts.StrixDefaultProject,
		"max_evidence_bytes":    im.optionsMaxEvidenceBytes(),
	}
	raw, _ := json.Marshal(m)
	return raw
}

func (im *Importer) optionsMaxEvidenceBytes() int64 {
	if im.opts.MaxEvidenceBytes > 0 {
		return im.opts.MaxEvidenceBytes
	}
	return defaultMaxEvidenceBytes
}

// Run reads the whole source, imports (or plans) every project, then imports
// legacy Strix runs. Unrecoverable source/database errors return a non-nil
// error and a partial report; per-project/run errors are recorded in the report
// so other projects still make progress.
func (im *Importer) Run(ctx context.Context) (*Report, error) {
	rep := &Report{
		Version:          ReportVersion,
		Mode:             "apply",
		SourceKind:       im.src.Kind(),
		SourceRef:        im.src.Ref(),
		ExpectedHash:     strings.TrimSpace(im.opts.ExpectSHA256),
		EvidenceRoot:     im.opts.EvidenceRoot,
		EvidenceDir:      im.opts.EvidenceDir,
		StartedAt:        time.Now().UTC(),
		TableExpected:    map[string]int64{},
		TableRead:        map[string]int64{},
		UnimportedTables: map[string]int64{},
		Counts:           map[string]*Counter{},
		Warnings:         []string{},
		Errors:           []string{},
	}
	if im.opts.DryRun {
		rep.Mode = "dry_run"
	}
	info, err := im.src.Info(ctx)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		rep.FinishedAt = time.Now().UTC()
		return rep, err
	}
	rep.SourceHash = info.SHA256
	checked := map[string]bool{}
	for _, t := range checkedTables() {
		checked[t] = true
	}
	for k, v := range info.Tables {
		rep.TableExpected[k] = v
		if !checked[k] {
			rep.UnimportedTables[k] = v
		}
	}
	for _, t := range checkedTables() {
		if _, ok := rep.TableExpected[t]; !ok {
			rep.TableExpected[t] = 0
		}
		rep.TableRead[t] = 0
	}
	if rep.ExpectedHash != "" && !strings.EqualFold(rep.ExpectedHash, info.SHA256) {
		err := fmt.Errorf("snapshot sha256 mismatch: expected %s, got %s", rep.ExpectedHash, info.SHA256)
		rep.Errors = append(rep.Errors, err.Error())
		rep.FinishedAt = time.Now().UTC()
		return rep, err
	}

	if !im.opts.DryRun {
		counts, err := im.preflight(ctx, info)
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
			rep.FinishedAt = time.Now().UTC()
			return rep, err
		}
		for k, v := range counts {
			rep.TableRead[k] = v
		}
		runID, err := im.db.CreateCairnImportRun(ctx, db.CairnImportRun{
			Mode: "apply", SourceKind: im.src.Kind(), SourceRef: im.src.Ref(),
			SourceHash: info.SHA256, Options: im.optionsJSON(),
		})
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
			rep.FinishedAt = time.Now().UTC()
			return rep, err
		}
		im.runID = runID
	}

	projects, err := fetchAllProjects(ctx, im.src)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		im.finishRun(ctx, rep, err)
		return rep, err
	}
	sourceProjectIDs := map[string]bool{}
	for _, row := range projects {
		pid := rowString(row, "id")
		if pid == "" {
			im.addWarning(rep, "legacy project row with empty id skipped")
			continue
		}
		sourceProjectIDs[pid] = true
		im.importProject(ctx, rep, row)
	}

	if strings.TrimSpace(im.opts.StrixRunsDir) != "" {
		if err := im.importStrixRuns(ctx, rep, sourceProjectIDs); err != nil {
			rep.Errors = append(rep.Errors, err.Error())
			im.finishRun(ctx, rep, err)
			rep.FinishedAt = time.Now().UTC()
			return rep, err
		}
	}

	if im.opts.DryRun {
		for _, table := range checkedTables() {
			want := rep.TableExpected[table]
			got := rep.TableRead[table]
			if want != got {
				msg := fmt.Sprintf("table %s: read %d rows but snapshot has %d", table, got, want)
				rep.Errors = append(rep.Errors, msg)
			}
		}
	}
	rep.FinishedAt = time.Now().UTC()
	im.finishRun(ctx, rep, nil)
	return rep, nil
}

// preflight verifies that every whitelisted legacy table can be read in full
// and matches the snapshot's declared counts. It runs before any ARTEX write so
// a truncated/unreadable snapshot cannot leave a partial import behind.
func (im *Importer) preflight(ctx context.Context, info *cairnsidecar.SnapshotInfo) (map[string]int64, error) {
	projects, err := fetchAllProjects(ctx, im.src)
	if err != nil {
		return nil, err
	}
	counts := map[string]int64{"projects": int64(len(projects))}
	var pids []string
	for _, row := range projects {
		if pid := rowString(row, "id"); pid != "" {
			pids = append(pids, pid)
		}
	}
	for _, table := range ImportedTables {
		expected, present := info.Tables[table]
		if !present || expected == 0 {
			counts[table] = 0
			continue
		}
		var n int64
		for _, pid := range pids {
			rows, err := fetchAll(ctx, im.src, pid, table, expected)
			if err != nil {
				return nil, err
			}
			n += int64(len(rows))
		}
		counts[table] = n
	}
	for _, table := range checkedTables() {
		want := info.Tables[table]
		if got := counts[table]; got != want {
			return nil, fmt.Errorf("table %s: read %d rows but snapshot has %d", table, got, want)
		}
	}
	return counts, nil
}

func (im *Importer) finishRun(ctx context.Context, rep *Report, fatal error) {
	if im.opts.DryRun || im.runID <= 0 {
		return
	}
	status := "succeeded"
	errMsg := ""
	if len(rep.Errors) > 0 {
		status = "failed"
		errMsg = strings.Join(rep.Errors, "; ")
		if len(errMsg) > 4000 {
			errMsg = errMsg[:4000]
		}
	}
	if fatal != nil && errMsg == "" {
		errMsg = fatal.Error()
	}
	if fatal != nil {
		status = "failed"
	}
	counts, _ := json.Marshal(rep.Counts)
	if err := im.db.FinishCairnImportRun(ctx, im.runID, status, counts, errMsg); err != nil {
		rep.Errors = append(rep.Errors, "finish import run: "+err.Error())
	}
}

func (im *Importer) counter(rep *Report, name string) *Counter {
	c := rep.Counts[name]
	if c == nil {
		c = &Counter{}
		rep.Counts[name] = c
	}
	return c
}

func (im *Importer) mergeResult(rep *Report, res *db.CairnImportProjectResult, tables map[string][]cairnsidecar.Row) {
	for _, name := range []string{"facts", "intents", "intent_sources", "hints", "assets", "asset_links", "findings", "receipts"} {
		if rows, ok := tables[name]; ok {
			im.counter(rep, name).Read += len(rows)
		}
	}
	if res == nil {
		return
	}
	for name, n := range res.Written {
		im.counter(rep, name).Written += n
	}
	for name, n := range res.Skipped {
		im.counter(rep, name).Skipped += n
	}
}

func (im *Importer) importProject(ctx context.Context, rep *Report, row cairnsidecar.Row) {
	pid := rowString(row, "id")
	entry := ProjectReport{ProjectID: pid, Title: strings.TrimSpace(rowString(row, "title"))}
	im.counter(rep, "projects").Read++
	if im.opts.DryRun {
		entry.Status = "dry_run"
	} else {
		existing, err := im.db.CairnIDMap(ctx, "project", pid, pid)
		if err != nil {
			entry.Status = "failed"
			rep.Errors = append(rep.Errors, fmt.Sprintf("project %s: %v", pid, err))
			rep.Projects = append(rep.Projects, entry)
			return
		}
		if existing != nil {
			entry.Status = "reused"
			entry.TaskID = existing.NewTaskID
			im.counter(rep, "projects").Reused++
			if existing.NewTaskID == 0 {
				im.addWarning(rep, "project %s is already mapped but its task no longer exists", pid)
			}
			rep.Projects = append(rep.Projects, entry)
			return
		}
	}

	tables := map[string][]cairnsidecar.Row{}
	for _, table := range ImportedTables {
		expected := rep.TableExpected[table]
		if expected == 0 {
			continue
		}
		rows, err := fetchAll(ctx, im.src, pid, table, expected)
		if err != nil {
			entry.Status = "failed"
			rep.Errors = append(rep.Errors, fmt.Sprintf("project %s: %v", pid, err))
			rep.Projects = append(rep.Projects, entry)
			return
		}
		tables[table] = rows
		if im.opts.DryRun {
			rep.TableRead[table] += int64(len(rows))
		}
	}
	if im.opts.DryRun {
		rep.TableRead["projects"]++
	}

	project, warnings := buildProject(row, tables, im.now)
	for _, w := range warnings {
		im.addWarning(rep, "%s", w)
		entry.Warnings = append(entry.Warnings, w)
	}
	unmappedAssets := len(tables["assets"]) - len(project.Assets)
	if evErr := im.applyEvidence(rep, pid, project); evErr != nil {
		entry.Status = "failed"
		msg := fmt.Sprintf("project %s evidence: %v", pid, evErr)
		rep.Errors = append(rep.Errors, msg)
		im.counter(rep, "projects").Failed++
		rep.Projects = append(rep.Projects, entry)
		return
	}

	if im.opts.DryRun {
		im.mergePlanned(rep, project, tables, unmappedAssets)
		entry.Status = "dry_run"
		rep.Projects = append(rep.Projects, entry)
		return
	}
	res, err := im.db.ImportCairnProject(ctx, project)
	if err != nil {
		entry.Status = "failed"
		rep.Errors = append(rep.Errors, fmt.Sprintf("project %s: %v", pid, err))
		im.counter(rep, "projects").Failed++
		rep.Projects = append(rep.Projects, entry)
		return
	}
	entry.TaskID = res.TaskID
	if res.Reused {
		entry.Status = "reused"
		im.counter(rep, "projects").Reused++
	} else {
		entry.Status = "imported"
		im.mergeResult(rep, res, tables)
		im.counter(rep, "projects").Written++
	}
	for _, w := range res.Warnings {
		im.addWarning(rep, "%s", w)
		entry.Warnings = append(entry.Warnings, w)
	}
	rep.Projects = append(rep.Projects, entry)
}

// applyEvidence resolves each finding evidence_ref and records the outcome in
// the report. It runs before the project transaction so the copied path/hash is
// embedded in the finding's evidence text. Missing or out-of-root references are
// reported but do not block the import; I/O/copy failures are returned so the
// caller skips the project transaction and a retry can copy the file later.
func (im *Importer) applyEvidence(rep *Report, pid string, p *db.CairnImportProject) error {
	var errs []error
	for i := range p.Findings {
		f := &p.Findings[i]
		f.EvidenceStatus = "none"
		if strings.TrimSpace(f.EvidenceRef) == "" {
			continue
		}
		res, err := im.resolver.resolve(pid, f.EvidenceRef)
		if err != nil {
			res = evidenceResult{Status: "unverified", Detail: err.Error()}
			errs = append(errs, fmt.Errorf("finding %s evidence %q: %w", f.ID, f.EvidenceRef, err))
		}
		f.EvidenceStatus = res.Status
		f.EvidenceSourcePath = res.SourcePath
		f.EvidenceStoredPath = res.StoredPath
		f.EvidenceSHA256 = res.SHA256
		f.EvidenceSize = res.Size
		f.EvidenceDetail = res.Detail
		f.EvidenceText = evidenceText(f.EvidenceRef, res)
		rep.Evidence.Refs++
		switch res.Status {
		case "ok":
			if res.Existing {
				rep.Evidence.Existing++
			} else {
				rep.Evidence.Copied++
			}
			rep.Evidence.Bytes += res.Size
		case "missing":
			rep.Evidence.Missing++
			im.addWarning(rep, "project %s finding %s: evidence %q missing", pid, f.ID, f.EvidenceRef)
		case "unverified":
			rep.Evidence.Unverified++
			im.addWarning(rep, "project %s finding %s: evidence %q unverified: %s", pid, f.ID, f.EvidenceRef, res.Detail)
		}
	}
	return errors.Join(errs...)
}

// mergePlanned records what a dry-run would write. It mirrors the DB importer's
// obvious counts (rows, nodes, edges) without pretending to know generated ids.
func (im *Importer) mergePlanned(rep *Report, p *db.CairnImportProject, tables map[string][]cairnsidecar.Row, unmappedAssets int) {
	for _, name := range []string{"facts", "intents", "intent_sources", "hints", "assets", "asset_links", "findings", "receipts"} {
		if rows, ok := tables[name]; ok {
			im.counter(rep, name).Read += len(rows)
		}
	}
	im.counter(rep, "projects").Written++
	im.counter(rep, "tasks").Written++

	factIDs := map[string]bool{"origin": true}
	validFacts := 0
	originCount := 0
	for _, f := range p.Facts {
		if strings.TrimSpace(f.ID) == "" {
			im.counter(rep, "facts").Skipped++
			continue
		}
		validFacts++
		factIDs[f.ID] = true
		if f.ID == "origin" {
			originCount++
		}
	}
	intentIDs := map[string]bool{}
	intents := 0
	for _, it := range p.Intents {
		if strings.TrimSpace(it.ID) == "" {
			im.counter(rep, "intents").Skipped++
			continue
		}
		intents++
		intentIDs[it.ID] = true
	}
	hintIDs := map[string]bool{}
	hints := 0
	for _, h := range p.Hints {
		if strings.TrimSpace(h.ID) == "" {
			im.counter(rep, "hints").Skipped++
			continue
		}
		hints++
		hintIDs[h.ID] = true
	}
	findingIDs := map[string]bool{}
	findings := 0
	for _, f := range p.Findings {
		if strings.TrimSpace(f.ID) == "" {
			im.counter(rep, "findings").Skipped++
			continue
		}
		findings++
		findingIDs[f.ID] = true
	}
	assetIDs := map[string]bool{}
	for _, a := range p.Assets {
		if strings.TrimSpace(a.ID) == "" {
			im.counter(rep, "assets").Skipped++
			continue
		}
		assetIDs[a.ID] = true
	}
	receipts := 0
	for _, r := range p.Receipts {
		if strings.TrimSpace(r.ID) == "" {
			im.counter(rep, "receipts").Skipped++
			continue
		}
		receipts++
	}
	im.counter(rep, "facts").Written += validFacts
	im.counter(rep, "intents").Written += intents
	im.counter(rep, "hints").Written += hints
	im.counter(rep, "assets").Written += len(p.Assets)
	im.counter(rep, "assets").Skipped += unmappedAssets
	im.counter(rep, "findings").Written += findings
	im.counter(rep, "receipts").Written += receipts
	im.counter(rep, "evidence").Written += rep.Evidence.Refs

	nodes := validFacts - originCount + intents + hints + findings
	im.counter(rep, "nodes").Written += nodes

	sources := 0
	for _, s := range p.IntentSources {
		if s.IntentID == "" || s.FactID == "" || !intentIDs[s.IntentID] || !factIDs[s.FactID] {
			im.counter(rep, "intent_sources").Skipped++
			continue
		}
		sources++
	}
	im.counter(rep, "intent_sources").Written += sources
	edges := sources
	for _, it := range p.Intents {
		if it.ToFactID != "" && factIDs[it.ToFactID] {
			edges++
		}
	}
	for _, f := range p.Findings {
		if f.SourceFact != "" && factIDs[f.SourceFact] {
			edges++
		}
		if f.RetestOf != "" && findingIDs[f.RetestOf] {
			edges++
		}
	}
	im.counter(rep, "edges").Written += edges

	anchors := 0
	anchorPairs := map[string]bool{}
	addAnchor := func(nodeKey, assetID string) {
		key := nodeKey + "\x00" + assetID
		if anchorPairs[key] {
			return
		}
		anchorPairs[key] = true
		anchors++
	}
	links := 0
	for _, l := range p.AssetLinks {
		if !assetIDs[l.AssetID] {
			im.counter(rep, "asset_links").Skipped++
			continue
		}
		refKey := ""
		switch l.RefKind {
		case "fact":
			if factIDs[l.RefID] {
				refKey = "fact:" + l.RefID
			}
		case "intent":
			if intentIDs[l.RefID] {
				refKey = "intent:" + l.RefID
			}
		case "hint":
			if hintIDs[l.RefID] {
				refKey = "hint:" + l.RefID
			}
		case "finding":
			if findingIDs[l.RefID] {
				refKey = "finding:" + l.RefID
			}
		}
		if refKey == "" {
			im.counter(rep, "asset_links").Skipped++
			continue
		}
		links++
		addAnchor(refKey, l.AssetID)
	}
	im.counter(rep, "asset_links").Written += links
	for _, a := range p.Assets {
		if assetIDs[a.ID] && a.FactID != "" && factIDs[a.FactID] {
			addAnchor("fact:"+a.FactID, a.ID)
		}
	}
	for _, f := range p.Findings {
		if findingIDs[f.ID] && f.AssetID != "" && assetIDs[f.AssetID] {
			addAnchor("finding:"+f.ID, f.AssetID)
		}
	}
	im.counter(rep, "anchors").Written += anchors
}

// SortedCounterNames is a helper for deterministic human summaries.
func (r *Report) SortedCounterNames() []string {
	names := make([]string, 0, len(r.Counts))
	for n := range r.Counts {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
