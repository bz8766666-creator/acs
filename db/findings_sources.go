package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Finding provenance. Native findings are written by ARTEX's own agents and are
// eligible for no-result accounting immediately. External rows (Strix/SARIF/
// import/correlation) are candidates until reproduced.
const (
	FindingSourceNative   = "native"
	FindingSourceStrix    = "strix"
	FindingSourceExternal = "external"
	FindingSourceImport   = "import"
)

// NormalizeFindingSource maps legacy/empty provenance to native and trims values.
func NormalizeFindingSource(source string) string {
	source = strings.TrimSpace(strings.ToLower(source))
	if source == "" {
		return FindingSourceNative
	}
	return source
}

// IsExternalFindingSource reports whether a finding came from outside the native
// agent path and therefore needs reproduction before confirmation.
func IsExternalFindingSource(source string) bool {
	return NormalizeFindingSource(source) != FindingSourceNative
}

// ErrFindingStatusTransition is returned when a source-specific state transition
// is not allowed (notably confirming an external candidate without reproduction).
var ErrFindingStatusTransition = errors.New("invalid finding status transition")

// ValidateFindingStatusTransition validates the status value and source-specific
// rules. Native findings keep the existing permissive triage surface; external
// candidates must pass through in_progress (the reproduction step) before they
// can be confirmed/resolved/fixed.
func ValidateFindingStatusTransition(from, to, source string) error {
	if !ValidFindingStatus(from) {
		return fmt.Errorf("%w: unknown from status %q", ErrFindingStatusTransition, from)
	}
	if !ValidFindingStatus(to) {
		return fmt.Errorf("%w: unknown to status %q", ErrFindingStatusTransition, to)
	}
	if from == to {
		return nil
	}
	if !IsExternalFindingSource(source) {
		return nil
	}
	switch to {
	case FindingConfirmed:
		if from != FindingInProgress {
			return fmt.Errorf("%w: external candidate must be reproduced (pending → in_progress) before confirmed", ErrFindingStatusTransition)
		}
	case FindingResolved, FindingFixed:
		if from != FindingInProgress && from != FindingConfirmed {
			return fmt.Errorf("%w: external candidate must be reproduced before %s", ErrFindingStatusTransition, to)
		}
	}
	return nil
}

// FindingCandidateInput is the untrusted product of an external engine. It is
// always stored as pending, with source provenance and a dedup key.
type FindingCandidateInput struct {
	TaskID    int64
	NodeID    int64
	VulnClass string
	Name      string
	Severity  string
	Summary   string
	Evidence  string
	Worker    string
	AssetIDs  []int64
	Source    string
	SourceRef string
	DedupKey  string
}

// FindingCandidateKey builds a stable dedup key for a candidate. An explicit
// source_ref (for example a Strix run + finding id) wins; otherwise the key uses
// normalized source, vuln class, name and anchored asset ids.
func FindingCandidateKey(source, sourceRef, vulnclass, name string, assetIDs []int64) string {
	source = NormalizeFindingSource(source)
	ref := strings.TrimSpace(sourceRef)
	h := sha256.New()
	if ref != "" {
		fmt.Fprintf(h, "ref\x00%s\x00%s", source, ref)
	} else {
		ids := append([]int64(nil), assetIDs...)
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		parts := []string{
			strings.ToLower(strings.TrimSpace(vulnclass)),
			strings.ToLower(strings.TrimSpace(name)),
		}
		for _, id := range ids {
			parts = append(parts, strconv.FormatInt(id, 10))
		}
		fmt.Fprintf(h, "semantic\x00%s\x00%s", source, strings.Join(parts, "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AddFindingCandidate inserts an external finding as pending. A duplicate
// (task_id, dedup_key) returns the existing row id and inserted=false, so
// repeated SARIF/Strix imports cannot create duplicate findings or inflate stats.
func (d *DB) AddFindingCandidate(in FindingCandidateInput) (id int64, inserted bool, err error) {
	if in.TaskID <= 0 {
		return 0, false, errors.New("candidate finding requires task_id")
	}
	source := NormalizeFindingSource(in.Source)
	if source == FindingSourceNative {
		return 0, false, errors.New("native findings must use the agent finding path")
	}
	key := strings.TrimSpace(in.DedupKey)
	if key == "" {
		key = FindingCandidateKey(source, in.SourceRef, in.VulnClass, in.Name, in.AssetIDs)
	}
	if key == "" {
		return 0, false, errors.New("candidate finding requires dedup key")
	}
	worker := strings.TrimSpace(in.Worker)
	if worker == "" {
		worker = source
	}
	assets := in.AssetIDs
	if assets == nil {
		assets = []int64{}
	}
	raw, _ := json.Marshal(assets)
	var nid *int64
	if in.NodeID > 0 {
		nid = &in.NodeID
	}
	var rowID int64
	insertErr := d.QueryRow(`INSERT INTO findings
		(task_id, node_id, vulnclass, name, severity, summary, evidence, worker, asset_ids, status, source, source_ref, dedup_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending', $10, $11, $12)
		ON CONFLICT (task_id, dedup_key) WHERE dedup_key <> '' DO NOTHING
		RETURNING id`,
		in.TaskID, nid, in.VulnClass, in.Name, in.Severity, in.Summary, in.Evidence,
		worker, string(raw), source, in.SourceRef, key).Scan(&rowID)
	if insertErr == nil {
		return rowID, true, nil
	}
	if !errors.Is(insertErr, sql.ErrNoRows) {
		return 0, false, insertErr
	}
	if err := d.QueryRow(`SELECT id FROM findings WHERE task_id=$1 AND dedup_key=$2`, in.TaskID, key).Scan(&rowID); err != nil {
		return 0, false, err
	}
	return rowID, false, nil
}
