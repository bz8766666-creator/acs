package strixrunner

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const protocolVersion = "2025-06-18"

type Manifest struct {
	Schema          int      `json:"schema"`
	Runner          string   `json:"runner"`
	StrixVersion    string   `json:"strix_version"`
	StrixCommit     string   `json:"strix_commit"`
	UVLockSHA256    string   `json:"uv_lock_sha256"`
	UVLockUpstream  string   `json:"uv_lock_upstream_sha256"`
	BaseImage       string   `json:"base_image"`
	KaliImage       string   `json:"kali_image"`
	KaliImageTag    string   `json:"kali_image_tag"`
	KaliBuildDate   string   `json:"kali_build_date"`
	Patches         []string `json:"patches"`
	LocalPatchFiles []string `json:"local_upstream_patch_files"`
}

type Config struct {
	Addr            string
	Token           string
	JobRoot         string
	HostJobRoot     string
	VersionFile     string
	DockerHost      string
	DockerToken     string
	SandboxNetwork  string
	KaliImage       string
	JobTTL          time.Duration
	StrixCLI        string
	ScanTimeout     time.Duration
	DockerLocalAddr string
}

type Server struct {
	cfg              Config
	manifest         Manifest
	jobs             *JobStore
	reaped           atomic.Int64
	reapedContainers atomic.Int64
	cancels          sync.Map // run_id -> context.CancelFunc
}

func LoadManifest(path string) (Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if m.StrixCommit == "" || m.KaliImage == "" || m.BaseImage == "" {
		return Manifest{}, fmt.Errorf("%s is missing pinned Strix/image facts", path)
	}
	return m, nil
}

func New(cfg Config, manifest Manifest) (*Server, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, fmt.Errorf("STRIX_RUNNER_TOKEN is required")
	}
	if cfg.Addr == "" {
		cfg.Addr = ":8790"
	}
	if cfg.JobRoot == "" {
		cfg.JobRoot = "/data/jobs"
	}
	if cfg.JobTTL <= 0 {
		cfg.JobTTL = 24 * time.Hour
	}
	if cfg.KaliImage == "" {
		cfg.KaliImage = manifest.KaliImage
	}
	if cfg.KaliImage != manifest.KaliImage {
		return nil, fmt.Errorf("STRIX_KALI_IMAGE must equal pinned manifest image %q", manifest.KaliImage)
	}
	if cfg.SandboxNetwork == "" {
		cfg.SandboxNetwork = "strix-sandbox"
	}
	if cfg.StrixCLI == "" {
		cfg.StrixCLI = "strix"
	}
	if cfg.ScanTimeout <= 0 {
		cfg.ScanTimeout = 4 * time.Hour
	}
	jobs, err := NewJobStore(cfg.JobRoot)
	if err != nil {
		return nil, err
	}
	return &Server{cfg: cfg, manifest: manifest, jobs: jobs}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("POST /mcp", s.mcp)
	return mux
}

func (s *Server) RunCleanup(ctx context.Context) { s.runCleanup(ctx) }

func (s *Server) runCleanup(ctx context.Context) {
	reap := func() {
		n, err := s.jobs.CleanupOrphans(time.Now(), s.cfg.JobTTL)
		if err != nil {
			log.Printf("[strix-runner] cleanup error: %v", err)
		} else if n > 0 {
			s.reaped.Add(int64(n))
			log.Printf("[strix-runner] reaped %d orphan job dirs", n)
		}
		if n, err := s.reapOrphanContainers(ctx, time.Now()); err != nil {
			log.Printf("[strix-runner] container cleanup error: %v", err)
		} else if n > 0 {
			s.reapedContainers.Add(int64(n))
			log.Printf("[strix-runner] reaped %d orphan containers", n)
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
		"service": "strix-runner",
		"phase":   "T3.1",
		"version": s.manifest,
		"config": map[string]any{
			"job_root":              s.jobs.Root(),
			"host_job_root":         s.cfg.HostJobRoot,
			"sandbox_network":       s.cfg.SandboxNetwork,
			"kali_image":            s.cfg.KaliImage,
			"docker_proxy":          s.cfg.DockerHost != "",
			"telemetry_disabled":    envFalse("STRIX_TELEMETRY"),
			"update_check_disabled": envTrue("STRIX_NO_UPDATE_CHECK", ""),
			"proxy_disabled":        envTrue("STRIX_DISABLE_PROXY", ""),
			"host_gateway_enabled":  envTrue("STRIX_ALLOW_HOST_GATEWAY", ""),
		},
		"jobs":              len(jobs),
		"reaped":            s.reaped.Load(),
		"reaped_containers": s.reapedContainers.Load(),
	})
}

