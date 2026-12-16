package clauderunner

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const protocolVersion = "2025-06-18"

type Config struct {
	Addr        string
	Token       string
	JobRoot     string
	VersionFile string
	ClaudeCLI   string
	JobTTL      time.Duration
	RunTimeout  time.Duration
}

type Server struct {
	cfg      Config
	manifest Manifest
	jobs     *JobStore
	reaped   atomic.Int64
	cancels  sync.Map // run_id -> context.CancelFunc
}

func New(cfg Config, manifest Manifest) (*Server, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, fmt.Errorf("CLAUDE_RUNNER_TOKEN is required")
	}
	if cfg.Addr == "" {
		cfg.Addr = ":8791"
	}
	if cfg.JobRoot == "" {
		cfg.JobRoot = "/data/jobs"
	}
	if cfg.ClaudeCLI == "" {
		cfg.ClaudeCLI = "claude"
	}
	if cfg.JobTTL <= 0 {
		cfg.JobTTL = 24 * time.Hour
	}
	if cfg.RunTimeout <= 0 {
		cfg.RunTimeout = 30 * time.Minute
	}
	jobs, err := NewJobStore(cfg.JobRoot)
	if err != nil {
		return nil, err
	}
	return &Server{cfg: cfg, manifest: manifest, jobs: jobs}, nil
}

// VerifyCLI pins the executable to the version recorded in versions.json. A
// mismatched or missing CLI fails startup instead of silently running another
// version.
func VerifyCLI(cliPath, expectedVersion string) error {
	if strings.TrimSpace(cliPath) == "" {
		cliPath = "claude"
	}
	out, err := exec.Command(cliPath, "--version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("claude CLI version check failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), expectedVersion) {
		return fmt.Errorf("claude CLI version mismatch: want %s, got %q", expectedVersion, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST /mcp", s.mcp)
	return mux
}

func (s *Server) RunCleanup(ctx context.Context) {
	reap := func() {
		n, err := s.jobs.CleanupOrphans(time.Now(), s.cfg.JobTTL)
		if err != nil {
			log.Printf("[claude-runner] cleanup error: %v", err)
			return
		}
		if n > 0 {
			s.reaped.Add(int64(n))
			log.Printf("[claude-runner] reaped %d orphan job dirs", n)
		}
	}
	reap()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			reap()
		}
	}
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	jobs, _ := s.jobs.List()
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"service": "claude-runner",
		"phase":   "T4.1",
		"version": s.manifest,
		"config": map[string]any{
			"job_root":    s.jobs.Root(),
			"claude_cli":  s.cfg.ClaudeCLI,
			"run_timeout": s.cfg.RunTimeout.String(),
		},
		"jobs":   len(jobs),
		"reaped": s.reaped.Load(),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (s *Server) authorized(r *http.Request) bool {
	got := strings.TrimSpace(r.Header.Get("X-Claude-Runner-Token"))
	if got == "" {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			got = strings.TrimSpace(auth[7:])
		}
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.Token)) == 1
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32001, Message: "unauthorized"}})
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	if req.Method == "" {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32600, Message: "invalid request"}})
		return
	}
	if strings.HasPrefix(req.Method, "notifications/") || len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{
				"name": "artex-claude-runner", "version": s.manifest.ClaudeCLIVersion,
			},
			"instructions": "ARTEX Claude CLI runner. Runs are asynchronous and isolated; use claude_status/claude_pull/claude_cancel with the run id. The runner only accepts anthropic-format profiles.",
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": toolDefinitions()}
	case "tools/call":
		var call struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &call); err != nil {
			resp.Error = &rpcError{Code: -32602, Message: "invalid tools/call params"}
			break
		}
		resp.Result = s.callTool(r.Context(), call.Name, call.Arguments)
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found"}
	}
	writeJSON(w, http.StatusOK, resp)
}

func toolError(msg string) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": msg}}, "isError": true}
}

