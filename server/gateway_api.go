package server

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/sandbox"
	"github.com/Autumn-27/artex/traffic"
)

// authorizeGatewayRequest authenticates internal requests from artex-gateway.
// When ARTEX_GATEWAY_TOKEN is configured, X-Artex-Gateway-Token must match
// exactly (constant-time). When unset, only loopback callers are permitted.
func (s *Server) authorizeGatewayRequest(r *http.Request) bool {
	expected := strings.TrimSpace(os.Getenv("ARTEX_GATEWAY_TOKEN"))
	if expected != "" {
		got := strings.TrimSpace(r.Header.Get("X-Artex-Gateway-Token"))
		return len(got) == len(expected) && subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]"))
	return ip != nil && ip.IsLoopback()
}

// GET /api/internal/gateway/policy
func (s *Server) getGatewayPolicy(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeGatewayRequest(r) {
		writeErr(w, http.StatusUnauthorized, "unauthorized gateway request")
		return
	}
	rt := s.ensureRouteRuntime()
	gwID := strings.TrimSpace(r.URL.Query().Get("gateway_id"))
	rt.mu.Lock()
	rt.gwLastSeen = time.Now()
	if gwID != "" {
		rt.gwID = gwID
	}
	gs := rt.gwSettings
	routesCopy := make(map[string]ContainerProxyRoute, len(rt.routes))
	for k, v := range rt.routes {
		routesCopy[k] = v
	}
	rt.mu.Unlock()

	snap := traffic.GatewayPolicySnapshot{
		GlobalUpstreamURL: strings.TrimSpace(s.m.GlobalProxy()),
		ContainerRoutes:   make(map[string]traffic.GatewayContainerRoute, len(routesCopy)),
		UDPPolicy:         traffic.NormalizeUDPPolicy(gs.UDPPolicy),
		DNSUpstream:       gs.DNSUpstream,
		StoreErrorTraffic: gs.StoreErrorTraffic,
	}

	if s.m.traffic != nil {
		if ssrf := s.m.traffic.SSRFGuardConfigSnapshot(); ssrf != nil && ssrf.Enabled {
			gp := &traffic.GatewaySSRFPolicy{
				Enabled:      true,
				BlockPrivate: ssrf.BlockPrivate,
				BlockedHosts: ssrf.BlockedHosts,
			}
			for _, c := range ssrf.BlockedCIDRs {
				if c != nil {
					gp.BlockedCIDRs = append(gp.BlockedCIDRs, c.String())
				}
			}
			for _, ip := range ssrf.InfraIPs {
				if ip != nil {
					gp.InfraIPs = append(gp.InfraIPs, ip.String())
				}
			}
			snap.SSRF = gp
		}
		snap.PassthroughHosts = s.m.traffic.PassthroughHosts()
	}

	// Global + synced egress blacklist rules.
	rules := s.loadCustomEgressBlacklist()
	if s.egressBlacklistSyncAssetEnabled() && s.m.pg != nil {
		if globalAssets, err := s.m.pg.ListAssetInterceptRules(); err == nil {
			rules = append(rules, translateAssetInterceptRules(globalAssets)...)
		}
	}
	snap.BlacklistRules = rules

	// Active sandbox container IP map + task-level asset intercept rules.
	if mgr := sandbox.Default(); mgr != nil && mgr.Enabled() {
		ipSnap := mgr.ContainerIPSnapshot()
		snap.ContainerIPs = make(map[string]traffic.SourceIdentity, len(ipSnap))
		taskIDs := map[string]struct{}{}
		for ip, ci := range ipSnap {
			snap.ContainerIPs[ip] = traffic.SourceIdentity{
				Scope:       string(ci.Scope),
				OwnerID:     ci.OwnerID,
				ContainerID: ci.ContainerID,
				SrcIP:       ip,
			}
			if ci.Scope == sandbox.ScopeTask && ci.OwnerID != "" {
				taskIDs[ci.OwnerID] = struct{}{}
			}
		}
		// Strix sandbox containers run on the same artex-sandbox network and
		// carry strix-run-id. Map them to their task so the transparent gateway
		// applies the same task_scope egress rules as native sandboxes.
		for ip, taskID := range s.strixGatewayContainerIPs(r.Context(), mgr) {
			snap.ContainerIPs[ip] = traffic.SourceIdentity{
				Scope: string(sandbox.ScopeTask), OwnerID: taskID, SrcIP: ip,
			}
			taskIDs[taskID] = struct{}{}
		}
		if s.egressBlacklistSyncAssetEnabled() && s.m.pg != nil && len(taskIDs) > 0 {
			snap.TaskRules = make(map[string][]traffic.EgressBlacklistRule, len(taskIDs))
			for tid := range taskIDs {
				if tr := s.loadTaskEgressRules(tid); len(tr) > 0 {
					snap.TaskRules[tid] = tr
				}
			}
		}
		if s.m.pg != nil && len(taskIDs) > 0 {
			snap.TaskScopeEnforce = true
			snap.TaskScopes = make(map[string]traffic.TaskScopeRule, len(taskIDs))
			for tid := range taskIDs {
				id, err := strconv.ParseInt(tid, 10, 64)
				if err != nil || id <= 0 {
					snap.TaskScopes[tid] = traffic.TaskScopeRule{}
					continue
				}
				rules, err := s.m.pg.TaskScopeRules(r.Context(), id)
				if err != nil || !rules.HasScope {
					if err != nil {
						log.Printf("[gateway] task %s scope load failed: %v", tid, err)
					}
					snap.TaskScopes[tid] = traffic.TaskScopeRule{}
					continue
				}
				snap.TaskScopes[tid] = traffic.TaskScopeRule{
					Domains: append([]string(nil), rules.Domains...),
					Hosts:   append([]string(nil), rules.Hosts...),
					CIDRs:   append([]string(nil), rules.CIDRs...),
				}
			}
		}
	}

	for key, route := range routesCopy {
		snap.ContainerRoutes[key] = traffic.GatewayContainerRoute{
			Scope:        route.Scope,
			OwnerID:      route.OwnerID,
			Mode:         route.Mode,
			ProxyPoolID:  route.ProxyPoolID,
			ProxyURL:     maskSecrets(route.ProxyURL),
			EffectiveURL: s.resolveRouteEffectiveRawURL(route),
			Note:         route.Note,
			UpdatedAt:    route.UpdatedAt,
		}
	}

	writeJSON(w, 200, snap)
}

