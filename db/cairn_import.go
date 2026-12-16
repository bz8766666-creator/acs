package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// T5.2 Cairn legacy import. The importer reads a read-only snapshot (SQLite or
// the T5.1 sidecar) and writes each legacy project into a fresh ARTEX task. The
// old project row maps to a task, its facts/intents/hints/findings become
// exploration nodes, and the standalone findings/assets/receipts keep their own
// canonical rows. cairn_id_map records every mapping so a rerun is idempotent.
//
// Imported tasks are intentionally paused: historical data must be inspectable
// without an unpause/restart unexpectedly resuming old autonomous work.

const cairnImportLockKey int64 = 7337741013

// CairnImportProject is one legacy Cairn project and all of its importable rows.
type CairnImportProject struct {
	ProjectID   string
	Title       string
	Origin      string
	Goal        string
	Status      string
	CreatedAt   time.Time
	CompletedAt *time.Time
	Legacy      json.RawMessage

	Facts         []CairnImportFact
	Intents       []CairnImportIntent
	IntentSources []CairnImportIntentSource
	Hints         []CairnImportHint
	Assets        []CairnImportAsset
	AssetLinks    []CairnImportAssetLink
	Findings      []CairnImportFinding
	Receipts      []CairnImportReceipt
}

// CairnImportFact is one legacy fact row. "origin" is represented by the task's
// seeded origin node and "goal" becomes a goal node instead of a fact node.
type CairnImportFact struct {
	ID          string
	Description string
	CreatedAt   time.Time
	Legacy      json.RawMessage
}

type CairnImportIntent struct {
	ID          string
	Description string
	Creator     string
	Worker      string
	ToFactID    string
	CreatedAt   time.Time
	ConcludedAt *time.Time
	Legacy      json.RawMessage
}

type CairnImportIntentSource struct {
	IntentID string
	FactID   string
}

type CairnImportHint struct {
	ID        string
	Content   string
	Creator   string
	CreatedAt time.Time
	Legacy    json.RawMessage
}

// CairnImportAsset carries both the legacy row and the pre-mapped ARTEX fields
// from MapCairnAsset. Keeping the mapping out of the transaction lets the
// importer report an unmappable legacy asset without aborting the project.
type CairnImportAsset struct {
	ID        string
	Kind      string
	Value     string
	ParentID  string
	FactID    string
	DedupeKey string
	CreatedAt time.Time
	Legacy    json.RawMessage

	Type        string
	Domain      string
	RootDomain  string
	IP          string
	URL         string
	Method      string
	ServiceType string
	ServiceName string
	AppName     string
	Port        int
}

type CairnImportAssetLink struct {
	AssetID string
	RefKind string
	RefID   string
}

type CairnImportFinding struct {
	ID          string
	Title       string
	Severity    string
	Status      string
	Description string
	AssetID     string
	EvidenceRef string
	SourceFact  string
	RetestOf    string
	CreatedAt   time.Time
	UpdatedAt   time.Time

	EvidenceText       string
	EvidenceStatus     string // none|ok|missing|unverified
	EvidenceSourcePath string
	EvidenceStoredPath string
	EvidenceSHA256     string
	EvidenceSize       int64
	EvidenceDetail     string

	Legacy json.RawMessage
}

type CairnImportReceipt struct {
	ID        string
	Kind      string
	IntentID  string
	Status    string
	Detail    string
	Error     string
	Result    string
	CreatedAt time.Time
	UpdatedAt time.Time
	Legacy    json.RawMessage
}

// CairnImportProjectResult reports what one project import did. Written/Skipped
// are keyed by entity name (facts, intents, hints, assets, findings, receipts,
// evidence, nodes, edges, anchors, asset_links).
type CairnImportProjectResult struct {
	TaskID   int64
	Reused   bool
	Written  map[string]int
	Skipped  map[string]int
	Warnings []string
}

// CairnAssetSpec is the ARTEX representation of a legacy Cairn asset value.
type CairnAssetSpec struct {
	Type        string
	Domain      string
	RootDomain  string
	IP          string
	URL         string
	Method      string
	ServiceType string
	ServiceName string
	AppName     string
	Port        int
}

// MapCairnAsset converts one legacy (kind,value) pair into ARTEX asset fields.
// Legacy values are free-form, so unsupported forms return an error that the
// importer records as a skipped row rather than corrupting the asset table.
func MapCairnAsset(kind, value string) (CairnAssetSpec, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	value = strings.TrimSpace(value)
	if value == "" {
		return CairnAssetSpec{}, errors.New("empty asset value")
	}
	switch kind {
	case "root_domain":
		d := DomainKey(value)
		if d == "" {
			return CairnAssetSpec{}, errors.New("empty root domain")
		}
		return CairnAssetSpec{Type: "root_domain", Domain: d, RootDomain: d}, nil
	case "subdomain":
		d := DomainKey(value)
		if d == "" {
			return CairnAssetSpec{}, errors.New("empty subdomain")
		}
		root, _ := RootDomain(d)
		if root == "" {
			root = d
		}
		return CairnAssetSpec{Type: "subdomain", Domain: d, RootDomain: root}, nil
	case "ip":
		if net.ParseIP(value) == nil {
			return CairnAssetSpec{}, fmt.Errorf("invalid ip %q", value)
		}
		return CairnAssetSpec{Type: "ip", IP: value}, nil
	case "app":
		return CairnAssetSpec{Type: "app", AppName: value}, nil
	case "service":
		return mapCairnService(value)
	case "endpoint":
		return mapCairnEndpoint(value)
	default:
		return CairnAssetSpec{}, fmt.Errorf("unknown asset kind %q", kind)
	}
}

