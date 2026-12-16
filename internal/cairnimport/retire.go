package cairnimport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/strix"
)

// RetireStore is the read-only ARTEX view needed by retirement verification.
// *db.DB satisfies it; tests can provide a small in-memory implementation.
type RetireStore interface {
	LatestCairnImportRun(ctx context.Context, mode string) (*db.CairnImportRun, error)
	CairnImportRunsRunning(ctx context.Context) (int, error)
	CairnIDMap(ctx context.Context, entity, oldProjectID, oldID string) (*db.CairnIDMapRow, error)
	CairnTaskAlive(ctx context.Context, taskID int64) (bool, error)
	ListCairnEvidence(ctx context.Context) ([]db.CairnEvidenceEntry, error)
}

// RetireOptions controls the pre-retirement verification.
type RetireOptions struct {
	DataDir              string
	StrixRunsDir         string
	StrixDefaultProject  string
	AllowMissingEvidence bool
	Now                  func() time.Time
}

// RetireEvidenceReport summarizes evidence/artifact verification.
type RetireEvidenceReport struct {
	Total         int   `json:"total"`
	OK            int   `json:"ok"`
	Missing       int   `json:"missing"`
	Unverified    int   `json:"unverified"`
	FilesChecked  int   `json:"files_checked"`
	FilesVerified int   `json:"files_verified"`
	FilesMissing  int   `json:"files_missing"`
	FilesCorrupt  int   `json:"files_corrupt"`
	Bytes         int64 `json:"bytes"`
}

// RetireReport is the machine-readable retirement gate result.
type RetireReport struct {
	Version           int                  `json:"version"`
	CheckedAt         time.Time            `json:"checked_at"`
	SourceKind        string               `json:"source_kind"`
	SourceRef         string               `json:"source_ref"`
	SourceHash        string               `json:"source_hash"`
	ImportRunID       int64                `json:"import_run_id,omitempty"`
	ImportStatus      string               `json:"import_status,omitempty"`
	ImportSourceHash  string               `json:"import_source_hash,omitempty"`
	Projects          int                  `json:"projects"`
	MappedProjects    int                  `json:"mapped_projects"`
	UnmappedProjects  []string             `json:"unmapped_projects,omitempty"`
	DeadTaskProjects  []string             `json:"dead_task_projects,omitempty"`
	Evidence          RetireEvidenceReport `json:"evidence"`
	EvidenceProblems  []string             `json:"evidence_problems,omitempty"`
	StrixRuns         int                  `json:"strix_runs"`
	StrixRunsMapped   int                  `json:"strix_runs_mapped"`
	StrixRunsUnmapped []string             `json:"strix_runs_unmapped,omitempty"`
	StrixArtifacts    int                  `json:"strix_artifacts"`
	Failures          []string             `json:"failures"`
	Warnings          []string             `json:"warnings"`
	OK                bool                 `json:"ok"`
}

const retireProblemLimit = 100

func (r *RetireReport) fail(format string, args ...any) {
	if len(r.Failures) < retireProblemLimit {
		r.Failures = append(r.Failures, fmt.Sprintf(format, args...))
	}
}

func (r *RetireReport) warn(format string, args ...any) {
	if len(r.Warnings) < retireProblemLimit {
		r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
	}
}

func (r *RetireReport) evidenceProblem(format string, args ...any) {
	if len(r.EvidenceProblems) < retireProblemLimit {
		r.EvidenceProblems = append(r.EvidenceProblems, fmt.Sprintf(format, args...))
	}
}

func retireEvidenceKey(entity, projectID, oldID, ref string) string {
	return entity + "\x00" + projectID + "\x00" + oldID + "\x00" + ref
}

