package cairnimport

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/cairnsidecar"
)

func rowString(row cairnsidecar.Row, key string) string {
	v, ok := row[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case float64:
		if x == math.Trunc(x) && x >= math.MinInt64 && x <= math.MaxInt64 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "1"
		}
		return "0"
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	default:
		return fmt.Sprint(x)
	}
}

func rowInt64(row cairnsidecar.Row, key string) int64 {
	v, ok := row[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

func rowBool(row cairnsidecar.Row, key string) bool {
	v, ok := row[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(x))
		if err == nil {
			return b
		}
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n != 0
	}
	return false
}

var legacyTimeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
	"2006-01-02",
}

func parseLegacyTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range legacyTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func rowTime(row cairnsidecar.Row, key string) time.Time {
	return parseLegacyTime(rowString(row, key))
}

func rowPtrTime(row cairnsidecar.Row, key string) *time.Time {
	t := rowTime(row, key)
	if t.IsZero() {
		return nil
	}
	return &t
}

func rowLegacy(row cairnsidecar.Row) json.RawMessage {
	raw, err := json.Marshal(row)
	if err != nil {
		return nil
	}
	return raw
}

// MapLegacyFindingStatus maps Cairn's finding state machine onto ARTEX's triage
// statuses. Historical verified/fixed findings keep their reached state; a
// not-yet-verified legacy state maps to a candidate (pending) that still needs
// reproduction in ARTEX.
func MapLegacyFindingStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "open":
		return db.FindingPending
	case "in_progress":
		return db.FindingInProgress
	case "verified", "confirmed":
		return db.FindingConfirmed
	case "false_positive":
		return db.FindingFalsePositive
	case "fixed":
		return db.FindingFixed
	case "resolved":
		return db.FindingResolved
	case "retest_pending":
		return db.FindingPending
	case "wontfix":
		return db.FindingRiskAccepted
	case "ignored":
		return db.FindingIgnored
	case "duplicate":
		return db.FindingDuplicate
	case "risk_accepted":
		return db.FindingRiskAccepted
	default:
		return db.FindingPending
	}
}

// MapLegacyFindingSeverity maps legacy severities onto ARTEX's four levels.
// "info" is retained in the legacy row/id map but ARTEX only accepts
// critical/high/medium/low in its UI/filters, so it is stored as low.
func MapLegacyFindingSeverity(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical", "high", "medium", "low":
		return strings.ToLower(strings.TrimSpace(severity))
	case "info":
		return db.SeverityLow
	default:
		return db.SeverityLow
	}
}

func findRow(rows []cairnsidecar.Row, id string) cairnsidecar.Row {
	for _, r := range rows {
		if rowString(r, "id") == id {
			return r
		}
	}
	return nil
}

