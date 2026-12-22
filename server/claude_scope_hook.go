package server

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"

	"github.com/Autumn-27/artex/guard"
)

// serveClaudeScopeCheck is called by the per-run Claude CLI PreToolUse hook.
// The hook carries the short-lived agent-run token issued by the server and
// asks ARTEX to validate Bash/WebFetch target hosts against task_scope before
// the CLI executes the tool. This is the same host extraction the native Guard
// uses; it does not replace Docker-level egress enforcement, but closes the
// logical prompt-only boundary for Claude's network tools.
func (s *Server) serveClaudeScopeCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	store := s.mcpStore()
	if store == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	_, access, err := loadMCPAccess(store)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "access configuration unavailable")
		return
	}
	client, clientKnown := access.clientAddr(r)
	if !access.permits(client, clientKnown) {
		writeErr(w, http.StatusForbidden, "source address is not allowed")
		return
	}
	if !mcpOriginAllowed(r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	token, authErr := s.authenticateMCP(store, r)
	if authErr != "" {
		writeErr(w, http.StatusUnauthorized, authErr)
		return
	}
	if !token.IsAgentRun() || token.TaskID <= 0 {
		writeErr(w, http.StatusForbidden, "agent-run task token required")
		return
	}
	var req struct {
		TaskID    string          `json:"task_id"`
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid scope check request")
		return
	}
	if req.TaskID != "" && req.TaskID != strconv.FormatInt(token.TaskID, 10) {
		writeErr(w, http.StatusForbidden, "task is not bound to this token")
		return
	}
	switch req.ToolName {
	case "Bash", "WebFetch", "WebSearch":
	default:
		// The runner only registers this hook for these tools; unknown names
		// get no authoritative decision and must not silently approve a target.
		writeErr(w, http.StatusBadRequest, "unsupported hook tool")
		return
	}
	hosts := guard.TargetHostsForTool(req.ToolName, req.ToolInput)
	for _, host := range hosts {
		allowed, reason := s.checkTargetScope(r.Context(), token.TaskID, host)
		if !allowed {
			if reason == "" {
				reason = "目标不在授权测试范围内"
			}
			log.Printf("[claude-scope] blocked task=%d tool=%s host=%q", token.TaskID, req.ToolName, host)
			writeJSON(w, http.StatusOK, map[string]any{"allowed": false, "message": reason})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"allowed": true})
}