func toolJSON(v any) map[string]any {
	b, _ := json.MarshalIndent(v, "", "  ")
	return map[string]any{"content": []map[string]any{{"type": "text", "text": string(b)}}, "isError": false}
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) map[string]any {
	switch name {
	case "claude_run":
		return s.startRun(ctx, args)
	case "claude_status":
		runID, _ := args["run_id"].(string)
		job, err := s.jobs.Get(runID)
		if err != nil {
			return toolError(err.Error())
		}
		return toolJSON(s.statusPayload(job))
	case "claude_cancel":
		runID, _ := args["run_id"].(string)
		job, err := s.jobs.Get(runID)
		if err != nil {
			return toolError(err.Error())
		}
		if job.Status != "done" && job.Status != "failed" && job.Status != "cancelled" {
			_ = s.jobs.UpdateStatus(runID, "cancelling", "")
			if cancel, ok := s.cancels.Load(runID); ok {
				if fn, ok := cancel.(context.CancelFunc); ok {
					fn()
				}
			}
		}
		job, _ = s.jobs.Get(runID)
		return toolJSON(job)
	case "claude_pull":
		return s.pullRun(args)
	case "claude_runs":
		limit := 50
		if n, ok := args["limit"].(float64); ok && n > 0 && n <= 200 {
			limit = int(n)
		}
		jobs, err := s.jobs.List()
		if err != nil {
			return toolError(err.Error())
		}
		if len(jobs) > limit {
			jobs = jobs[:limit]
		}
		return toolJSON(jobs)
	default:
		return toolError("unknown tool " + name)
	}
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "claude_run",
			"description": "Start one asynchronous Claude CLI run. Only Anthropic-format profiles are accepted; the API key is passed only to the child process env and not stored in job metadata.",
			"inputSchema": objectSchema(map[string]any{
				"task_id":              map[string]any{"type": "string"},
				"agent_key":            map[string]any{"type": "string"},
				"prompt":               map[string]any{"type": "string"},
				"profile":              map[string]any{"type": "object", "required": []string{"format", "model", "api_key"}, "properties": map[string]any{"name": map[string]any{"type": "string"}, "format": map[string]any{"type": "string"}, "model": map[string]any{"type": "string"}, "base_url": map[string]any{"type": "string"}, "api_key": map[string]any{"type": "string"}, "proxy": map[string]any{"type": "string"}}},
				"allowed_tools":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"disallowed_tools":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"mcp_config":           map[string]any{"type": "object", "description": "per-run MCP servers JSON object (written to job dir, not job metadata)"},
				"strict_mcp_config":    map[string]any{"type": "boolean"},
				"append_system_prompt": map[string]any{"type": "string"},
				"session_id":           map[string]any{"type": "string"},
				"resume":               map[string]any{"type": "string"},
				"max_budget_usd":       map[string]any{"type": "number"},
				"max_turns":            map[string]any{"type": "integer", "minimum": 1},
				"permission_mode":      map[string]any{"type": "string"},
				"skip_permissions":     map[string]any{"type": "boolean"},
			}, "prompt", "profile"),
		},
		{
			"name":        "claude_status",
			"description": "Read the runner-owned status of one Claude CLI run.",
			"inputSchema": objectSchema(map[string]any{"run_id": map[string]any{"type": "string"}}, "run_id"),
		},
		{
			"name":        "claude_cancel",
			"description": "Cancel one running Claude CLI run.",
			"inputSchema": objectSchema(map[string]any{"run_id": map[string]any{"type": "string"}}, "run_id"),
		},
		{
			"name":        "claude_pull",
			"description": "Return bounded stdout/stderr of one Claude CLI run for ARTEX parsing.",
			"inputSchema": objectSchema(map[string]any{"run_id": map[string]any{"type": "string"}}, "run_id"),
		},
		{
			"name":        "claude_runs",
			"description": "List recent Claude CLI runs.",
			"inputSchema": objectSchema(map[string]any{"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200}}),
		},
	}
}
