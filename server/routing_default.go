package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

const settingDefaultRoutingPolicy = "llm_default_routing_policy_id"

// defaultRoutingPolicyID is an opt-in fallback for tasks that have neither an
// explicit task routing policy nor a task-level LLM profile chain. An explicit
// operator choice (agent binding, task policy, task chain) always wins.
func (s *Server) defaultRoutingPolicyID() int64 {
	if s == nil || s.m == nil || s.m.pg == nil {
		return 0
	}
	raw, ok, err := s.m.pg.GetSetting(settingDefaultRoutingPolicy)
	if err != nil || !ok {
		return 0
	}
	id, _ := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if id <= 0 {
		return 0
	}
	if p, err := s.m.pg.GetLLMRoutingPolicy(id); err != nil || p == nil {
		return 0
	}
	return id
}

func (s *Server) getDefaultRoutingPolicy(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.m == nil || s.m.pg == nil {
		writeErr(w, 503, "database unavailable")
		return
	}
	writeJSON(w, 200, map[string]any{"policy_id": s.defaultRoutingPolicyID()})
}

func (s *Server) putDefaultRoutingPolicy(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.m == nil || s.m.pg == nil {
		writeErr(w, 503, "database unavailable")
		return
	}
	var body struct {
		PolicyID int64 `json:"policy_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid policy_id")
		return
	}
	if body.PolicyID > 0 {
		p, err := s.m.pg.GetLLMRoutingPolicy(body.PolicyID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if p == nil {
			writeErr(w, 400, "routing policy not found")
			return
		}
	}
	if err := s.m.pg.SetSetting(settingDefaultRoutingPolicy, strconv.FormatInt(body.PolicyID, 10)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "policy_id": body.PolicyID})
}