// buildProject converts one project's raw snapshot rows into the typed import
// payload. Evidence resolution is done separately because it touches the
// filesystem.
func buildProject(project cairnsidecar.Row, tables map[string][]cairnsidecar.Row, now time.Time) (*db.CairnImportProject, []string) {
	var warnings []string
	pid := rowString(project, "id")
	p := &db.CairnImportProject{
		ProjectID: pid,
		Title:     strings.TrimSpace(rowString(project, "title")),
		Status:    rowString(project, "status"),
		CreatedAt: rowTime(project, "created_at"),
		Legacy:    rowLegacy(project),
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	facts := tables["facts"]
	if origin := findRow(facts, "origin"); origin != nil {
		p.Origin = rowString(origin, "description")
	}
	if goal := findRow(facts, "goal"); goal != nil {
		p.Goal = rowString(goal, "description")
	}
	if p.Origin == "" {
		p.Origin = p.Title
	}
	if p.Goal == "" {
		p.Goal = p.Title
	}

	for _, row := range facts {
		p.Facts = append(p.Facts, db.CairnImportFact{
			ID:          rowString(row, "id"),
			Description: rowString(row, "description"),
			CreatedAt:   rowTime(row, "created_at"),
			Legacy:      rowLegacy(row),
		})
	}
	var latestConclusion time.Time
	for _, row := range tables["intents"] {
		concluded := rowPtrTime(row, "concluded_at")
		if concluded != nil && concluded.After(latestConclusion) {
			latestConclusion = *concluded
		}
		p.Intents = append(p.Intents, db.CairnImportIntent{
			ID:          rowString(row, "id"),
			Description: rowString(row, "description"),
			Creator:     rowString(row, "creator"),
			Worker:      rowString(row, "worker"),
			ToFactID:    rowString(row, "to_fact_id"),
			CreatedAt:   rowTime(row, "created_at"),
			ConcludedAt: concluded,
			Legacy:      rowLegacy(row),
		})
	}
	if !latestConclusion.IsZero() {
		p.CompletedAt = &latestConclusion
	}
	for _, row := range tables["intent_sources"] {
		p.IntentSources = append(p.IntentSources, db.CairnImportIntentSource{
			IntentID: rowString(row, "intent_id"),
			FactID:   rowString(row, "fact_id"),
		})
	}
	for _, row := range tables["hints"] {
		p.Hints = append(p.Hints, db.CairnImportHint{
			ID:        rowString(row, "id"),
			Content:   rowString(row, "content"),
			Creator:   rowString(row, "creator"),
			CreatedAt: rowTime(row, "created_at"),
			Legacy:    rowLegacy(row),
		})
	}
	for _, row := range tables["assets"] {
		kind := rowString(row, "kind")
		value := rowString(row, "value")
		spec, err := db.MapCairnAsset(kind, value)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("project %s asset %s (%s %q): %v", pid, rowString(row, "id"), kind, value, err))
			continue
		}
		p.Assets = append(p.Assets, db.CairnImportAsset{
			ID:          rowString(row, "id"),
			Kind:        kind,
			Value:       value,
			ParentID:    rowString(row, "parent_id"),
			FactID:      rowString(row, "fact_id"),
			DedupeKey:   rowString(row, "dedupe_key"),
			CreatedAt:   rowTime(row, "created_at"),
			Legacy:      rowLegacy(row),
			Type:        spec.Type,
			Domain:      spec.Domain,
			RootDomain:  spec.RootDomain,
			IP:          spec.IP,
			URL:         spec.URL,
			Method:      spec.Method,
			ServiceType: spec.ServiceType,
			ServiceName: spec.ServiceName,
			AppName:     spec.AppName,
			Port:        spec.Port,
		})
	}
	for _, row := range tables["asset_links"] {
		p.AssetLinks = append(p.AssetLinks, db.CairnImportAssetLink{
			AssetID: rowString(row, "asset_id"),
			RefKind: rowString(row, "ref_kind"),
			RefID:   rowString(row, "ref_id"),
		})
	}
	for _, row := range tables["findings"] {
		oldStatus := rowString(row, "status")
		oldSeverity := rowString(row, "severity")
		p.Findings = append(p.Findings, db.CairnImportFinding{
			ID:          rowString(row, "id"),
			Title:       rowString(row, "title"),
			Severity:    MapLegacyFindingSeverity(oldSeverity),
			Status:      MapLegacyFindingStatus(oldStatus),
			Description: rowString(row, "description"),
			AssetID:     rowString(row, "asset_id"),
			EvidenceRef: strings.TrimSpace(rowString(row, "evidence_ref")),
			SourceFact:  rowString(row, "source_fact_id"),
			RetestOf:    rowString(row, "retest_of"),
			CreatedAt:   rowTime(row, "created_at"),
			UpdatedAt:   rowTime(row, "updated_at"),
			Legacy:      rowLegacy(row),
		})
	}
	for _, row := range tables["receipts"] {
		p.Receipts = append(p.Receipts, db.CairnImportReceipt{
			ID:        rowString(row, "id"),
			Kind:      rowString(row, "kind"),
			IntentID:  rowString(row, "intent_id"),
			Status:    rowString(row, "status"),
			Detail:    rowString(row, "detail"),
			Error:     rowString(row, "error"),
			Result:    rowString(row, "result"),
			CreatedAt: rowTime(row, "created_at"),
			UpdatedAt: rowTime(row, "updated_at"),
			Legacy:    rowLegacy(row),
		})
	}
	if p.Title == "" {
		p.Title = "Cairn " + pid
	}
	return p, warnings
}
