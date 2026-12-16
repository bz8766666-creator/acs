package db

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// SettingMCPServerEnabled gates the /mcp endpoint. Off by default: creating a
// task starts real testing against a target, so exposure is an explicit choice.
const SettingMCPServerEnabled = "mcp_server_enabled"

// SettingMCPServerAccess holds the /mcp source allowlist and trusted proxies as JSON.
const SettingMCPServerAccess = "mcp_server_access"

// API token scopes. A tool is callable only when the token carries its scope.
const (
	APIScopeRead        = "read"
	APIScopeTaskCreate  = "task:create"
	APIScopeTaskControl = "task:control"
)

// Token kinds. agent_run tokens are internal, short-lived, task-bound tokens
// issued by ARTEX itself; they are never creatable through the public admin API.
const (
	APITokenKindAPI      = "api"
	APITokenKindAgentRun = "agent_run"
)

const (
	// APITokenPrefix makes a leaked token recognisable to secret scanners.
	APITokenPrefix       = "artex_mcp_"
	MaxAPITokenNameRunes = 80
	MaxAPITokenCompanies = 50
	MaxAPITokenLimit     = 10000
	// mcpAuditKeep bounds the audit table; older rows are trimmed on insert.
	mcpAuditKeep = 20000
)

var (
	ErrAPITokenInvalid  = errors.New("invalid api token")
	ErrAPITokenNotFound = errors.New("api token not found")
)

// APIToken is a long-lived, revocable credential for external MCP clients.
// The plaintext is never stored and never serialised.
type APIToken struct {
	ID              int64      `json:"id"`
	Name            string     `json:"name"`
	Prefix          string     `json:"token_prefix"`
	Scopes          []string   `json:"scopes"`
	CompanyIDs      []int64    `json:"company_ids"`
	MaxActiveTasks  int        `json:"max_active_tasks"`
	MaxTasksPerHour int        `json:"max_tasks_per_hour"`
	ExpiresAt       *time.Time `json:"expires_at"`
	LastUsedAt      *time.Time `json:"last_used_at"`
	RevokedAt       *time.Time `json:"revoked_at"`
	CreatedAt       time.Time  `json:"created_at"`
	Kind            string     `json:"kind"`
	AgentKey        string     `json:"agent_key,omitempty"`
	TaskID          int64      `json:"task_id,omitempty"`
	RunID           string     `json:"run_id,omitempty"`
}

// IsAgentRun reports whether this is an internal run-scoped token.
func (t *APIToken) IsAgentRun() bool {
	return t != nil && t.Kind == APITokenKindAgentRun
}

// AllowsTask enforces the token's task binding. An unbound token may address
// any task allowed by its company scope; a task-scoped token only its own task.
func (t *APIToken) AllowsTask(taskID int64) bool {
	if t == nil {
		return false
	}
	return t.TaskID == 0 || t.TaskID == taskID
}

// Usable reports whether the token may authenticate at the given time.
func (t *APIToken) Usable(now time.Time) bool {
	return t != nil && t.RevokedAt == nil && (t.ExpiresAt == nil || now.Before(*t.ExpiresAt))
}

