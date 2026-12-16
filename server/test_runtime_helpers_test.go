package server

import (
	"context"
	"fmt"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

// setTestRuntimeResolver gives tests that build a bare Server (without server.New)
// the same agents.runtime lookup the production wiring provides. Cleanup resets
// the global to nil so a closed test DB can never leak into a later test.
func setTestRuntimeResolver(t *testing.T, pg *db.DB) {
	t.Helper()
	if pg == nil {
		return
	}
	agent.RuntimeResolver = func(agentKey string) (string, error) {
		a, err := pg.GetAgentByKey(agentKey)
		if err != nil {
			return "", err
		}
		if a == nil {
			return "", fmt.Errorf("agent %q 不存在", agentKey)
		}
		return a.Runtime, nil
	}
	t.Cleanup(func() { agent.RuntimeResolver = nil })
}

// newTestServer starts a server with a cancelable context and closes it before
// the test's temp directories are removed. Tests that only need HTTP handlers
// can keep using server.New; tests whose background loops touch dataDir should
// use this helper instead of New(context.Background(), ...).
func newTestServer(t *testing.T, m *Manager, skillDir, dataDir, keyDir string) *Server {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, skillDir, dataDir, keyDir)
	t.Cleanup(func() {
		cancel()
		s.Close()
	})
	return s
}
