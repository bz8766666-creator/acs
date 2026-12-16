package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/strix"
)

// StrixImportResult is returned by ImportStrixArtifacts and is safe to expose
// through the MCP pull tool.
type StrixImportResult struct {
	RunID        string  `json:"run_id"`
	TaskID       int64   `json:"task_id"`
	Status       string  `json:"status"`
	Candidates   int     `json:"candidates"`
	Inserted     int     `json:"inserted"`
	Duplicates   int     `json:"duplicates"`
	Coverage     int     `json:"coverage"`
	CostUSD      float64 `json:"cost_usd"`
	ArtifactHash string  `json:"artifact_hash,omitempty"`
}

func strixRunStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "done", "success", "succeeded", "finished":
		return "done"
	case "failed", "error", "cancelled", "canceled", "stopped":
		if strings.HasPrefix(strings.ToLower(status), "cancel") || strings.EqualFold(status, "stopped") {
			return "cancelled"
		}
		return "failed"
	case "":
		return "running"
	default:
		return strings.ToLower(strings.TrimSpace(status))
	}
}

// ImportStrixArtifacts imports one runner's artifacts. External findings become
// pending candidates with source=strix; the T2.4 dedup key makes repeated pulls
// idempotent. Coverage entries and the run's LLM cost are linked to the task.
func (d *DB) ImportStrixArtifacts(ctx context.Context, taskID int64, runnerRunID string, a *strix.Artifacts) (*StrixImportResult, error) {
	if taskID <= 0 || a == nil {
		return nil, fmt.Errorf("strix import requires task and artifacts")
	}
	if strings.TrimSpace(runnerRunID) == "" {
		runnerRunID = a.RunID
	}
	if runnerRunID == "" {
		return nil, fmt.Errorf("strix import requires run_id")
	}
	// Store a scan row when the caller did not register one first. In the normal
	// MCP path the scan is registered at start; this also makes offline imports
	// and tests self-contained.
	scan, err := d.GetStrixScan(runnerRunID)
	if err != nil {
		return nil, err
	}
	if scan == nil {
		scan = &StrixScan{RunID: runnerRunID, TaskID: taskID, Mode: "quick", Status: "running"}
		if err := d.CreateStrixScan(*scan); err != nil {
			return nil, err
		}
	}
	res := &StrixImportResult{RunID: runnerRunID, TaskID: taskID, ArtifactHash: a.ArtifactHash}
	for i := range a.Findings {
		f := a.Findings[i]
		ref := strix.CandidateSourceRef(a.RunID, f, i)
		if strings.TrimSpace(a.RunID) == "" {
			ref = strix.CandidateSourceRef(runnerRunID, f, i)
		}
		evidence := strings.TrimSpace(strings.Join(nonEmptyStrings(
			f.Description, f.Impact, f.TechnicalAnalysis, f.PoC, f.Evidence, strings.Join(f.Locations, ", "),
		), "\n\n"))
		in := FindingCandidateInput{
			TaskID:    taskID,
			VulnClass: f.VulnClass,
			Name:      f.Title,
			Severity:  f.Severity,
			Summary:   f.Summary,
			Evidence:  evidence,
			Worker:    "strix",
			Source:    FindingSourceStrix,
			SourceRef: ref,
			DedupKey:  FindingCandidateKey(FindingSourceStrix, ref, f.VulnClass, f.Title, nil),
		}
		id, inserted, err := d.AddFindingCandidate(in)
		if err != nil {
			return res, err
		}
		res.Candidates++
		if inserted {
			res.Inserted++
		} else {
			res.Duplicates++
		}
		_ = id
	}
	for i, entry := range a.Coverage.Entries {
		raw, _ := json.Marshal(entry.Raw)
		if err := d.UpsertStrixCoverage(ctx, taskID, runnerRunID, i, entry.Surface, entry.Outcome, raw); err != nil {
			return res, err
		}
		res.Coverage++
	}
	if a.Usage.CostUSD > 0 || a.Usage.InputTokens > 0 || a.Usage.OutputTokens > 0 {
		u := &LLMUsage{
			TaskID:       strconv.FormatInt(taskID, 10),
			Worker:       "strix",
			Model:        "strix",
			ProfileName:  "strix",
			InputTokens:  a.Usage.InputTokens,
			OutputTokens: a.Usage.OutputTokens,
			Status:       "ok",
			USD:          a.Usage.CostUSD,
			AgentKey:     scan.AgentKey,
			RunID:        runnerRunID,
			IntentID:     scan.IntentID,
			Engine:       "strix",
			PriceSource:  "strix_run_json",
		}
		recorded, err := d.StrixRunUsageRecorded(ctx, taskID, runnerRunID)
		if err != nil {
			return res, err
		}
		if !recorded {
			if err := d.InsertLLMUsage(u); err != nil {
				return res, err
			}
		}
		res.CostUSD = a.Usage.CostUSD
	}
	status := strixRunStatus(a.Run.Status)
	if scan.Status == "cancelled" {
		status = "cancelled"
	}
	if err := d.MarkStrixScanImported(runnerRunID, status, a.ArtifactHash, a.Usage.CostUSD, a.RunRaw, a.CoverageRaw, ""); err != nil {
		return res, err
	}
	res.Status = status
	return res, nil
}

func nonEmptyStrings(vals ...string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// StrixImportsSince is a lightweight observability helper used by tests/admin.
func (d *DB) StrixImportTime(runID string) (*time.Time, error) {
	var at *time.Time
	err := d.QueryRow(`SELECT imported_at FROM strix_scans WHERE run_id=$1`, runID).Scan(&at)
	return at, err
}
