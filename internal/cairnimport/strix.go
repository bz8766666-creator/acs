package cairnimport

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/strix"
)

const strixMarkerPrefix = ".cairn-pushed-"

// readStrixProjectMarkers returns the legacy projects a run was pushed to. The
// old CLI wrote .cairn-pushed-<project>.json into the run directory.
func readStrixProjectMarkers(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, strixMarkerPrefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		pid := strings.TrimSuffix(strings.TrimPrefix(name, strixMarkerPrefix), ".json")
		pid = strings.TrimSpace(pid)
		if pid == "" || pid == "." || pid == ".." || strings.ContainsAny(pid, `/\`) || seen[pid] {
			continue
		}
		seen[pid] = true
		out = append(out, pid)
	}
	sort.Strings(out)
	return out
}

func hasRunJSON(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "run.json"))
	return err == nil && st.Mode().IsRegular()
}

// listStrixRunDirs accepts either the runs root (subdirectories per run) or a
// single run directory.
func listStrixRunDirs(root string) ([]string, error) {
	st, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("strix runs dir: %w", err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("strix runs dir is not a directory: %s", root)
	}
	if hasRunJSON(root) {
		return []string{root}, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if hasRunJSON(dir) {
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (im *Importer) projectTaskID(ctx context.Context, pid string) (int64, bool, error) {
	row, err := im.db.CairnIDMap(ctx, "project", pid, pid)
	if err != nil {
		return 0, false, err
	}
	if row == nil || row.NewTaskID == 0 {
		return 0, false, nil
	}
	return row.NewTaskID, true, nil
}

func (im *Importer) strixRunMapped(ctx context.Context, pid, runID string) (bool, error) {
	row, err := im.db.CairnIDMap(ctx, "strix_run", pid, runID)
	if err != nil {
		return false, err
	}
	return row != nil, nil
}

// importStrixRuns imports legacy Strix run directories. A run is associated
// with old projects by the .cairn-pushed-<pid>.json markers (or the configured
// default project). Candidate findings go through T3.2's dedup path, coverage
// and cost are recorded per task, and raw artifacts are copied to the evidence
// store so they survive T5.3's retirement of the old host.
func (im *Importer) importStrixRuns(ctx context.Context, rep *Report, sourceProjects map[string]bool) error {
	dirs, err := listStrixRunDirs(im.opts.StrixRunsDir)
	if err != nil {
		return err
	}
	if len(dirs) == 0 {
		im.addWarning(rep, "strix runs dir %s contains no run.json directories", im.opts.StrixRunsDir)
		return nil
	}
	for _, dir := range dirs {
		im.importStrixRun(ctx, rep, dir, sourceProjects)
	}
	return nil
}

func (im *Importer) importStrixRun(ctx context.Context, rep *Report, dir string, sourceProjects map[string]bool) {
	entry := StrixRunReport{Dir: dir, RunID: filepath.Base(dir), Status: "skipped"}
	arts, err := strix.LoadArtifacts(dir)
	if err != nil {
		entry.Status = "failed"
		entry.Error = err.Error()
		rep.Errors = append(rep.Errors, fmt.Sprintf("strix run %s: %v", dir, err))
		im.counter(rep, "strix_runs").Failed++
		rep.StrixRuns = append(rep.StrixRuns, entry)
		return
	}
	runID := strings.TrimSpace(arts.RunID)
	if runID == "" {
		runID = filepath.Base(dir)
	}
	entry.RunID = runID
	entry.Findings = len(arts.Findings)
	entry.Coverage = len(arts.Coverage.Entries)
	entry.Artifacts = len(arts.Files)

	targets := readStrixProjectMarkers(dir)
	if len(targets) == 0 && strings.TrimSpace(im.opts.StrixDefaultProject) != "" {
		targets = []string{strings.TrimSpace(im.opts.StrixDefaultProject)}
	}
	if len(targets) == 0 {
		im.addWarning(rep, "strix run %s: no .cairn-pushed marker and no default project; skipped", runID)
		im.counter(rep, "strix_runs").Skipped++
		rep.StrixRuns = append(rep.StrixRuns, entry)
		return
	}

	imported, reused, skipped, failed := 0, 0, 0, 0
	var entryErrors []string
	for _, pid := range targets {
		entry.Projects = append(entry.Projects, pid)
		if !sourceProjects[pid] {
			im.addWarning(rep, "strix run %s: marker project %s is not in the snapshot; skipped", runID, pid)
			skipped++
			continue
		}
		im.counter(rep, "strix_runs").Read++
		if im.opts.DryRun {
			im.counter(rep, "strix_runs").Written++
			im.counter(rep, "strix_findings").Read += len(arts.Findings)
			im.counter(rep, "strix_findings").Written += len(arts.Findings)
			im.counter(rep, "strix_coverage").Read += len(arts.Coverage.Entries)
			im.counter(rep, "strix_coverage").Written += len(arts.Coverage.Entries)
			im.counter(rep, "strix_artifacts").Read += len(arts.Files)
			if im.resolver.dstDir != "" {
				im.counter(rep, "strix_artifacts").Written += len(arts.Files)
			} else {
				im.counter(rep, "strix_artifacts").Skipped += len(arts.Files)
			}
			imported++
			continue
		}
		mapped, err := im.strixRunMapped(ctx, pid, runID)
		if err != nil {
			entryErrors = append(entryErrors, err.Error())
			rep.Errors = append(rep.Errors, fmt.Sprintf("strix run %s project %s: %v", runID, pid, err))
			im.counter(rep, "strix_runs").Failed++
			failed++
			continue
		}
		if mapped {
			reused++
			im.counter(rep, "strix_runs").Reused++
			continue
		}
		taskID, ok, err := im.projectTaskID(ctx, pid)
		if err != nil {
			entryErrors = append(entryErrors, err.Error())
			rep.Errors = append(rep.Errors, fmt.Sprintf("strix run %s project %s: %v", runID, pid, err))
			im.counter(rep, "strix_runs").Failed++
			failed++
			continue
		}
		if !ok {
			im.addWarning(rep, "strix run %s: project %s has no imported task; skipped", runID, pid)
			im.counter(rep, "strix_runs").Skipped++
			skipped++
			continue
		}
		if err := im.storeStrixArtifacts(ctx, rep, pid, runID, dir, arts); err != nil {
			entryErrors = append(entryErrors, err.Error())
			rep.Errors = append(rep.Errors, fmt.Sprintf("strix run %s project %s artifacts: %v", runID, pid, err))
			im.counter(rep, "strix_runs").Failed++
			failed++
			continue
		}
		res, err := im.db.ImportStrixArtifacts(ctx, taskID, runID, arts)
		if err != nil {
			entryErrors = append(entryErrors, err.Error())
			rep.Errors = append(rep.Errors, fmt.Sprintf("strix run %s project %s import: %v", runID, pid, err))
			im.counter(rep, "strix_runs").Failed++
			failed++
			continue
		}
		entry.TaskIDs = append(entry.TaskIDs, taskID)
		legacy, _ := json.Marshal(map[string]any{
			"run_id": runID, "dir": dir, "projects": targets,
			"run_status": arts.Run.Status, "artifact_hash": arts.ArtifactHash,
			"findings": len(arts.Findings), "coverage": len(arts.Coverage.Entries),
		})
		if err := im.db.SaveCairnIDMap(ctx, db.CairnIDMapRow{
			Entity: "strix_run", OldProjectID: pid, OldID: runID,
			NewTaskID: taskID, CanonicalTable: "strix_scans", CanonicalRef: runID, Legacy: legacy,
		}); err != nil {
			entryErrors = append(entryErrors, err.Error())
			rep.Errors = append(rep.Errors, fmt.Sprintf("strix run %s project %s id map: %v", runID, pid, err))
			im.counter(rep, "strix_runs").Failed++
			failed++
			continue
		}
		im.counter(rep, "strix_runs").Written++
		im.counter(rep, "strix_findings").Read += len(arts.Findings)
		im.counter(rep, "strix_findings").Written += res.Inserted
		im.counter(rep, "strix_findings").Reused += res.Duplicates
		im.counter(rep, "strix_coverage").Read += len(arts.Coverage.Entries)
		im.counter(rep, "strix_coverage").Written += res.Coverage
		imported++
	}
	if len(entryErrors) > 0 {
		entry.Error = strings.Join(entryErrors, "; ")
	}
	switch {
	case failed > 0 && imported == 0 && reused == 0:
		entry.Status = "failed"
	case imported > 0:
		if im.opts.DryRun {
			entry.Status = "dry_run"
		} else {
			entry.Status = "imported"
		}
	case reused > 0:
		entry.Status = "reused"
	default:
		entry.Status = "skipped"
	}
	rep.StrixRuns = append(rep.StrixRuns, entry)
}

// storeStrixArtifacts copies run.json/coverage.json/findings.sarif into the
// content-addressed evidence store and records each file in cairn_evidence.
func (im *Importer) storeStrixArtifacts(ctx context.Context, rep *Report, pid, runID, dir string, arts *strix.Artifacts) error {
	names := make([]string, 0, len(arts.Files))
	for name := range arts.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := arts.Files[name]
		im.counter(rep, "strix_artifacts").Read++
		sha, stored, _, _, err := im.resolver.storeBytes(data)
		if err != nil {
			return err
		}
		status := "ok"
		detail := ""
		if stored == "" {
			status = "unverified"
			detail = "evidence copy disabled"
			im.counter(rep, "strix_artifacts").Skipped++
		} else {
			im.counter(rep, "strix_artifacts").Written++
		}
		if sha == "" {
			sha = arts.Hashes[name]
		}
		if err := im.db.RecordCairnEvidence(ctx, db.CairnEvidenceRecord{
			Entity: "strix_run", OldProjectID: pid, OldID: runID, Ref: name,
			ResolvedSource: filepath.Join(dir, name), SHA256: sha, SizeBytes: int64(len(data)),
			StoredPath: stored, Status: status, Detail: detail,
		}); err != nil {
			return err
		}
	}
	return nil
}