// envTrue returns true when name is set to a truthy value (or, when name is
// empty, when value itself is truthy). envFalse is used for the telemetry
// inverse form: STRIX_TELEMETRY=0 means disabled.
func envTrue(name, fallback string) bool {
	v := fallback
	if name != "" {
		v = os.Getenv(name)
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func envFalse(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	return v == "0" || v == "false" || v == "no" || v == "off"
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
	got := strings.TrimSpace(r.Header.Get("X-Strix-Runner-Token"))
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
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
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
				"name":    "artex-strix-runner",
				"version": s.manifest.StrixVersion,
			},
			"instructions": "ARTEX Strix runner. Scans are asynchronous; use strix_status/pull/cancel with the returned run id. T3.1 exposes the fixed schema; scan execution lands in T3.2.",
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
		if !knownTool(call.Name) {
			resp.Error = &rpcError{Code: -32602, Message: "unknown tool: " + call.Name}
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
	runID, _ := args["run_id"].(string)
	switch name {
	case "strix_status":
		if runID == "" {
			return toolError("run_id is required")
		}
		job, err := s.jobs.Get(runID)
		if err != nil {
			return toolError(err.Error())
		}
		return toolJSON(s.statusPayload(job))
	case "strix_cancel":
		if runID == "" {
			return toolError("run_id is required")
		}
		job, err := s.jobs.Cancel(runID)
		if err != nil {
			return toolError(err.Error())
		}
		if cancel, ok := s.cancels.Load(runID); ok {
			if fn, ok := cancel.(context.CancelFunc); ok {
				fn()
			}
		}
		return toolJSON(job)
	case "strix_runs":
		jobs, err := s.jobs.List()
		if err != nil {
			return toolError(err.Error())
		}
		status, _ := args["status"].(string)
		limit := 50
		if n, ok := args["limit"].(float64); ok && n > 0 && n <= 200 {
			limit = int(n)
		}
		out := make([]*Job, 0, limit)
		for _, j := range jobs {
			if status != "" && j.Status != status {
				continue
			}
			out = append(out, j)
			if len(out) >= limit {
				break
			}
		}
		return toolJSON(out)
	case "strix_scan":
		return s.startScan(ctx, args)
	case "strix_pull":
		return s.pullScan(args)
	default:
		return toolError("unknown tool " + name)
	}
}

func knownTool(name string) bool {
	switch name {
	case "strix_scan", "strix_status", "strix_cancel", "strix_pull", "strix_runs":
		return true
	default:
		return false
	}
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	s := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "strix_scan",
			"description": "Start one asynchronous Strix scan. The runner fixes Strix parameters and exposes no --scope/--spec/--json-schema surface.",
			"inputSchema": objectSchema(map[string]any{
				"task_id":        map[string]any{"type": "string"},
				"intent_id":      map[string]any{"type": "string"},
				"agent_key":      map[string]any{"type": "string"},
				"targets":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1},
				"scan_mode":      map[string]any{"type": "string", "enum": []string{"quick", "standard", "deep"}, "default": "quick"},
				"scope_mode":     map[string]any{"type": "string", "enum": []string{"full", "diff"}},
				"diff_base":      map[string]any{"type": "string"},
				"skills":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"resume":         map[string]any{"type": "string"},
				"max_budget_usd": map[string]any{"type": "number"},
				"max_turns":      map[string]any{"type": "integer", "minimum": 1},
				"mcp_config":     map[string]any{"type": "string"},
			}),
		},
		{
			"name":        "strix_status",
			"description": "Read the runner-owned status of one Strix run by run_id.",
			"inputSchema": objectSchema(map[string]any{"run_id": map[string]any{"type": "string"}}, "run_id"),
		},
		{
			"name":        "strix_cancel",
			"description": "Cancel one Strix run and its runner-owned sandbox containers.",
			"inputSchema": objectSchema(map[string]any{"run_id": map[string]any{"type": "string"}}, "run_id"),
		},
		{
			"name":        "strix_pull",
			"description": "Pull artifacts/status for one completed Strix run into the ARTEX importer contract.",
			"inputSchema": objectSchema(map[string]any{"run_id": map[string]any{"type": "string"}}, "run_id"),
		},
		{
			"name":        "strix_runs",
			"description": "List recent Strix runs with their ownership metadata.",
			"inputSchema": objectSchema(map[string]any{
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
				"status": map[string]any{"type": "string"},
			}),
		},
	}
}