// POST /api/internal/gateway/events
func (s *Server) postGatewayEvents(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeGatewayRequest(r) {
		writeErr(w, http.StatusUnauthorized, "unauthorized gateway request")
		return
	}
	var batch traffic.GatewayEventBatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&batch); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid batch payload")
		return
	}
	rt := s.ensureRouteRuntime()
	rt.mu.Lock()
	rt.gwLastSeen = time.Now()
	if strings.TrimSpace(batch.GatewayID) != "" {
		rt.gwID = strings.TrimSpace(batch.GatewayID)
	}
	rt.mu.Unlock()

	tr := s.m.Traffic()
	if tr == nil {
		writeJSON(w, 200, map[string]any{"ingested": 0})
		return
	}
	ingested := 0
	for _, nf := range batch.NetFlows {
		if err := tr.RecordNetFlow(nf); err == nil {
			ingested++
		}
	}
	for _, dq := range batch.DNSQueries {
		if err := tr.RecordDNSQuery(dq); err == nil {
			ingested++
		}
	}
	for _, ev := range batch.BlockEvents {
		tr.RecordBlockEvent(ev)
		ingested++
	}
	writeJSON(w, 200, map[string]any{"ingested": ingested})
}

// startEmbeddedTransparentGatewayIfConfigured optionally launches an in-process
// TransparentGateway when bare-metal Linux operators set ARTEX_EMBEDDED_TRANSPARENT_TCP
// / ARTEX_EMBEDDED_TRANSPARENT_DNS / ARTEX_EMBEDDED_TRANSPARENT_UDP directly on artex.
func (s *Server) startEmbeddedTransparentGatewayIfConfigured() {
	if s.m.traffic == nil {
		return
	}
	tcpAddr := strings.TrimSpace(os.Getenv("ARTEX_EMBEDDED_TRANSPARENT_TCP"))
	dnsAddr := strings.TrimSpace(os.Getenv("ARTEX_EMBEDDED_TRANSPARENT_DNS"))
	udpAddr := strings.TrimSpace(os.Getenv("ARTEX_EMBEDDED_TRANSPARENT_UDP"))
	if tcpAddr == "" && dnsAddr == "" && udpAddr == "" {
		return
	}
	mitmAddr := strings.TrimSpace(s.m.ProxyAddr())
	if strings.HasPrefix(mitmAddr, ":") {
		mitmAddr = "127.0.0.1" + mitmAddr
	}
	gw := traffic.NewTransparentGateway(traffic.TransparentConfig{
		TCPAddr:       tcpAddr,
		DNSAddr:       dnsAddr,
		UDPAddr:       udpAddr,
		MITMProxyAddr: mitmAddr,
	}, traffic.LocalTransparentBackend{T: s.m.traffic})
	if err := gw.Start(); err != nil {
		log.Printf("[gateway] embedded transparent gateway start failed: %v", err)
		return
	}
	rt := s.ensureRouteRuntime()
	rt.mu.Lock()
	rt.embeddedGW = gw
	rt.gwID = "embedded"
	rt.gwLastSeen = time.Now()
	rt.mu.Unlock()
	log.Printf("[gateway] embedded transparent gateway started tcp=%q dns=%q udp=%q", tcpAddr, dnsAddr, udpAddr)
}
