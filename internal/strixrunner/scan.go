package strixrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type scanRequest struct {
	TaskID       string   `json:"task_id"`
	IntentID     string   `json:"intent_id"`
	AgentKey     string   `json:"agent_key"`
	Targets      []string `json:"targets"`
	ScanMode     string   `json:"scan_mode"`
	ScopeMode    string   `json:"scope_mode"`
	DiffBase     string   `json:"diff_base"`
	Skills       []string `json:"skills"`
	Resume       string   `json:"resume"`
	MaxBudgetUSD *float64 `json:"max_budget_usd"`
	MaxTurns     *int     `json:"max_turns"`
	MCPConfig    string   `json:"mcp_config"`
}

func (s *Server) startScan(ctx context.Context, args map[string]any) map[string]any {
	raw, _ := json.Marshal(args)
	var req scanRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return toolError("invalid scan arguments: " + err.Error())
	}
	if req.Resume == "" && len(req.Targets) == 0 {
		return toolError("targets are required unless resume is set")
	}
	if req.Resume != "" && len(req.Targets) > 0 {
		return toolError("resume cannot be combined with targets")
	}
	if req.ScanMode == "" {
		req.ScanMode = "quick"
	}
	switch req.ScanMode {
	case "quick", "standard", "deep":
	default:
		return toolError("scan_mode must be quick, standard or deep")
	}
	if req.ScopeMode != "" {
		switch req.ScopeMode {
		case "auto", "diff", "full":
		default:
			return toolError("scope_mode must be auto, diff or full")
		}
	}
	if req.MaxBudgetUSD != nil && *req.MaxBudgetUSD <= 0 {
		return toolError("max_budget_usd must be positive")
	}
	if req.MaxTurns != nil && *req.MaxTurns <= 0 {
		return toolError("max_turns must be positive")
	}
	if _, err := exec.LookPath(s.cfg.StrixCLI); err != nil {
		return toolError("strix CLI not available: " + s.cfg.StrixCLI)
	}
	job, err := s.jobs.Create(&Job{
		TaskID: req.TaskID, IntentID: req.IntentID, AgentKey: req.AgentKey,
		Targets: req.Targets, Mode: req.ScanMode, Status: "queued",
		Labels: map[string]string{"strix-runner": "true", "strix-run-id": ""},
	})
	if err != nil {
		return toolError("create job: " + err.Error())
	}
	job.Labels["strix-run-id"] = job.ID
	_ = writeJob(filepath.Join(s.jobs.Root(), job.ID, "job.json"), job)
	reqRaw, _ := json.MarshalIndent(req, "", "  ")
	_ = os.WriteFile(filepath.Join(s.jobs.Root(), job.ID, "request.json"), reqRaw, 0o640)
	go s.runScan(job.ID, req)
	return toolJSON(map[string]any{"run_id": job.ID, "status": job.Status, "job": job})
}

func (s *Server) runScan(runID string, req scanRequest) {
	dir, err := s.jobs.Dir(runID)
	if err != nil {
		return
	}
	active := filepath.Join(dir, "active")
	_ = os.WriteFile(active, []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o600)
	defer os.Remove(active)
	_ = s.jobs.UpdateStatus(runID, "running", "")

	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.ScanTimeout)
	defer cancel()
	s.cancels.Store(runID, context.CancelFunc(cancel))
	defer s.cancels.Delete(runID)

	args := buildScanArgs(req)
	cmd := exec.CommandContext(ctx, s.cfg.StrixCLI, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"STRIX_RUN_ID="+runID,
		"STRIX_RUN_TYPE=strix",
		"STRIX_IMAGE="+s.cfg.KaliImage,
		"STRIX_DOCKER_SANDBOX_NETWORK="+s.cfg.SandboxNetwork,
		"STRIX_TELEMETRY=0",
		"STRIX_NO_UPDATE_CHECK=1",
		"STRIX_DISABLE_PROXY=1",
		"STRIX_ALLOW_HOST_GATEWAY=0",
	)
	if host := s.childDockerHost(); host != "" {
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+host, "STRIX_DOCKER_SANDBOX_NETWORK="+s.cfg.SandboxNetwork)
	}
	// Optional deploy-time Strix model env. ARTEX does not pass its master DB /
	// profile secrets; a future T3.2/T4 profile broker can replace these.
	if key := strings.TrimSpace(os.Getenv("STRIX_LLM_API_KEY")); key != "" {
		cmd.Env = append(cmd.Env, "LLM_API_KEY="+key)
	}
	if base := strings.TrimSpace(os.Getenv("STRIX_LLM_API_BASE")); base != "" {
		cmd.Env = append(cmd.Env, "LLM_API_BASE="+base)
	}
	// Optional per-scan-mode model map. The global STRIX_LLM remains the
	// fallback; deployments can map quick/standard/deep to different tier
	// models without putting credentials into runner requests.
	cmd.Env = append(cmd.Env, scanModeModelEnv(req.ScanMode)...)
	logf, lerr := os.OpenFile(filepath.Join(dir, "strix.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if lerr == nil {
		cmd.Stdout, cmd.Stderr = logf, logf
		defer logf.Close()
	}
	// Graceful first (SIGTERM/Interrupt), then CommandContext's WaitDelay kills
	// the child if it ignores the signal. This is the T3.1 cancel contract.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = 30 * time.Second
	// Refresh the TTL marker while the scan is alive so T3.1's reaper does not
	// treat a long legitimate scan as a crashed orphan.
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-t.C:
				_ = os.Chtimes(active, now, now)
			}
		}
	}()
	err = cmd.Run()
	cancelRequested := ctx.Err() != nil
	if cancelRequested && ctx.Err() == context.Canceled {
		_ = s.jobs.MarkFinished(runID, "cancelled", "cancelled by request")
		return
	}
	status, note := strixJobOutcome(dir, err)
	if status == "done" && err != nil {
		status, note = "failed", note+"; process error: "+err.Error()
	}
	_ = s.jobs.MarkFinished(runID, status, note)
}