func mapCairnService(value string) (CairnAssetSpec, error) {
	raw := strings.TrimSpace(value)
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return CairnAssetSpec{Type: "service", ServiceType: "http", URL: raw}, nil
	}
	// Legacy service values were normalized to host:port, but some rows are a
	// bare host or include a path. Strip a path/query and accept both forms.
	hostPort := raw
	if i := strings.IndexAny(hostPort, "/?#"); i >= 0 {
		hostPort = hostPort[:i]
	}
	host := hostPort
	port := 0
	if strings.HasPrefix(hostPort, "[") {
		if h, ps, err := net.SplitHostPort(hostPort); err == nil {
			host, port = h, parseCairnPort(ps)
		}
	} else if strings.Count(hostPort, ":") == 1 && net.ParseIP(hostPort) == nil {
		h, ps, _ := strings.Cut(hostPort, ":")
		host = h
		port = parseCairnPort(strings.TrimSpace(ps))
	} else if h, ps, err := net.SplitHostPort(hostPort); err == nil {
		host, port = h, parseCairnPort(ps)
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return CairnAssetSpec{}, fmt.Errorf("service value %q has no host", value)
	}
	spec := CairnAssetSpec{Type: "service", ServiceType: "other", Port: port, ServiceName: legacyServiceName(port)}
	if ip := net.ParseIP(host); ip != nil {
		spec.IP = host
		return spec, nil
	}
	domain := DomainKey(host)
	if domain == "" {
		return CairnAssetSpec{}, fmt.Errorf("service value %q has no host", value)
	}
	root, _ := RootDomain(domain)
	if root == "" {
		root = domain
	}
	spec.Domain = domain
	spec.RootDomain = root
	return spec, nil
}

func parseCairnPort(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 || n > 65535 {
		return 0
	}
	return n
}

func legacyServiceName(port int) string {
	names := map[int]string{
		21: "ftp", 22: "ssh", 25: "smtp", 53: "dns", 80: "http", 110: "pop3",
		143: "imap", 443: "https", 445: "smb", 1433: "mssql", 3306: "mysql",
		3389: "rdp", 5432: "postgres", 6379: "redis", 8080: "http-proxy",
		9200: "elasticsearch", 27017: "mongodb",
	}
	if name, ok := names[port]; ok {
		return name
	}
	return "unknown"
}

func mapCairnEndpoint(value string) (CairnAssetSpec, error) {
	raw := strings.TrimSpace(value)
	method := "GET"
	urlPart := raw
	if parts := strings.SplitN(raw, " ", 2); len(parts) == 2 && isHTTPMethodToken(parts[0]) && strings.TrimSpace(parts[1]) != "" {
		method = strings.ToUpper(parts[0])
		urlPart = strings.TrimSpace(parts[1])
	}
	if urlPart == "" {
		return CairnAssetSpec{}, errors.New("endpoint has no value")
	}
	return CairnAssetSpec{Type: "endpoint", Method: method, URL: urlPart}, nil
}

func isHTTPMethodToken(s string) bool {
	if s == "" || len(s) > 10 {
		return false
	}
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}

// cairnTaskStatus maps the legacy project status onto a valid ARTEX task state.
// Active projects are imported paused so no old autonomous loop starts by itself.
func cairnTaskStatus(status string) (taskStatus string, paused bool, pauseReason string) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed":
		return "done", false, ""
	case "stopped":
		return "paused", true, "cairn legacy project stopped"
	default:
		return "created", true, "cairn legacy project; imported paused for review"
	}
}

func cairnReceiptState(status string) (state string, isError bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "succeeded", "success", "done":
		return "done", false
	case "failed", "failure", "error", "cancelled", "canceled":
		return "failed", true
	default:
		return "running", false
	}
}

func cairnTimeOrNow(t, now time.Time) time.Time {
	if t.IsZero() {
		return now
	}
	return t.UTC()
}

func cairnJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

func cairnLegacyWithNode(raw json.RawMessage, nodeID int64) json.RawMessage {
	m := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	m["node_id"] = nodeID
	b, _ := json.Marshal(m)
	return b
}