// HasScope reports whether the token carries scope.
func (t *APIToken) HasScope(scope string) bool {
	if t == nil {
		return false
	}
	for _, s := range t.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// APITokenInput is the caller-supplied part of a new token.
type APITokenInput struct {
	Name            string
	Scopes          []string
	CompanyIDs      []int64
	MaxActiveTasks  int
	MaxTasksPerHour int
	ExpiresAt       *time.Time
	Kind            string
	AgentKey        string
	TaskID          int64
	RunID           string
}

// NormalizeAPITokenInput validates and canonicalises a token definition.
func NormalizeAPITokenInput(in APITokenInput) (APITokenInput, error) {
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	if in.Name == "" {
		return in, fmt.Errorf("%w: 名称不能为空", ErrAPITokenInvalid)
	}
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	if in.Kind == "" {
		in.Kind = APITokenKindAPI
	}
	if in.Kind != APITokenKindAPI && in.Kind != APITokenKindAgentRun {
		return in, fmt.Errorf("%w: 未知的令牌类型 %q", ErrAPITokenInvalid, in.Kind)
	}
	in.AgentKey = strings.TrimSpace(in.AgentKey)
	in.RunID = strings.TrimSpace(in.RunID)
	if in.Kind == APITokenKindAgentRun {
		if in.AgentKey == "" {
			return in, fmt.Errorf("%w: agent_run 令牌必须绑定 agent_key", ErrAPITokenInvalid)
		}
		if in.TaskID <= 0 {
			return in, fmt.Errorf("%w: agent_run 令牌必须绑定 task_id", ErrAPITokenInvalid)
		}
		if in.Kind == APITokenKindAgentRun {
			for _, s := range in.Scopes {
				if strings.TrimSpace(s) == APIScopeTaskCreate {
					return in, fmt.Errorf("%w: agent_run 令牌不可携带 task:create 权限", ErrAPITokenInvalid)
				}
			}
		}
	} else {
		in.AgentKey = ""
		in.RunID = ""
		if in.TaskID < 0 {
			return in, fmt.Errorf("%w: task_id 无效", ErrAPITokenInvalid)
		}
	}
	if utf8.RuneCountInString(in.Name) > MaxAPITokenNameRunes {
		return in, fmt.Errorf("%w: 名称最多 %d 个字符", ErrAPITokenInvalid, MaxAPITokenNameRunes)
	}
	seen := map[string]bool{}
	scopes := make([]string, 0, len(in.Scopes))
	for _, s := range in.Scopes {
		s = strings.TrimSpace(s)
		if s != APIScopeRead && s != APIScopeTaskCreate && s != APIScopeTaskControl {
			return in, fmt.Errorf("%w: 未知的权限范围 %q", ErrAPITokenInvalid, s)
		}
		if !seen[s] {
			seen[s] = true
			scopes = append(scopes, s)
		}
	}
	if len(scopes) == 0 {
		return in, fmt.Errorf("%w: 至少选择一个权限范围", ErrAPITokenInvalid)
	}
	sort.Strings(scopes)
	in.Scopes = scopes
	seenCompany := map[int64]bool{}
	companies := make([]int64, 0, len(in.CompanyIDs))
	for _, id := range in.CompanyIDs {
		if id <= 0 {
			return in, fmt.Errorf("%w: 企业 id 无效", ErrAPITokenInvalid)
		}
		if !seenCompany[id] {
			seenCompany[id] = true
			companies = append(companies, id)
		}
	}
	if len(companies) > MaxAPITokenCompanies {
		return in, fmt.Errorf("%w: 最多限定 %d 个企业", ErrAPITokenInvalid, MaxAPITokenCompanies)
	}
	sort.Slice(companies, func(i, j int) bool { return companies[i] < companies[j] })
	in.CompanyIDs = companies
	if in.MaxActiveTasks < 0 || in.MaxActiveTasks > MaxAPITokenLimit ||
		in.MaxTasksPerHour < 0 || in.MaxTasksPerHour > MaxAPITokenLimit {
		return in, fmt.Errorf("%w: 限额必须在 0 到 %d 之间", ErrAPITokenInvalid, MaxAPITokenLimit)
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()) {
		return in, fmt.Errorf("%w: 过期时间必须晚于当前时间", ErrAPITokenInvalid)
	}
	return in, nil
}

// HashAPIToken returns the storage hash of a plaintext token.
func HashAPIToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// NewAPITokenPlaintext generates a fresh random token.
func NewAPITokenPlaintext() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return APITokenPrefix + hex.EncodeToString(buf), nil
}

const apiTokenCols = `id, name, token_prefix, scopes, company_ids, max_active_tasks,
       max_tasks_per_hour, expires_at, last_used_at, revoked_at, created_at,
       kind, agent_key, task_id, run_id`