func scanModeModelEnv(scanMode string) []string {
	switch strings.ToUpper(strings.TrimSpace(scanMode)) {
	case "QUICK", "STANDARD", "DEEP":
		key := "STRIX_LLM_" + strings.ToUpper(strings.TrimSpace(scanMode))
		if model := strings.TrimSpace(os.Getenv(key)); model != "" {
			return []string{"STRIX_LLM=" + model}
		}
	}
	return nil
}

func buildScanArgs(req scanRequest) []string {
	args := []string{"-n"}
	if req.Resume != "" {
		args = append(args, "--resume", req.Resume)
	} else {
		for _, target := range req.Targets {
			args = append(args, "-t", target)
		}
	}
	args = append(args, "--scan-mode", req.ScanMode)
	if req.ScopeMode != "" {
		args = append(args, "--scope-mode", req.ScopeMode)
	}
	if req.DiffBase != "" {
		args = append(args, "--diff-base", req.DiffBase)
	}
	if len(req.Skills) > 0 {
		args = append(args, "--skills", strings.Join(req.Skills, ","))
	}
	if req.MaxBudgetUSD != nil && *req.MaxBudgetUSD > 0 {
		args = append(args, "--max-budget", strconv.FormatFloat(*req.MaxBudgetUSD, 'f', -1, 64))
	}
	if req.MaxTurns != nil && *req.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(*req.MaxTurns))
	}
	if req.MCPConfig != "" {
		args = append(args, "--mcp-config", req.MCPConfig)
	}
	return args
}

func findArtifactRunDir(jobDir string) string {
	base := filepath.Join(jobDir, "strix_runs")
	entries, err := os.ReadDir(base)
	if err != nil {
		return ""
	}
	best := ""
	var bestTime time.Time
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(base, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "run.json")); err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(bestTime) {
			best, bestTime = dir, info.ModTime()
		}
	}
	return best
}

func readRunStatus(runDir string) (string, bool, bool) {
	raw, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		return "", false, false
	}
	var run struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(raw, &run) != nil {
		return "", false, false
	}
	complete := false
	if covRaw, err := os.ReadFile(filepath.Join(runDir, "coverage.json")); err == nil {
		var cov struct {
			Completeness struct {
				Complete bool `json:"complete"`
			} `json:"completeness"`
		}
		if json.Unmarshal(covRaw, &cov) == nil {
			complete = cov.Completeness.Complete
		}
	}
	hasFindings := false
	for _, name := range []string{"findings.sarif", "vulnerabilities.json"} {
		if _, err := os.Stat(filepath.Join(runDir, name)); err == nil {
			hasFindings = true
		}
	}
	return strings.ToLower(strings.TrimSpace(run.Status)), complete, hasFindings
}

func strixJobOutcome(jobDir string, runErr error) (string, string) {
	runDir := findArtifactRunDir(jobDir)
	if runDir == "" {
		if runErr != nil {
			return "failed", "no run artifacts: " + runErr.Error()
		}
		return "failed", "no run artifacts"
	}
	status, complete, hasFindings := readRunStatus(runDir)
	switch status {
	case "completed", "complete", "done", "success", "succeeded":
		return "done", ""
	case "failed", "error":
		return "failed", "strix run.json status=" + status
	case "cancelled", "canceled", "stopped":
		return "cancelled", ""
	}
	if complete && hasFindings {
		return "done", ""
	}
	if runErr != nil {
		return "failed", runErr.Error()
	}
	return "failed", "run.json status=" + status + " (coverage complete=" + strconv.FormatBool(complete) + ")"
}

func (s *Server) statusPayload(job *Job) map[string]any {
	out := map[string]any{"job": job, "status": job.Status}
	if dir, err := s.jobs.Dir(job.ID); err == nil {
		if runDir := findArtifactRunDir(dir); runDir != "" {
			if st, complete, findings := readRunStatus(runDir); st != "" {
				out["artifact_status"] = st
				out["coverage_complete"] = complete
				out["has_findings_artifact"] = findings
			}
		}
	}
	return out
}

func (s *Server) pullScan(args map[string]any) map[string]any {
	runID, _ := args["run_id"].(string)
	if runID == "" {
		return toolError("run_id is required")
	}
	job, err := s.jobs.Get(runID)
	if err != nil {
		return toolError(err.Error())
	}
	dir, err := s.jobs.Dir(runID)
	if err != nil {
		return toolError(err.Error())
	}
	runDir := findArtifactRunDir(dir)
	if runDir == "" {
		return toolError("run artifacts are not available yet")
	}
	artifacts := map[string]string{}
	hashes := map[string]string{}
	for _, name := range []string{"run.json", "coverage.json", "findings.sarif", "vulnerabilities.json"} {
		data, err := os.ReadFile(filepath.Join(runDir, name))
		if err != nil {
			continue
		}
		artifacts[name] = string(data)
		sum := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(sum[:])
	}
	if len(artifacts) == 0 {
		return toolError("run artifacts are empty")
	}
	names := make([]string, 0, len(hashes))
	for name := range hashes {
		names = append(names, name)
	}
	sort.Strings(names)
	sum := sha256.New()
	for _, name := range names {
		fmt.Fprintf(sum, "%s\x00%s\x00", name, hashes[name])
	}
	artifactHash := hex.EncodeToString(sum.Sum(nil))
	return toolJSON(map[string]any{"run_id": runID, "status": job.Status, "job": job, "artifacts": artifacts, "hashes": hashes, "artifact_hash": artifactHash})
}
