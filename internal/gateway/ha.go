package gateway

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/lieyanc/FireGateway/internal/config"
)

// ValidateIngress ensures the router's configured destination really reaches
// this machine and each rule that runs here, before changing any DNAT rule.
func (m *Manager) ValidateIngress(address string) error {
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.Is4() {
		return fmt.Errorf("router did not provide this node's LAN IPv4 address")
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	local := false
	for _, addr := range addrs {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil && (prefix.Addr().Unmap() == ip || (ip.IsLoopback() && prefix.Addr().IsLoopback() && prefix.Contains(ip))) {
			local = true
		}
	}
	if !local {
		return fmt.Errorf("router destination %s is not assigned to this node", address)
	}
	h := m.hosts()
	for _, rule := range m.List() {
		if !rule.Active() {
			continue
		}
		effective, elsewhere, err := h.Place(rule)
		if err != nil {
			return fmt.Errorf("rule %s: %w", rule.ID, err)
		}
		if elsewhere != "" {
			continue
		}
		host := strings.Trim(effective.LocalHost, "[]")
		if host != "" && host != "0.0.0.0" && host != "::" && host != address {
			return fmt.Errorf("rule %s listens on %s but the router sends traffic to %s; listen on self or all addresses", rule.ID, host, address)
		}
	}
	return nil
}

// Serving reports whether new connections may be forwarded. A standalone
// node always serves; a clustered node serves only while its gate is open.
func (m *Manager) Serving() bool { return !m.clustered || m.serving.Load() }

// SetServing opens or closes the forwarding gate. Closing refuses new
// connections only: the router already sends new traffic elsewhere, and
// established flows finish on the node conntrack still maps them to.
func (m *Manager) SetServing(on bool) { m.serving.Store(on) }

// Problems describes the rules of the current state that cannot run on some
// node, e.g. two rules merged from different nodes that share a port.
func (m *Manager) Problems() []string {
	found := problems(m.store.Get())
	out := make([]string, 0, len(found))
	for _, err := range found {
		out = append(out, err.Error())
	}
	slices.Sort(out)
	return out
}

// Prepare binds every runnable rule without touching the forwarding gate.
// It is idempotent: bound rules are kept and rules without any listener are
// retried. The error names rules that cannot bind; the others stay ready, so
// one bad rule never takes the whole node out of service.
func (m *Manager) Prepare() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rules := m.List()
	h := m.hosts()
	m.prepared = true
	var errs []error
	for i := range rules {
		r := &rules[i]
		if !m.runnable(r) {
			continue
		}
		// A rule left without any listener is bound again from scratch.
		if rn := m.Runner(r.ID); rn != nil && rn.Listeners() == 0 {
			m.stop(r.ID)
		}
		m.reconcile(r.ID, r, h)
		m.rmu.RLock()
		elsewhere, msg := m.remote[r.ID], m.errs[r.ID]
		m.rmu.RUnlock()
		if elsewhere != "" {
			continue
		}
		// Partially bound rules are reported, not restarted, so retrying never
		// drops the connections their working listeners carry.
		if rn := m.Runner(r.ID); rn == nil || rn.Listeners() == 0 || len(rn.Failures()) != 0 {
			if msg == "" {
				msg = "cannot bind all listeners on this node"
			}
			errs = append(errs, fmt.Errorf("rule %s: %s", r.ID, msg))
		}
	}
	return errors.Join(errs...)
}

// RestoreRules installs shared state merged from the peer and applies it.
func (m *Manager) RestoreRules(next config.RuleSet) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.List()
	if err := m.store.Rules().Restore(next); err != nil {
		return err
	}
	m.sync(before, m.List())
	m.publish("reloaded", "")
	return nil
}

// ClearLegacyOverrides drops the per-rule overrides of earlier releases,
// which no longer apply, from this node's settings.
func (m *Manager) ClearLegacyOverrides() error {
	_, err := m.store.Update(func(c *config.Config) error {
		c.Node.RuleOverrides = nil
		return nil
	})
	return err
}
