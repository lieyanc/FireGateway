package api

import (
	"net"
	"net/http"
	"sort"

	"github.com/lieyanc/FireGateway/internal/gateway"
	"github.com/lieyanc/FireGateway/internal/ha"
)

func (s *Server) clusterStatus(w http.ResponseWriter, _ *http.Request) {
	if s.Cluster != nil {
		writeJSON(w, http.StatusOK, s.Cluster.Status())
		return
	}
	rules := s.Store.Rules().Snapshot()
	issues := append([]ha.Issue{}, ha.NodeIssues(s.Store, s.Manager)...)
	writeJSON(w, http.StatusOK, ha.Status{Mode: "standalone", Role: "standalone", NodeID: s.Store.Get().Node.ID, Serving: s.Manager.Serving(), Ready: true, Sync: "standalone", Ingress: ha.IngressStatus{State: "none"}, Issues: issues, Details: ha.Details{Revision: rules.Revision, Checksum: rules.Checksum}})
}

func (s *Server) ready(w http.ResponseWriter, _ *http.Request) {
	ready := s.Manager.Serving()
	active := 0
	for _, rule := range s.Manager.List() {
		if rule.Active() {
			switch st := s.Manager.State(&rule); st {
			case gateway.StateRemote:
			case gateway.StateRunning, gateway.StateSuspended:
				active++
			default:
				active++
				ready = false
			}
		}
	}
	ready = ready && active > 0
	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]bool{"ready": ready})
}

// getNode shows this node's addresses and how the shared rules resolve here.
func (s *Server) getNode(w http.ResponseWriter, _ *http.Request) {
	addresses := []string{}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			if ip, _, err := net.ParseCIDR(addr.String()); err == nil {
				addresses = append(addresses, ip.String())
			}
		}
	}
	sort.Strings(addresses)
	cfg := s.Store.Get()
	type placement struct {
		ID         string `json:"id"`
		LocalHost  string `json:"localHost"`
		TargetHost string `json:"targetHost"`
		// Node is the other cluster member a rule runs on instead of this one.
		Node  string `json:"node,omitempty"`
		Error string `json:"error,omitempty"`
	}
	rules := []placement{}
	for _, rule := range cfg.Forward {
		p := placement{ID: string(rule.ID)}
		effective, elsewhere, err := s.Manager.Place(rule)
		p.LocalHost, p.TargetHost, p.Node = effective.LocalHost, effective.TargetHost, elsewhere
		if err != nil {
			p.Error = err.Error()
		}
		rules = append(rules, p)
	}
	legacy := []string{}
	for id := range cfg.Node.RuleOverrides {
		legacy = append(legacy, string(id))
	}
	sort.Strings(legacy)
	writeJSON(w, http.StatusOK, map[string]any{"id": cfg.Node.ID, "addresses": addresses, "rules": rules, "legacyOverrides": legacy, "rulesFile": s.Store.Rules().Path()})
}

// clearNodeOverrides drops the per-rule overrides of earlier releases once
// they are expressed with aliases.
func (s *Server) clearNodeOverrides(w http.ResponseWriter, r *http.Request) {
	if err := s.Manager.ClearLegacyOverrides(); err != nil {
		failErr(w, err)
		return
	}
	s.getNode(w, r)
}

func (s *Server) clusterSwitchover(w http.ResponseWriter, r *http.Request) {
	if s.Cluster == nil {
		fail(w, 400, "bad_request", "cluster mode is not configured")
		return
	}
	var body struct {
		// Target is the node to make primary.
		Target string `json:"target"`
	}
	if !decode(w, r, &body, 4096) {
		return
	}
	if err := s.Cluster.Switchover(r.Context(), body.Target); err != nil {
		fail(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	writeJSON(w, 200, s.Cluster.Status())
}

func (s *Server) clusterSnapshot(w http.ResponseWriter, r *http.Request) {
	snap := s.Store.Rules().Snapshot()
	// Never expose session signing secrets, password hashes, or API token hashes
	// over the management HTTP API.
	snap.Access = nil
	writeJSON(w, http.StatusOK, snap)
}
