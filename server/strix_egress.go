package server

import (
	"context"
	"log"
	"strconv"

	"github.com/Autumn-27/artex/internal/sandbox"
)

// strixGatewayContainerIPs maps active Strix sandbox container IPs to their
// task id. Strix containers carry a strix-run-id label (set by the runner via
// STRIX_RUN_ID) and are run on the same artex-sandbox network as normal task
// sandboxes. The transparent gateway uses the normal TaskScopes snapshot for
// those source IPs, so Strix traffic gets the same task_scope egress allowlist.
func (s *Server) strixGatewayContainerIPs(ctx context.Context, mgr *sandbox.Manager) map[string]string {
	out := map[string]string{}
	if s == nil || s.m == nil || s.m.pg == nil || mgr == nil || !mgr.Enabled() {
		return out
	}
	ips, err := mgr.RunningContainersByLabel(ctx, "strix-run-id", mgr.Config().Network)
	if err != nil {
		log.Printf("[gateway] list Strix sandbox containers failed: %v", err)
		return out
	}
	for ip, runID := range ips {
		scan, err := s.m.pg.GetStrixScan(runID)
		if err != nil {
			log.Printf("[gateway] Strix run %s lookup failed: %v", runID, err)
			continue
		}
		if scan == nil || scan.TaskID <= 0 {
			continue
		}
		out[ip] = strconv.FormatInt(scan.TaskID, 10)
	}
	return out
}