// VerifyRetirement verifies that the current snapshot was fully imported and
// that imported evidence files are present and intact. It only reads from ARTEX
// and the snapshot; it never stops services or changes configuration.
func VerifyRetirement(ctx context.Context, src Source, store RetireStore, opts RetireOptions) (*RetireReport, error) {
	if src == nil {
		return nil, errors.New("retirement verification requires a Cairn source")
	}
	if store == nil {
		return nil, errors.New("retirement verification requires an ARTEX store")
	}
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir != "" {
		abs, err := filepath.Abs(dataDir)
		if err != nil {
			return nil, err
		}
		dataDir = abs
	}
	rep := &RetireReport{
		Version:    ReportVersion,
		CheckedAt:  now,
		Failures:   []string{},
		Warnings:   []string{},
		SourceKind: src.Kind(),
		SourceRef:  src.Ref(),
	}
	info, err := src.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("read snapshot info: %w", err)
	}
	rep.SourceHash = info.SHA256

	run, err := store.LatestCairnImportRun(ctx, "apply")
	if err != nil {
		return nil, err
	}
	if run == nil {
		rep.fail("没有 apply 导入记录；请先完成 T5.2 导入")
	} else {
		rep.ImportRunID = run.ID
		rep.ImportStatus = run.Status
		rep.ImportSourceHash = run.SourceHash
		if run.Status != "succeeded" {
			rep.fail("最近一次 apply 导入状态为 %q（需要 succeeded）", run.Status)
		}
		if run.SourceHash != "" && !strings.EqualFold(run.SourceHash, info.SHA256) {
			rep.fail("当前快照 sha256 (%s) 与最近成功导入记录的 source_hash (%s) 不一致", info.SHA256, run.SourceHash)
		}
	}
	running, err := store.CairnImportRunsRunning(ctx)
	if err != nil {
		return nil, err
	}
	if running > 0 {
		rep.fail("仍有 %d 个 running 状态的导入记录；请等待或排查后再退役", running)
	}

	projects, err := fetchAllProjects(ctx, src)
	if err != nil {
		return nil, err
	}
	projectSet := map[string]bool{}
	sourceFindingRefs := map[string]bool{}
	expectedFindings := info.Tables["findings"]
	for _, row := range projects {
		pid := rowString(row, "id")
		if pid == "" {
			rep.fail("快照中存在空的 project id")
			continue
		}
		projectSet[pid] = true
		rep.Projects++
		mapping, err := store.CairnIDMap(ctx, "project", pid, pid)
		if err != nil {
			return nil, err
		}
		if mapping == nil || mapping.NewTaskID == 0 {
			rep.UnmappedProjects = append(rep.UnmappedProjects, pid)
			rep.fail("旧项目 %s 没有导入任务映射", pid)
			continue
		}
		alive, err := store.CairnTaskAlive(ctx, mapping.NewTaskID)
		if err != nil {
			return nil, err
		}
		if !alive {
			rep.DeadTaskProjects = append(rep.DeadTaskProjects, pid)
			rep.fail("旧项目 %s 映射的 task %d 已删除或不存在", pid, mapping.NewTaskID)
			continue
		}
		rep.MappedProjects++
	}
	if expectedFindings > 0 {
		for pid := range projectSet {
			rows, err := fetchAll(ctx, src, pid, "findings", expectedFindings)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				ref := strings.TrimSpace(rowString(row, "evidence_ref"))
				if ref == "" {
					continue
				}
				fid := rowString(row, "id")
				sourceFindingRefs[retireEvidenceKey("finding", pid, fid, ref)] = true
			}
		}
	}

	evidence, err := store.ListCairnEvidence(ctx)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]db.CairnEvidenceEntry, len(evidence))
	for _, e := range evidence {
		key := retireEvidenceKey(e.Entity, e.OldProjectID, e.OldID, e.Ref)
		byKey[key] = e
		rep.Evidence.Total++
		switch e.Status {
		case "ok":
			rep.Evidence.OK++
		case "missing":
			rep.Evidence.Missing++
			rep.evidenceProblem("missing: %s", key)
		case "unverified":
			rep.Evidence.Unverified++
			rep.evidenceProblem("unverified: %s", key)
		default:
			rep.Evidence.Unverified++
			rep.evidenceProblem("status %q: %s", e.Status, key)
		}
		if e.Status != "ok" {
			continue
		}
		rep.Evidence.FilesChecked++
		if strings.TrimSpace(e.StoredPath) == "" {
			rep.Evidence.FilesMissing++
			rep.fail("证据 %s 状态为 ok 但没有 stored_path", key)
			continue
		}
		full := e.StoredPath
		if !filepath.IsAbs(full) {
			if dataDir == "" {
				rep.fail("证据 %s 使用相对路径但未提供 data dir", key)
				continue
			}
			full = filepath.Join(dataDir, full)
			if !within(dataDir, full) {
				rep.fail("证据 %s 的相对路径逃出 data dir: %s", key, e.StoredPath)
				continue
			}
		}
		st, statErr := os.Stat(full)
		if statErr != nil || !st.Mode().IsRegular() {
			rep.Evidence.FilesMissing++
			rep.fail("证据文件缺失: %s (%s)", key, full)
			continue
		}
		if e.SizeBytes > 0 && st.Size() != e.SizeBytes {
			rep.Evidence.FilesCorrupt++
			rep.fail("证据文件大小不符: %s (%d != %d)", key, st.Size(), e.SizeBytes)
			continue
		}
		if e.SHA256 != "" {
			sum, n, hashErr := hashFile(full)
			if hashErr != nil {
				rep.Evidence.FilesCorrupt++
				rep.fail("证据文件无法读取: %s: %v", key, hashErr)
				continue
			}
			if !strings.EqualFold(sum, e.SHA256) {
				rep.Evidence.FilesCorrupt++
				rep.fail("证据文件 sha256 不符: %s", key)
				continue
			}
			if e.SizeBytes > 0 && n != e.SizeBytes {
				rep.Evidence.FilesCorrupt++
				rep.fail("证据文件校验大小不符: %s", key)
				continue
			}
		}
		rep.Evidence.FilesVerified++
		rep.Evidence.Bytes += st.Size()
	}
	for key := range sourceFindingRefs {
		if _, ok := byKey[key]; !ok {
			rep.fail("旧 finding 证据引用没有导入记录: %s", key)
		}
	}
	if rep.Evidence.Missing > 0 || rep.Evidence.Unverified > 0 {
		msg := fmt.Sprintf("证据记录中有 %d 条 missing、%d 条 unverified", rep.Evidence.Missing, rep.Evidence.Unverified)
		if opts.AllowMissingEvidence {
			rep.warn("%s（已通过 -allow-missing-evidence 放行）", msg)
		} else {
			rep.fail("%s（如确认可接受，使用 -allow-missing-evidence 放行）", msg)
		}
	}

	if strings.TrimSpace(opts.StrixRunsDir) != "" {
		dirs, err := listStrixRunDirs(opts.StrixRunsDir)
		if err != nil {
			return nil, err
		}
		for _, dir := range dirs {
			arts, err := strix.LoadArtifacts(dir)
			if err != nil {
				rep.fail("读取旧 Strix run %s 失败: %v", dir, err)
				continue
			}
			runID := strings.TrimSpace(arts.RunID)
			if runID == "" {
				runID = filepath.Base(dir)
			}
			targets := readStrixProjectMarkers(dir)
			if len(targets) == 0 && strings.TrimSpace(opts.StrixDefaultProject) != "" {
				targets = []string{strings.TrimSpace(opts.StrixDefaultProject)}
			}
			if len(targets) == 0 {
				rep.warn("旧 Strix run %s 没有项目标记，无法核对归属", runID)
				continue
			}
			for _, pid := range targets {
				if !projectSet[pid] {
					rep.warn("旧 Strix run %s 的项目标记 %s 不在快照中", runID, pid)
					continue
				}
				rep.StrixRuns++
				mapping, err := store.CairnIDMap(ctx, "strix_run", pid, runID)
				if err != nil {
					return nil, err
				}
				if mapping == nil {
					rep.StrixRunsUnmapped = append(rep.StrixRunsUnmapped, runID+"/"+pid)
					rep.fail("旧 Strix run %s 未导入项目 %s", runID, pid)
				} else {
					rep.StrixRunsMapped++
				}
				for name := range arts.Files {
					rep.StrixArtifacts++
					key := retireEvidenceKey("strix_run", pid, runID, name)
					if _, ok := byKey[key]; !ok {
						rep.fail("旧 Strix 产物没有证据记录: %s", key)
					}
				}
			}
		}
	} else {
		rep.warn("未提供 -strix-runs-dir；只校验了已登记的 Strix 产物证据，未核对旧 run 是否全部导入")
	}

	rep.OK = len(rep.Failures) == 0
	return rep, nil
}