func (r *CairnImportProjectResult) warn(format string, args ...any) {
	if len(r.Warnings) >= 200 {
		return
	}
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

func (r *CairnImportProjectResult) add(key string, n int) {
	if r.Written == nil {
		r.Written = map[string]int{}
	}
	r.Written[key] += n
}

func (r *CairnImportProjectResult) skip(key string, n int) {
	if r.Skipped == nil {
		r.Skipped = map[string]int{}
	}
	r.Skipped[key] += n
}

// cairnNode is the insertable form of one exploration node.
type cairnNode struct {
	Kind      string
	State     string
	Origin    string
	Priority  int
	Payload   []byte
	CreatedAt time.Time
	UpdatedAt time.Time
	Completed *time.Time
}

func insertCairnNode(ctx context.Context, tx *sql.Tx, expID int64, n cairnNode) (int64, error) {
	if n.Origin == "" {
		n.Origin = "cairn"
	}
	var id int64
	err := tx.QueryRowContext(ctx, `
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin, created_at, updated_at, completed_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		expID, n.Kind, string(n.Payload), n.Priority, n.State, n.Origin, n.CreatedAt, n.UpdatedAt, n.Completed).Scan(&id)
	return id, err
}

func insertCairnEdge(ctx context.Context, tx *sql.Tx, expID, src, dst int64, rel string) (bool, error) {
	if src <= 0 || dst <= 0 || src == dst {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id) VALUES ($1,$2,$3,$4)
ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`, expID, src, rel, dst)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func insertCairnAnchor(ctx context.Context, tx *sql.Tx, nodeID, assetID int64) (bool, error) {
	if nodeID <= 0 || assetID <= 0 {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, nodeID, assetID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func upsertCairnIDMap(ctx context.Context, tx *sql.Tx, entity, oldProject, oldID string, taskID int64, table string, canonID int64, canonRef string, legacy json.RawMessage, now time.Time) error {
	var taskArg, canonArg any
	if taskID > 0 {
		taskArg = taskID
	}
	if canonID > 0 {
		canonArg = canonID
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO cairn_id_map(entity, old_project_id, old_id, new_task_id, canonical_table, canonical_id, canonical_ref, legacy, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$9)
ON CONFLICT (entity, old_project_id, old_id) DO UPDATE SET
    new_task_id = EXCLUDED.new_task_id,
    canonical_table = EXCLUDED.canonical_table,
    canonical_id = EXCLUDED.canonical_id,
    canonical_ref = EXCLUDED.canonical_ref,
    legacy = EXCLUDED.legacy,
    updated_at = EXCLUDED.updated_at`,
		entity, oldProject, oldID, taskArg, table, canonArg, canonRef, string(cairnJSON(legacy)), now)
	return err
}

func cairnMapKey(entity, oldID string) string { return entity + "\x00" + oldID }

func cairnAssetInsert(ctx context.Context, tx *sql.Tx, taskID int64, a CairnImportAsset, now time.Time) (int64, bool, error) {
	created := cairnTimeOrNow(a.CreatedAt, now)
	spec := CairnAssetSpec{
		Type: a.Type, Domain: a.Domain, RootDomain: a.RootDomain, IP: a.IP, URL: a.URL,
		Method: a.Method, ServiceType: a.ServiceType, ServiceName: a.ServiceName,
		AppName: a.AppName, Port: a.Port,
	}
	if spec.Type == "" {
		mapped, err := MapCairnAsset(a.Kind, a.Value)
		if err != nil {
			return 0, false, err
		}
		spec = mapped
	}
	taskIDs := fmt.Sprintf("{%d}", taskID)
	var id int64
	inserted := false
	insert := func(query string, args ...any) error {
		err := tx.QueryRowContext(ctx, query, args...).Scan(&id)
		if err == nil {
			inserted = true
			return nil
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	selectRow := func(query string, args ...any) error {
		return tx.QueryRowContext(ctx, query, args...).Scan(&id)
	}
	switch spec.Type {
	case "root_domain":
		if err := insert(`INSERT INTO assets(type, domain, root_domain, task_ids, company_source, created_at, updated_at, last_seen)
VALUES ('root_domain',$1,$1,$2::bigint[],'scope',$3,$3,$3) ON CONFLICT DO NOTHING RETURNING id`, spec.Domain, taskIDs, created); err != nil {
			return 0, false, err
		}
		if !inserted {
			if err := selectRow(`SELECT id FROM assets WHERE type='root_domain' AND domain=$1`, spec.Domain); err != nil {
				return 0, false, err
			}
		}
	case "subdomain":
		if err := insert(`INSERT INTO assets(type, domain, root_domain, task_ids, company_source, created_at, updated_at, last_seen)
VALUES ('subdomain',$1,$2,$3::bigint[],'scope',$4,$4,$4) ON CONFLICT DO NOTHING RETURNING id`, spec.Domain, spec.RootDomain, taskIDs, created); err != nil {
			return 0, false, err
		}
		if !inserted {
			if err := selectRow(`SELECT id FROM assets WHERE type='subdomain' AND domain=$1 AND COALESCE(record_type,'')='' LIMIT 1`, spec.Domain); err != nil {
				return 0, false, err
			}
		}
	case "ip":
		if net.ParseIP(spec.IP) == nil {
			return 0, false, fmt.Errorf("invalid ip %q", spec.IP)
		}
		cseg := calcCSegment(spec.IP)
		var csegArg any
		if cseg != "" {
			csegArg = cseg
		}
		if err := insert(`INSERT INTO assets(type, ip, c_segment, task_ids, company_source, created_at, updated_at, last_seen)
VALUES ('ip',$1,$2::cidr,$3::bigint[],'scope',$4,$4,$4) ON CONFLICT DO NOTHING RETURNING id`, spec.IP, csegArg, taskIDs, created); err != nil {
			return 0, false, err
		}
		if !inserted {
			if err := selectRow(`SELECT id FROM assets WHERE type='ip' AND ip=$1`, spec.IP); err != nil {
				return 0, false, err
			}
		}
	case "app":
		name := strings.TrimSpace(spec.AppName)
		if name == "" {
			return 0, false, errors.New("app name is required")
		}
		if err := insert(`INSERT INTO assets(type, app_name, task_ids, company_source, created_at, updated_at, last_seen)
VALUES ('app',$1,$2::bigint[],'scope',$3,$3,$3) ON CONFLICT DO NOTHING RETURNING id`, name, taskIDs, created); err != nil {
			return 0, false, err
		}
		if !inserted {
			if err := selectRow(`SELECT id FROM assets WHERE type='app' AND bundle_id IS NULL AND app_name=$1`, name); err != nil {
				return 0, false, err
			}
		}
	case "service":
		if spec.ServiceType == "http" {
			if spec.URL == "" {
				return 0, false, errors.New("http service has empty url")
			}
			url := normalizeURL(spec.URL)
			domain, port, svcName := parseURL(url)
			if spec.Domain == "" {
				spec.Domain = domain
			}
			if spec.Port == 0 {
				spec.Port = port
			}
			if spec.ServiceName == "" {
				spec.ServiceName = svcName
			}
			root := spec.RootDomain
			if root == "" {
				root, _ = RootDomain(spec.Domain)
			}
			var portArg any
			if spec.Port > 0 {
				portArg = spec.Port
			}
			if err := insert(`INSERT INTO assets(type, url, service_type, service_name, domain, port, root_domain, task_ids, company_source, created_at, updated_at, last_seen)
VALUES ('service',$1,'http',$2,$3,$4,$5,$6::bigint[],'scope',$7,$7,$7) ON CONFLICT DO NOTHING RETURNING id`,
				url, spec.ServiceName, spec.Domain, portArg, root, taskIDs, created); err != nil {
				return 0, false, err
			}
			if !inserted {
				if err := selectRow(`SELECT id FROM assets WHERE type='service' AND service_type='http' AND url=$1`, url); err != nil {
					return 0, false, err
				}
			}
			break
		}
		if spec.Domain == "" && spec.IP == "" {
			return 0, false, errors.New("service has neither domain nor ip")
		}
		if spec.ServiceName == "" {
			spec.ServiceName = "unknown"
		}
		root := spec.RootDomain
		if root == "" && spec.Domain != "" {
			root, _ = RootDomain(spec.Domain)
		}
		var portArg any
		if spec.Port > 0 {
			portArg = spec.Port
		}
		if err := insert(`INSERT INTO assets(type, service_type, service_name, domain, ip, port, root_domain, task_ids, company_source, created_at, updated_at, last_seen)
VALUES ('service','other',$1,$2,$3,$4,$5,$6::bigint[],'scope',$7,$7,$7) ON CONFLICT DO NOTHING RETURNING id`,
			strings.ToLower(strings.TrimSpace(spec.ServiceName)), nullableString(spec.Domain), nullableString(spec.IP), portArg, nullableString(root), taskIDs, created); err != nil {
			return 0, false, err
		}
		if !inserted {
			if err := selectRow(`SELECT id FROM assets WHERE type='service' AND service_type='other'
AND COALESCE(domain,'')=$1 AND COALESCE(ip,'')=$2 AND COALESCE(port,0)=$3 AND service_name=$4 LIMIT 1`,
				spec.Domain, spec.IP, spec.Port, strings.ToLower(strings.TrimSpace(spec.ServiceName))); err != nil {
				return 0, false, err
			}
		}
	case "endpoint":
		if spec.URL == "" {
			return 0, false, errors.New("endpoint has empty url")
		}
		url := normalizeURL(spec.URL)
		method := strings.ToUpper(strings.TrimSpace(spec.Method))
		if method == "" {
			method = "GET"
		}
		domain, port, _ := parseURL(url)
		root := spec.RootDomain
		if root == "" && domain != "" {
			root, _ = RootDomain(domain)
		}
		var portArg any
		if port > 0 {
			portArg = port
		}
		if err := insert(`INSERT INTO assets(type, url, method, domain, port, root_domain, task_ids, company_source, created_at, updated_at, last_seen)
VALUES ('endpoint',$1,$2,$3,$4,$5,$6::bigint[],'scope',$7,$7,$7) ON CONFLICT DO NOTHING RETURNING id`,
			url, method, nullableString(domain), portArg, nullableString(root), taskIDs, created); err != nil {
			return 0, false, err
		}
		if !inserted {
			if err := selectRow(`SELECT id FROM assets WHERE type='endpoint' AND url=$1 AND method=$2`, url, method); err != nil {
				return 0, false, err
			}
		}
	default:
		return 0, false, fmt.Errorf("unsupported mapped asset type %q", spec.Type)
	}
	if !inserted {
		// An existing global asset is shared across tasks; make sure this task
		// still sees it without changing its historical timestamps.
		if _, err := tx.ExecContext(ctx, `UPDATE assets SET task_ids = (SELECT ARRAY(SELECT DISTINCT unnest(task_ids || $2::bigint[])))
WHERE id=$1 AND NOT (task_ids @> $2::bigint[])`, id, taskIDs); err != nil {
			return 0, false, err
		}
	}
	return id, inserted, nil
}

func nullableString(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// ImportCairnProject writes one legacy project atomically. Everything in the
// project (task, nodes, edges, assets, findings, receipts, id map, evidence
// records) shares one transaction, so a failure never leaves a half-imported
// project and a retry can run as-is.
func (d *DB) ImportCairnProject(ctx context.Context, p *CairnImportProject) (*CairnImportProjectResult, error) {
	if p == nil || strings.TrimSpace(p.ProjectID) == "" {
		return nil, errors.New("cairn import requires a project id")
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, cairnImportLockKey); err != nil {
		return nil, err
	}
	var existingTask sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT new_task_id FROM cairn_id_map WHERE entity='project' AND old_project_id=$1 AND old_id=$1`, p.ProjectID).Scan(&existingTask)
	if err == nil {
		res := &CairnImportProjectResult{Reused: true, TaskID: existingTask.Int64, Written: map[string]int{}, Skipped: map[string]int{}}
		if !existingTask.Valid || existingTask.Int64 == 0 {
			res.warn("project %s is already mapped but its task no longer exists; re-import skipped", p.ProjectID)
		}
		return res, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	now := time.Now().UTC()
	created := cairnTimeOrNow(p.CreatedAt, now)
	status, paused, pauseReason := cairnTaskStatus(p.Status)
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "Cairn " + p.ProjectID
	}
	origin := strings.TrimSpace(p.Origin)
	if origin == "" {
		origin = title
	}
	goal := strings.TrimSpace(p.Goal)
	if goal == "" {
		goal = title
	}

	var expID int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO explorations(description, goal, created_at, updated_at) VALUES ($1,$2,$3,$3) RETURNING id`, origin, goal, created).Scan(&expID); err != nil {
		return nil, fmt.Errorf("create exploration: %w", err)
	}
	originPayload, _ := json.Marshal(map[string]any{
		"summary":                 "任务起点：" + origin + "；目标：" + goal,
		"description":             origin,
		"goal":                    goal,
		"legacy_cairn_project_id": p.ProjectID,
	})
	var originNode int64
	if err := tx.QueryRowContext(ctx, `
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin, created_at, updated_at)
VALUES ($1,'fact',$2,0,'origin','cairn',$3,$3) RETURNING id`, expID, string(originPayload), created).Scan(&originNode); err != nil {
		return nil, fmt.Errorf("create origin fact: %w", err)
	}

	var completedAt any
	if status == "done" {
		t := now
		if p.CompletedAt != nil && !p.CompletedAt.IsZero() {
			t = p.CompletedAt.UTC()
		}
		completedAt = t
	}
	remark := "Imported from Cairn project " + p.ProjectID
	var taskID int64
	if err := tx.QueryRowContext(ctx, `
INSERT INTO tasks(name, remark, description, goal, exploration_id, status, paused, pause_reason, created_at, updated_at, completed_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$9,$10) RETURNING id`,
		title, remark, origin, goal, expID, status, paused, pauseReason, created, completedAt).Scan(&taskID); err != nil {
		return nil, fmt.Errorf("create task: %w", err)
	}

	res := &CairnImportProjectResult{TaskID: taskID, Written: map[string]int{}, Skipped: map[string]int{}}
	res.add("projects", 1)
	res.add("tasks", 1)
	if err := upsertCairnIDMap(ctx, tx, "project", p.ProjectID, p.ProjectID, taskID, "tasks", taskID, "", p.Legacy, now); err != nil {
		return nil, err
	}

	nodes := map[string]int64{}
	assets := map[string]int64{}
	// Seed the legacy "origin" id to the task's origin node even when the legacy
	// snapshot predates the origin/goal fact convention.
	nodes[cairnMapKey("fact", "origin")] = originNode

	// --- facts / goals -------------------------------------------------
	for _, f := range p.Facts {
		if strings.TrimSpace(f.ID) == "" {
			res.skip("facts", 1)
			res.warn("project %s: fact with empty id skipped", p.ProjectID)
			continue
		}
		fCreated := cairnTimeOrNow(f.CreatedAt, created)
		if f.ID == "origin" {
			// The seeded origin node already represents this fact.
			nodes[cairnMapKey("fact", f.ID)] = originNode
			res.add("facts", 1)
			if err := upsertCairnIDMap(ctx, tx, "fact", p.ProjectID, f.ID, taskID, "exploration_nodes", originNode, "", cairnLegacyWithNode(f.Legacy, originNode), now); err != nil {
				return nil, err
			}
			continue
		}
		var payload []byte
		kind := KindFact
		state := "confirmed"
		if f.ID == "goal" {
			kind = KindGoal
			state = "open"
			payload, _ = json.Marshal(map[string]any{"text": f.Description, "legacy_cairn_id": "goal"})
		} else {
			payload, _ = json.Marshal(map[string]any{"summary": f.Description, "legacy_cairn_id": f.ID})
		}
		nodeID, err := insertCairnNode(ctx, tx, expID, cairnNode{
			Kind: kind, State: state, Origin: "cairn", Priority: 0, Payload: payload,
			CreatedAt: fCreated, UpdatedAt: fCreated,
		})
		if err != nil {
			return nil, fmt.Errorf("fact %s: %w", f.ID, err)
		}
		nodes[cairnMapKey("fact", f.ID)] = nodeID
		res.add("facts", 1)
		res.add("nodes", 1)
		if err := upsertCairnIDMap(ctx, tx, "fact", p.ProjectID, f.ID, taskID, "exploration_nodes", nodeID, "", cairnLegacyWithNode(f.Legacy, nodeID), now); err != nil {
			return nil, err
		}
	}

	// --- intents -------------------------------------------------------
	for _, it := range p.Intents {
		if strings.TrimSpace(it.ID) == "" {
			res.skip("intents", 1)
			res.warn("project %s: intent with empty id skipped", p.ProjectID)
			continue
		}
		createdAt := cairnTimeOrNow(it.CreatedAt, created)
		updatedAt := createdAt
		state := "open"
		var completed *time.Time
		if it.ConcludedAt != nil && !it.ConcludedAt.IsZero() {
			state = "done"
			t := it.ConcludedAt.UTC()
			completed = &t
			updatedAt = t
		}
		payload, _ := json.Marshal(map[string]any{
			"summary": it.Description, "legacy_cairn_id": it.ID,
			"creator": it.Creator, "worker": it.Worker, "to_fact_id": it.ToFactID,
		})
		nodeID, err := insertCairnNode(ctx, tx, expID, cairnNode{
			Kind: KindIntent, State: state, Origin: "cairn", Priority: 0, Payload: payload,
			CreatedAt: createdAt, UpdatedAt: updatedAt, Completed: completed,
		})
		if err != nil {
			return nil, fmt.Errorf("intent %s: %w", it.ID, err)
		}
		nodes[cairnMapKey("intent", it.ID)] = nodeID
		res.add("intents", 1)
		res.add("nodes", 1)
		if err := upsertCairnIDMap(ctx, tx, "intent", p.ProjectID, it.ID, taskID, "exploration_nodes", nodeID, "", cairnLegacyWithNode(it.Legacy, nodeID), now); err != nil {
			return nil, err
		}
	}

	// --- hints ---------------------------------------------------------
	for _, h := range p.Hints {
		if strings.TrimSpace(h.ID) == "" {
			res.skip("hints", 1)
			res.warn("project %s: hint with empty id skipped", p.ProjectID)
			continue
		}
		createdAt := cairnTimeOrNow(h.CreatedAt, created)
		payload, _ := json.Marshal(map[string]any{"text": h.Content, "legacy_cairn_id": h.ID, "creator": h.Creator})
		origin := strings.TrimSpace(h.Creator)
		if origin == "" {
			origin = "cairn"
		}
		nodeID, err := insertCairnNode(ctx, tx, expID, cairnNode{
			Kind: KindHint, State: "active", Origin: origin, Priority: 0, Payload: payload,
			CreatedAt: createdAt, UpdatedAt: createdAt,
		})
		if err != nil {
			return nil, fmt.Errorf("hint %s: %w", h.ID, err)
		}
		nodes[cairnMapKey("hint", h.ID)] = nodeID
		res.add("hints", 1)
		res.add("nodes", 1)
		if err := upsertCairnIDMap(ctx, tx, "hint", p.ProjectID, h.ID, taskID, "exploration_nodes", nodeID, "", cairnLegacyWithNode(h.Legacy, nodeID), now); err != nil {
			return nil, err
		}
	}

	// --- finding nodes -------------------------------------------------
	for _, f := range p.Findings {
		if strings.TrimSpace(f.ID) == "" {
			res.skip("findings", 1)
			res.warn("project %s: finding with empty id skipped", p.ProjectID)
			continue
		}
		createdAt := cairnTimeOrNow(f.CreatedAt, created)
		updatedAt := cairnTimeOrNow(f.UpdatedAt, createdAt)
		state := "confirmed"
		switch f.Status {
		case FindingFalsePositive, FindingIgnored, FindingDuplicate:
			state = "dismissed"
		}
		payload, _ := json.Marshal(map[string]any{
			"vulnclass": "", "name": f.Title, "severity": f.Severity,
			"summary": f.Description, "legacy_cairn_id": f.ID,
			"evidence": map[string]any{"by": "cairn", "poc": f.EvidenceRef},
		})
		nodeID, err := insertCairnNode(ctx, tx, expID, cairnNode{
			Kind: KindFinding, State: state, Origin: "cairn", Priority: 9, Payload: payload,
			CreatedAt: createdAt, UpdatedAt: updatedAt,
		})
		if err != nil {
			return nil, fmt.Errorf("finding %s: %w", f.ID, err)
		}
		nodes[cairnMapKey("finding", f.ID)] = nodeID
		res.add("nodes", 1)
	}

	// --- assets --------------------------------------------------------
	for _, a := range p.Assets {
		if strings.TrimSpace(a.ID) == "" {
			res.skip("assets", 1)
			res.warn("project %s: asset with empty id skipped", p.ProjectID)
			continue
		}
		id, inserted, err := cairnAssetInsert(ctx, tx, taskID, a, now)
		if err != nil {
			res.skip("assets", 1)
			res.warn("project %s asset %s (%s %q): %v", p.ProjectID, a.ID, a.Kind, a.Value, err)
			continue
		}
		assets[cairnMapKey("asset", a.ID)] = id
		res.add("assets", 1)
		if inserted {
			res.add("assets_created", 1)
		} else {
			res.add("assets_reused", 1)
		}
		if err := upsertCairnIDMap(ctx, tx, "asset", p.ProjectID, a.ID, taskID, "assets", id, "", a.Legacy, now); err != nil {
			return nil, err
		}
	}

	// --- edges ---------------------------------------------------------
	for _, src := range p.IntentSources {
		factNode := nodes[cairnMapKey("fact", src.FactID)]
		intentNode := nodes[cairnMapKey("intent", src.IntentID)]
		if factNode == 0 || intentNode == 0 {
			res.skip("intent_sources", 1)
			res.warn("project %s: intent_source %s -> %s has no mapped endpoint", p.ProjectID, src.FactID, src.IntentID)
			continue
		}
		ok, err := insertCairnEdge(ctx, tx, expID, factNode, intentNode, RelDerivedFrom)
		if err != nil {
			return nil, err
		}
		if ok {
			res.add("edges", 1)
		}
		res.add("intent_sources", 1)
	}
	for _, it := range p.Intents {
		if it.ToFactID == "" {
			continue
		}
		intentNode := nodes[cairnMapKey("intent", it.ID)]
		factNode := nodes[cairnMapKey("fact", it.ToFactID)]
		if intentNode == 0 || factNode == 0 {
			res.skip("intent_yields", 1)
			res.warn("project %s: intent %s yields unmapped fact %s", p.ProjectID, it.ID, it.ToFactID)
			continue
		}
		ok, err := insertCairnEdge(ctx, tx, expID, intentNode, factNode, RelYields)
		if err != nil {
			return nil, err
		}
		if ok {
			res.add("edges", 1)
		}
	}
	for _, f := range p.Findings {
		node := nodes[cairnMapKey("finding", f.ID)]
		if node == 0 {
			continue
		}
		if f.SourceFact != "" {
			factNode := nodes[cairnMapKey("fact", f.SourceFact)]
			if factNode != 0 {
				ok, err := insertCairnEdge(ctx, tx, expID, factNode, node, RelDerivedFrom)
				if err != nil {
					return nil, err
				}
				if ok {
					res.add("edges", 1)
				}
			} else {
				res.skip("finding_edges", 1)
				res.warn("project %s: finding %s source fact %s is not mapped", p.ProjectID, f.ID, f.SourceFact)
			}
		}
		if f.RetestOf != "" {
			oldNode := nodes[cairnMapKey("finding", f.RetestOf)]
			if oldNode != 0 {
				ok, err := insertCairnEdge(ctx, tx, expID, oldNode, node, RelDerivedFrom)
				if err != nil {
					return nil, err
				}
				if ok {
					res.add("edges", 1)
				}
			} else {
				res.skip("finding_edges", 1)
				res.warn("project %s: finding %s retest_of %s is not mapped", p.ProjectID, f.ID, f.RetestOf)
			}
		}
	}

	// --- anchors from legacy asset links -------------------------------
	findingAssets := map[string][]int64{}
	addFindingAsset := func(findingID string, assetID int64) {
		for _, x := range findingAssets[findingID] {
			if x == assetID {
				return
			}
		}
		findingAssets[findingID] = append(findingAssets[findingID], assetID)
	}
	for _, l := range p.AssetLinks {
		assetID := assets[cairnMapKey("asset", l.AssetID)]
		if assetID == 0 {
			res.skip("asset_links", 1)
			res.warn("project %s: asset link references unmapped asset %s", p.ProjectID, l.AssetID)
			continue
		}
		var nodeID int64
		switch l.RefKind {
		case "fact":
			nodeID = nodes[cairnMapKey("fact", l.RefID)]
		case "intent":
			nodeID = nodes[cairnMapKey("intent", l.RefID)]
		case "hint":
			nodeID = nodes[cairnMapKey("hint", l.RefID)]
		case "finding":
			nodeID = nodes[cairnMapKey("finding", l.RefID)]
			if nodeID != 0 {
				addFindingAsset(l.RefID, assetID)
			}
		}
		if nodeID == 0 {
			res.skip("asset_links", 1)
			res.warn("project %s: asset link references unmapped %s %s", p.ProjectID, l.RefKind, l.RefID)
			continue
		}
		ok, err := insertCairnAnchor(ctx, tx, nodeID, assetID)
		if err != nil {
			return nil, err
		}
		if ok {
			res.add("anchors", 1)
		}
		res.add("asset_links", 1)
	}
	// Legacy assets carry fact_id as an implicit anchor.
	for _, a := range p.Assets {
		assetID := assets[cairnMapKey("asset", a.ID)]
		if assetID == 0 || a.FactID == "" {
			continue
		}
		factNode := nodes[cairnMapKey("fact", a.FactID)]
		if factNode == 0 {
			continue
		}
		ok, err := insertCairnAnchor(ctx, tx, factNode, assetID)
		if err != nil {
			return nil, err
		}
		if ok {
			res.add("anchors", 1)
		}
	}
	// Legacy finding.asset_id anchors the finding node and feeds asset_ids.
	for _, f := range p.Findings {
		nodeID := nodes[cairnMapKey("finding", f.ID)]
		if nodeID == 0 || f.AssetID == "" {
			continue
		}
		assetID := assets[cairnMapKey("asset", f.AssetID)]
		if assetID == 0 {
			continue
		}
		addFindingAsset(f.ID, assetID)
		ok, err := insertCairnAnchor(ctx, tx, nodeID, assetID)
		if err != nil {
			return nil, err
		}
		if ok {
			res.add("anchors", 1)
		}
	}

	// --- standalone findings -------------------------------------------
	for _, f := range p.Findings {
		nodeID := nodes[cairnMapKey("finding", f.ID)]
		if nodeID == 0 {
			continue
		}
		status := f.Status
		if !ValidFindingStatus(status) {
			res.warn("project %s finding %s: unsupported status %q mapped to pending", p.ProjectID, f.ID, f.Status)
			status = FindingPending
		}
		assetIDs := findingAssets[f.ID]
		assetJSON, _ := json.Marshal(assetIDs)
		ref := "cairn:" + p.ProjectID + "/" + f.ID
		dedup := FindingCandidateKey(FindingSourceImport, ref, "", f.Title, nil)
		var findingID int64
		err := tx.QueryRowContext(ctx, `
INSERT INTO findings(task_id, node_id, vulnclass, name, severity, summary, evidence, worker, asset_ids, status, source, source_ref, dedup_key, created_at)
VALUES ($1,$2,'',$3,$4,$5,$6,'cairn',$7::jsonb,$8,$9,$10,$11,$12) RETURNING id`,
			taskID, nodeID, f.Title, f.Severity, f.Description, f.EvidenceText, string(assetJSON), status, FindingSourceImport, ref, dedup, cairnTimeOrNow(f.CreatedAt, created)).Scan(&findingID)
		if err != nil {
			return nil, fmt.Errorf("finding %s: %w", f.ID, err)
		}
		res.add("findings", 1)
		if err := upsertCairnIDMap(ctx, tx, "finding", p.ProjectID, f.ID, taskID, "findings", findingID, "", cairnLegacyWithNode(f.Legacy, nodeID), now); err != nil {
			return nil, err
		}
		// Evidence audit rows travel with the project transaction.
		if f.EvidenceRef != "" && f.EvidenceStatus != "" && f.EvidenceStatus != "none" {
			status := f.EvidenceStatus
			if status != "ok" && status != "missing" && status != "unverified" {
				status = "unverified"
			}
			if err := insertCairnEvidenceTx(ctx, tx, CairnEvidenceRecord{
				Entity: "finding", OldProjectID: p.ProjectID, OldID: f.ID, Ref: f.EvidenceRef,
				ResolvedSource: f.EvidenceSourcePath, SHA256: f.EvidenceSHA256, SizeBytes: f.EvidenceSize,
				StoredPath: f.EvidenceStoredPath, Status: status, Detail: f.EvidenceDetail,
			}); err != nil {
				return nil, err
			}
			res.add("evidence", 1)
		}
	}

	// --- receipts ------------------------------------------------------
	for _, r := range p.Receipts {
		if strings.TrimSpace(r.ID) == "" {
			res.skip("receipts", 1)
			res.warn("project %s: receipt with empty id skipped", p.ProjectID)
			continue
		}
		state, isError := cairnReceiptState(r.Status)
		args, _ := json.Marshal(map[string]any{
			"legacy_project_id": p.ProjectID,
			"legacy_receipt_id": r.ID,
			"legacy_kind":       r.Kind,
			"legacy_status":     r.Status,
			"legacy_intent_id":  r.IntentID,
			"detail":            r.Detail,
		})
		var id int64
		err := tx.QueryRowContext(ctx, `
INSERT INTO integration_runs(kind, tool, token_id, token_name, agent_key, run_id, task_id, state, args, result, result_is_error, error, created_at, updated_at)
VALUES ('cairn_receipt',$1,0,'','cairn',$2,$3,$4,$5::jsonb,$6,$7,$8,$9,$10) RETURNING id`,
			r.Kind, r.ID, taskID, state, string(args), r.Result, isError, r.Error,
			cairnTimeOrNow(r.CreatedAt, created), cairnTimeOrNow(r.UpdatedAt, created)).Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("receipt %s: %w", r.ID, err)
		}
		res.add("receipts", 1)
		if err := upsertCairnIDMap(ctx, tx, "receipt", p.ProjectID, r.ID, taskID, "integration_runs", id, "", r.Legacy, now); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return res, nil
}

// CairnIDMapRow is one row of the legacy-id mapping table.
type CairnIDMapRow struct {
	Entity         string          `json:"entity"`
	OldProjectID   string          `json:"old_project_id"`
	OldID          string          `json:"old_id"`
	NewTaskID      int64           `json:"new_task_id,omitempty"`
	CanonicalTable string          `json:"canonical_table"`
	CanonicalID    int64           `json:"canonical_id,omitempty"`
	CanonicalRef   string          `json:"canonical_ref,omitempty"`
	Legacy         json.RawMessage `json:"legacy,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// CairnIDMap loads one mapping. A missing row returns (nil, nil).
func (d *DB) CairnIDMap(ctx context.Context, entity, oldProjectID, oldID string) (*CairnIDMapRow, error) {
	var r CairnIDMapRow
	var taskID, canonID sql.NullInt64
	var legacy []byte
	err := d.QueryRowContext(ctx, `
SELECT entity, old_project_id, old_id, new_task_id, canonical_table, canonical_id, canonical_ref, legacy, created_at, updated_at
FROM cairn_id_map WHERE entity=$1 AND old_project_id=$2 AND old_id=$3`, entity, oldProjectID, oldID).
		Scan(&r.Entity, &r.OldProjectID, &r.OldID, &taskID, &r.CanonicalTable, &canonID, &r.CanonicalRef, &legacy, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if taskID.Valid {
		r.NewTaskID = taskID.Int64
	}
	if canonID.Valid {
		r.CanonicalID = canonID.Int64
	}
	if len(legacy) > 0 {
		r.Legacy = json.RawMessage(legacy)
	}
	return &r, nil
}

// SaveCairnIDMap upserts one mapping.
func (d *DB) SaveCairnIDMap(ctx context.Context, r CairnIDMapRow) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := upsertCairnIDMap(ctx, tx, r.Entity, r.OldProjectID, r.OldID, r.NewTaskID, r.CanonicalTable, r.CanonicalID, r.CanonicalRef, r.Legacy, time.Now().UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// CairnEvidenceRecord is one imported legacy evidence reference.
type CairnEvidenceRecord struct {
	Entity         string
	OldProjectID   string
	OldID          string
	Ref            string
	ResolvedSource string
	SHA256         string
	SizeBytes      int64
	StoredPath     string
	Status         string
	Detail         string
}

func insertCairnEvidenceTx(ctx context.Context, tx *sql.Tx, e CairnEvidenceRecord) error {
	status := e.Status
	switch status {
	case "ok", "missing", "unverified":
	default:
		status = "unverified"
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO cairn_evidence(entity, old_project_id, old_id, ref, resolved_source, sha256, size_bytes, stored_path, status, detail, checked_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,now())
ON CONFLICT (entity, old_project_id, old_id, ref) DO UPDATE SET
    resolved_source = EXCLUDED.resolved_source,
    sha256 = EXCLUDED.sha256,
    size_bytes = EXCLUDED.size_bytes,
    stored_path = EXCLUDED.stored_path,
    status = EXCLUDED.status,
    detail = EXCLUDED.detail,
    checked_at = now()`,
		e.Entity, e.OldProjectID, e.OldID, e.Ref, e.ResolvedSource, e.SHA256, e.SizeBytes, e.StoredPath, status, e.Detail)
	return err
}

// RecordCairnEvidence upserts one evidence record outside a project transaction
// (used for Strix run artifacts).
func (d *DB) RecordCairnEvidence(ctx context.Context, e CairnEvidenceRecord) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := insertCairnEvidenceTx(ctx, tx, e); err != nil {
		return err
	}
	return tx.Commit()
}

// CairnImportRun is one importer execution record.
type CairnImportRun struct {
	ID         int64           `json:"id"`
	Mode       string          `json:"mode"`
	Status     string          `json:"status"`
	SourceKind string          `json:"source_kind"`
	SourceRef  string          `json:"source_ref"`
	SourceHash string          `json:"source_hash"`
	Options    json.RawMessage `json:"options,omitempty"`
	Counts     json.RawMessage `json:"counts,omitempty"`
	Error      string          `json:"error,omitempty"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
}

// CreateCairnImportRun stores a running importer execution.
func (d *DB) CreateCairnImportRun(ctx context.Context, r CairnImportRun) (int64, error) {
	mode := r.Mode
	if mode == "" {
		mode = "apply"
	}
	if mode != "apply" && mode != "dry_run" {
		return 0, fmt.Errorf("invalid cairn import mode %q", mode)
	}
	if len(r.Options) == 0 {
		r.Options = json.RawMessage(`{}`)
	}
	var id int64
	err := d.QueryRowContext(ctx, `
INSERT INTO cairn_import_runs(mode, status, source_kind, source_ref, source_hash, options)
VALUES ($1,'running',$2,$3,$4,$5::jsonb) RETURNING id`,
		mode, r.SourceKind, r.SourceRef, r.SourceHash, string(r.Options)).Scan(&id)
	return id, err
}

// FinishCairnImportRun records the terminal status/counts of one execution.
func (d *DB) FinishCairnImportRun(ctx context.Context, id int64, status string, counts json.RawMessage, errMsg string) error {
	switch status {
	case "succeeded", "failed":
	default:
		return fmt.Errorf("invalid cairn import status %q", status)
	}
	if len(counts) == 0 {
		counts = json.RawMessage(`{}`)
	}
	_, err := d.ExecContext(ctx, `
UPDATE cairn_import_runs SET status=$2, counts=$3::jsonb, error=$4, finished_at=now() WHERE id=$1`,
		id, status, string(counts), errMsg)
	return err
}

// StrixRunUsageRecorded reports whether this task already has the Strix run's
// usage row. ImportStrixArtifacts uses it to keep repeated pulls/idempotent
// imports from double-counting the same run's cost.
func (d *DB) StrixRunUsageRecorded(ctx context.Context, taskID int64, runID string) (bool, error) {
	var ok bool
	err := d.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM llm_usage WHERE engine='strix' AND task_id=$1 AND run_id=$2)`,
		strconv.FormatInt(taskID, 10), runID).Scan(&ok)
	return ok, err
}

// LatestCairnImportRun returns the newest importer execution for one mode.
// Retirement verification requires the latest apply run to be successful and
// its source hash to match the snapshot being verified.
func (d *DB) LatestCairnImportRun(ctx context.Context, mode string) (*CairnImportRun, error) {
	if mode != "apply" && mode != "dry_run" {
		return nil, fmt.Errorf("invalid cairn import mode %q", mode)
	}
	var r CairnImportRun
	var options, counts []byte
	var finished sql.NullTime
	err := d.QueryRowContext(ctx, `
SELECT id, mode, status, source_kind, source_ref, source_hash, options, counts, error, started_at, finished_at
FROM cairn_import_runs WHERE mode=$1 ORDER BY id DESC LIMIT 1`, mode).
		Scan(&r.ID, &r.Mode, &r.Status, &r.SourceKind, &r.SourceRef, &r.SourceHash,
			&options, &counts, &r.Error, &r.StartedAt, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(options) > 0 {
		r.Options = json.RawMessage(options)
	}
	if len(counts) > 0 {
		r.Counts = json.RawMessage(counts)
	}
	if finished.Valid {
		t := finished.Time
		r.FinishedAt = &t
	}
	return &r, nil
}

// CairnImportRunsRunning counts importer executions that never reached a
// terminal state. Retirement must not proceed while an import is in flight.
func (d *DB) CairnImportRunsRunning(ctx context.Context) (int, error) {
	var n int
	err := d.QueryRowContext(ctx, `SELECT count(*) FROM cairn_import_runs WHERE status='running'`).Scan(&n)
	return n, err
}

// CairnTaskAlive reports whether an imported task still exists and is not
// soft-deleted.
func (d *DB) CairnTaskAlive(ctx context.Context, taskID int64) (bool, error) {
	var ok bool
	err := d.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1 AND deleted_at IS NULL)`, taskID).Scan(&ok)
	return ok, err
}

// CairnEvidenceEntry is one legacy evidence/artifact audit row.
type CairnEvidenceEntry struct {
	Entity         string    `json:"entity"`
	OldProjectID   string    `json:"old_project_id"`
	OldID          string    `json:"old_id"`
	Ref            string    `json:"ref"`
	ResolvedSource string    `json:"resolved_source,omitempty"`
	SHA256         string    `json:"sha256,omitempty"`
	SizeBytes      int64     `json:"size_bytes"`
	StoredPath     string    `json:"stored_path,omitempty"`
	Status         string    `json:"status"`
	Detail         string    `json:"detail,omitempty"`
	CheckedAt      time.Time `json:"checked_at"`
}

// ListCairnEvidence returns every imported evidence/artifact record.
func (d *DB) ListCairnEvidence(ctx context.Context) ([]CairnEvidenceEntry, error) {
	rows, err := d.QueryContext(ctx, `
SELECT entity, old_project_id, old_id, ref, resolved_source, sha256, size_bytes, stored_path, status, detail, checked_at
FROM cairn_evidence ORDER BY entity, old_project_id, old_id, ref`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CairnEvidenceEntry{}
	for rows.Next() {
		var e CairnEvidenceEntry
		if err := rows.Scan(&e.Entity, &e.OldProjectID, &e.OldID, &e.Ref, &e.ResolvedSource,
			&e.SHA256, &e.SizeBytes, &e.StoredPath, &e.Status, &e.Detail, &e.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
