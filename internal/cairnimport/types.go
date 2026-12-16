// Package cairnimport migrates the legacy Cairn read-only snapshot (T5.1) into
// ARTEX (T5.2). It never writes to the legacy source, keeps an explicit legacy
// id map, verifies the snapshot hash/table counts, and records where evidence
// files resolved. Dry-run performs the same reads and checks without touching
// ARTEX's database or filesystem.
package cairnimport

import "time"

// ReportVersion is bumped when the JSON report shape changes incompatibly.
const ReportVersion = 1

// Counter is the per-entity outcome of one import run.
type Counter struct {
	Read    int `json:"read"`
	Written int `json:"written"` // dry-run: rows that would be written
	Reused  int `json:"reused"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

// EvidenceReport summarizes legacy finding evidence resolution.
type EvidenceReport struct {
	Refs       int   `json:"refs"`
	Copied     int   `json:"copied"`
	Existing   int   `json:"existing"`
	Missing    int   `json:"missing"`
	Unverified int   `json:"unverified"`
	Bytes      int64 `json:"bytes"`
}

// ProjectReport is the per-project summary line.
type ProjectReport struct {
	ProjectID string   `json:"project_id"`
	Title     string   `json:"title,omitempty"`
	TaskID    int64    `json:"task_id,omitempty"`
	Status    string   `json:"status"` // dry_run|imported|reused|failed
	Warnings  []string `json:"warnings,omitempty"`
}

// StrixRunReport is the per-legacy-Strix-run summary line.
type StrixRunReport struct {
	RunID     string   `json:"run_id"`
	Dir       string   `json:"dir"`
	Projects  []string `json:"projects,omitempty"`
	TaskIDs   []int64  `json:"task_ids,omitempty"`
	Findings  int      `json:"findings"`
	Coverage  int      `json:"coverage"`
	Artifacts int      `json:"artifacts"`
	Status    string   `json:"status"` // dry_run|imported|reused|skipped
	Error     string   `json:"error,omitempty"`
}

// Report is the stdout/report-file payload of one importer execution.
type Report struct {
	Version          int                 `json:"version"`
	Mode             string              `json:"mode"`
	SourceKind       string              `json:"source_kind"`
	SourceRef        string              `json:"source_ref"`
	SourceHash       string              `json:"source_hash"`
	ExpectedHash     string              `json:"expected_hash,omitempty"`
	EvidenceRoot     string              `json:"evidence_root,omitempty"`
	EvidenceDir      string              `json:"evidence_dir,omitempty"`
	StartedAt        time.Time           `json:"started_at"`
	FinishedAt       time.Time           `json:"finished_at"`
	TableExpected    map[string]int64    `json:"table_expected"`
	TableRead        map[string]int64    `json:"table_read"`
	UnimportedTables map[string]int64    `json:"unimported_tables,omitempty"`
	Counts           map[string]*Counter `json:"counts"`
	Evidence         EvidenceReport      `json:"evidence"`
	Projects         []ProjectReport     `json:"projects,omitempty"`
	StrixRuns        []StrixRunReport    `json:"strix_runs,omitempty"`
	Warnings         []string            `json:"warnings"`
	Errors           []string            `json:"errors"`
}

// Options controls one import run. DryRun still reads the source and validates
// evidence paths/hashes, but does not open ARTEX's database or write files.
type Options struct {
	DryRun              bool
	ExpectSHA256        string
	EvidenceRoot        string // legacy runs root used to resolve evidence_ref
	EvidenceDir         string // content-addressed copy destination ("" disables copy)
	DataDir             string // ARTEX data dir, used to make stored_path relative
	StrixRunsDir        string // legacy Strix runs root (optional)
	StrixDefaultProject string // project for runs without .cairn-pushed markers
	MaxEvidenceBytes    int64  // 0 = default
	Now                 func() time.Time
}

// ImportedTables are the legacy tables copied by the importer. projects is
// handled separately so it also covers snapshot-level verification.
var ImportedTables = []string{
	"facts", "intents", "intent_sources", "hints", "assets",
	"asset_links", "findings", "receipts",
}