func scanAPIToken(row interface{ Scan(...any) error }) (*APIToken, error) {
	var (
		t                         APIToken
		scopes, companies         []byte
		expires, lastUsed, revoke sql.NullTime
		taskID                    sql.NullInt64
	)
	if err := row.Scan(&t.ID, &t.Name, &t.Prefix, &scopes, &companies, &t.MaxActiveTasks,
		&t.MaxTasksPerHour, &expires, &lastUsed, &revoke, &t.CreatedAt,
		&t.Kind, &t.AgentKey, &taskID, &t.RunID); err != nil {
		return nil, err
	}
	if taskID.Valid {
		t.TaskID = taskID.Int64
	}
	if err := json.Unmarshal(scopes, &t.Scopes); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(companies, &t.CompanyIDs); err != nil {
		return nil, err
	}
	if t.Scopes == nil {
		t.Scopes = []string{}
	}
	if t.CompanyIDs == nil {
		t.CompanyIDs = []int64{}
	}
	for _, p := range []struct {
		src sql.NullTime
		dst **time.Time
	}{{expires, &t.ExpiresAt}, {lastUsed, &t.LastUsedAt}, {revoke, &t.RevokedAt}} {
		if p.src.Valid {
			v := p.src.Time
			*p.dst = &v
		}
	}
	return &t, nil
}

// CreateAPIToken stores a new token and returns it with its one-time plaintext.
func (d *DB) CreateAPIToken(in APITokenInput) (*APIToken, string, error) {
	in, err := NormalizeAPITokenInput(in)
	if err != nil {
		return nil, "", err
	}
	plaintext, err := NewAPITokenPlaintext()
	if err != nil {
		return nil, "", err
	}
	scopes, _ := json.Marshal(in.Scopes)
	companies, _ := json.Marshal(in.CompanyIDs)
	var expires any
	if in.ExpiresAt != nil {
		expires = *in.ExpiresAt
	}
	var taskID any
	if in.TaskID > 0 {
		taskID = in.TaskID
	}
	t, err := scanAPIToken(d.QueryRow(`
INSERT INTO api_tokens(name, token_hash, token_prefix, scopes, company_ids, max_active_tasks, max_tasks_per_hour, expires_at, kind, agent_key, task_id, run_id)
VALUES ($1,$2,$3,$4::jsonb,$5::jsonb,$6,$7,$8,$9,$10,$11,$12)
RETURNING `+apiTokenCols, in.Name, HashAPIToken(plaintext), plaintext[:len(APITokenPrefix)+6],
		string(scopes), string(companies), in.MaxActiveTasks, in.MaxTasksPerHour, expires, in.Kind, in.AgentKey, taskID, in.RunID))
	if err != nil {
		return nil, "", err
	}
	return t, plaintext, nil
}

// CreateAgentRunToken mints a short-lived, task-bound internal token. It is not
// exposed through the public admin API; runtimes (Claude CLI/Strix in later
// phases) call it from inside ARTEX. TTL is clamped to (0, 1h], defaulting to 15m.
func (d *DB) CreateAgentRunToken(agentKey string, taskID int64, runID string, scopes []string, ttl time.Duration) (*APIToken, string, error) {
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	if ttl > time.Hour {
		ttl = time.Hour
	}
	if len(scopes) == 0 {
		scopes = []string{APIScopeRead, APIScopeTaskControl}
	}
	expires := time.Now().Add(ttl)
	name := "agent-run:" + strings.TrimSpace(agentKey) + ":" + runID
	if len([]rune(name)) > MaxAPITokenNameRunes {
		name = string([]rune(name)[:MaxAPITokenNameRunes])
	}
	in := APITokenInput{
		Name: name, Scopes: scopes, Kind: APITokenKindAgentRun,
		AgentKey: agentKey, TaskID: taskID, RunID: runID, ExpiresAt: &expires,
	}
	return d.CreateAPIToken(in)
}

// ListAPITokens returns every token, newest first.
func (d *DB) ListAPITokens() ([]*APIToken, error) {
	rows, err := d.Query(`SELECT ` + apiTokenCols + ` FROM api_tokens ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*APIToken{}
	for rows.Next() {
		t, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// APITokenByHash looks a token up by the hash of its plaintext. It returns
// (nil, nil) when no such token exists; revocation and expiry are the caller's
// check so the reason can be reported.
func (d *DB) APITokenByHash(hash string) (*APIToken, error) {
	t, err := scanAPIToken(d.QueryRow(`SELECT `+apiTokenCols+` FROM api_tokens WHERE token_hash=$1`, hash))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// TouchAPIToken records use, at most once a minute per token.
func (d *DB) TouchAPIToken(id int64) error {
	_, err := d.Exec(`
UPDATE api_tokens SET last_used_at = now()
WHERE id=$1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`, id)
	return err
}

// RevokeAPIToken disables a token immediately. Revoking twice is a no-op.
func (d *DB) RevokeAPIToken(id int64) error {
	res, err := d.Exec(`UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, now()) WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAPITokenNotFound
	}
	return nil
}

// DeleteAPIToken removes a token. Its audit rows are kept.
func (d *DB) DeleteAPIToken(id int64) error {
	res, err := d.Exec(`DELETE FROM api_tokens WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAPITokenNotFound
	}
	return nil
}

// RecordAPITokenTask notes that a token created a task (quota accounting).
func (d *DB) RecordAPITokenTask(tokenID, taskID int64) error {
	_, err := d.Exec(`INSERT INTO api_token_tasks(token_id, task_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, tokenID, taskID)
	return err
}

// APITokenTaskUsage returns how many tasks the token created in the last hour
// and the ids of every task it ever created (for the active-task count).
func (d *DB) APITokenTaskUsage(tokenID int64) (lastHour int, taskIDs []int64, err error) {
	rows, err := d.Query(`
SELECT task_id, created_at > now() - interval '1 hour' FROM api_token_tasks WHERE token_id=$1`, tokenID)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id     int64
			recent bool
		)
		if err := rows.Scan(&id, &recent); err != nil {
			return 0, nil, err
		}
		taskIDs = append(taskIDs, id)
		if recent {
			lastHour++
		}
	}
	return lastHour, taskIDs, rows.Err()
}

// MCPAuditEntry is one tools/call made through the MCP endpoint.
type MCPAuditEntry struct {
	ID         int64     `json:"id"`
	TokenID    int64     `json:"token_id"`
	TokenName  string    `json:"token_name"`
	Tool       string    `json:"tool"`
	Args       string    `json:"args"`
	OK         bool      `json:"ok"`
	Result     string    `json:"result"`
	RemoteAddr string    `json:"remote_addr"`
	DurationMS int64     `json:"duration_ms"`
	CreatedAt  time.Time `json:"created_at"`
	AgentKey   string    `json:"agent_key,omitempty"`
	RunID      string    `json:"run_id,omitempty"`
	TaskID     int64     `json:"task_id,omitempty"`
}

// InsertMCPAudit appends an audit row and trims rows beyond the retention bound.
func (d *DB) InsertMCPAudit(e MCPAuditEntry) error {
	var id int64
	var taskID any
	if e.TaskID > 0 {
		taskID = e.TaskID
	}
	if err := d.QueryRow(`
INSERT INTO mcp_audit_log(token_id, token_name, tool, args, ok, result, remote_addr, duration_ms, agent_key, run_id, task_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING id`,
		e.TokenID, e.TokenName, e.Tool, e.Args, e.OK, e.Result, e.RemoteAddr, e.DurationMS, e.AgentKey, e.RunID, taskID).Scan(&id); err != nil {
		return err
	}
	_, err := d.Exec(`DELETE FROM mcp_audit_log WHERE id <= $1`, id-mcpAuditKeep)
	return err
}

// ListMCPAudit returns the newest audit rows, optionally for one token.
func (d *DB) ListMCPAudit(tokenID int64, limit int) ([]MCPAuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := d.Query(`
SELECT id, token_id, token_name, tool, args, ok, result, remote_addr, duration_ms, created_at, agent_key, run_id, task_id
FROM mcp_audit_log WHERE ($1 = 0 OR token_id = $1) ORDER BY id DESC LIMIT $2`, tokenID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPAuditEntry{}
	for rows.Next() {
		var e MCPAuditEntry
		var taskID sql.NullInt64
		if err := rows.Scan(&e.ID, &e.TokenID, &e.TokenName, &e.Tool, &e.Args, &e.OK, &e.Result, &e.RemoteAddr, &e.DurationMS, &e.CreatedAt, &e.AgentKey, &e.RunID, &taskID); err != nil {
			return nil, err
		}
		if taskID.Valid {
			e.TaskID = taskID.Int64
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
