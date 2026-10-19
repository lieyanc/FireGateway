package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lieyanc/FireGateway/internal/config"
	"github.com/lieyanc/FireGateway/internal/gateway"
)

// Status describes the cluster in an operator's terms: how traffic is
// shared, who forwards, whether both nodes hold the same shared state, and
// what needs attention.
type Status struct {
	Enabled   bool   `json:"enabled"`
	NodeID    string `json:"nodeId"`
	PeerID    string `json:"peerId,omitempty"`
	ClusterID string `json:"clusterId,omitempty"`
	// Mode is failover, active or standalone.
	Mode string `json:"mode"`
	// Primary is the node that takes ingress first in failover mode.
	Primary string `json:"primary,omitempty"`
	// Role is primary or backup in failover mode, the node that owns the
	// router's ingress or the one standing by; active in active mode.
	Role string `json:"role"`
	// Serving reports whether this node forwards new connections.
	Serving bool `json:"serving"`
	// Ready reports whether every active rule that runs here is bound.
	Ready bool `json:"ready"`
	// Sync is synced, syncing, offline, error or standalone.
	Sync    string        `json:"sync"`
	Peer    PeerStatus    `json:"peer"`
	Ingress IngressStatus `json:"ingress"`
	Issues  []Issue       `json:"issues"`
	Details Details       `json:"details"`
}

type PeerStatus struct {
	// State is online, offline, error (reachable but misconfigured) or unknown.
	State   string `json:"state"`
	Role    string `json:"role,omitempty"`
	Ready   bool   `json:"ready"`
	Serving bool   `json:"serving"`
}

type IngressStatus struct {
	// State is observed, switching, unavailable, unknown, or none in active
	// mode, where no router is involved.
	State   string `json:"state"`
	Owner   string `json:"owner,omitempty"`
	Address string `json:"address,omitempty"`
}

// Issue is something the operator should know or fix; Code is stable for
// clients, Message carries the details.
type Issue struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

type Details struct {
	Revision     int64      `json:"revision"`
	Checksum     string     `json:"checksum"`
	PeerChecksum string     `json:"peerChecksum,omitempty"`
	Digest       string     `json:"digest,omitempty"`
	PeerDigest   string     `json:"peerDigest,omitempty"`
	Epoch        int64      `json:"epoch"`
	PeerEpoch    int64      `json:"peerEpoch"`
	LastSync     *time.Time `json:"lastSync,omitempty"`
}

// maxClaimTries bounds uncertain router switches per claim, so two nodes
// that both believe they own ingress cannot move it back and forth.
const maxClaimTries = 3

type Controller struct {
	release   func()
	closeOnce sync.Once
	store     *config.Store
	mgr       *gateway.Manager
	cfg       config.ClusterConfig
	node      string
	ledger    *Ledger
	peer      PeerAPI
	upstream  Upstream
	usage     UsageExchange
	now       func() time.Time
	server    *http.Server
	kick      chan struct{} // runs the sync loop now
	nudge     chan struct{} // runs the traffic loop now

	// Lock order: traffic, exchange, apply, owner, mu. Only exchange is held
	// across a peer call, and the ingress path never takes it, so a slow or
	// absent peer cannot delay the decision who forwards traffic.
	traffic  sync.Mutex // serializes ingress observation and router switches
	exchange sync.Mutex // serializes ledger exchanges with the peer
	apply    sync.Mutex // serializes installing state and binding listeners
	owner    sync.Mutex // serializes changes of the traffic owner

	mu             sync.RWMutex
	link           string // peer link: online, offline, error or unknown
	syncErr        string
	lastSync       *time.Time
	ingress        IngressStatus
	peerInfo       *PeerState
	offlineSince   time.Time // peer unreachable since
	unhealthySince time.Time // peer owns ingress but cannot forward since
	peerFault      bool
	prepared       string // checksum of the state this node's listeners are ready for
	readyErr       string // why this node is not ready
	ingressErr     string // last router observation or switch failure
	switchHold     time.Time
	claimTries     int
}

// UsageExchange shares per-tenant traffic counts with the peer so quotas
// cover both nodes.
type UsageExchange interface {
	Local() map[string]config.TenantUsage
	SetPeer(map[string]config.TenantUsage)
}

// SetUsage installs the usage exchange; call it before Run.
func (c *Controller) SetUsage(u UsageExchange) { c.usage = u }

// NewController opens this node's ledger, upgrading the replication journal
// of earlier releases, and installs its shared state. upstream may be nil in
// active mode.
func NewController(store *config.Store, mgr *gateway.Manager, upstream Upstream, peer PeerAPI) (*Controller, error) {
	cfg := *store.Get().Cluster
	node := store.Get().Node.ID
	path := store.Rules().Path() + ".sync.json"
	release, err := lockJournal(path + ".lock")
	if err != nil {
		return nil, err
	}
	journal := store.Rules().Path() + ".ha.json"
	seed := Seed{State: store.Rules().Snapshot()}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if seed, err = legacyJournal(journal, seed.State); err != nil {
			release()
			return nil, fmt.Errorf("read the replication journal of the previous release: %w", err)
		}
	}
	l, err := OpenLedger(path, node, cfg.ID, seed)
	if err != nil {
		release()
		return nil, err
	}
	if _, err := os.Stat(journal); err == nil {
		if err := os.Rename(journal, journal+".migrated"); err != nil {
			slog.Warn("could not archive the previous replication journal", "path", journal, "err", err)
		} else {
			slog.Info("replication journal migrated to the sync ledger", "archive", journal+".migrated")
		}
	}
	c := &Controller{release: release, store: store, mgr: mgr, cfg: cfg, node: node, ledger: l, peer: peer, upstream: upstream, now: time.Now, kick: make(chan struct{}, 1), nudge: make(chan struct{}, 1), link: "unknown", ingress: IngressStatus{State: "unknown"}}
	if !cfg.Failover() {
		// Both nodes of an active pair forward all the time.
		c.ingress = IngressStatus{State: "none"}
		mgr.SetServing(true)
	}
	// The ledger is the authority, never a rules.json edited while the
	// process was stopped. A ledger whose state cannot be installed leaves
	// the last rules in place; refresh reports why.
	if err = store.Rules().Restore(l.View()); err != nil {
		slog.Error("the shared state of the sync ledger is invalid; keeping the current rules", "err", err)
	}
	store.Rules().SetBackend(l)
	l.onChange = c.wake
	if n := len(store.Local().Node.RuleOverrides); n > 0 {
		slog.Warn("per-rule node overrides no longer apply; express them with self or aliases, then clear them in the cluster settings", "rules", n)
	}
	return c, nil
}

// legacyJournal reads the checkpoint of releases with a single configuration
// writer, if there is one: its committed snapshot, which the peer holds too,
// seeds the ledger, and the writer keeps the router's ingress.
func legacyJournal(path string, current config.RuleSet) (Seed, error) {
	seed := Seed{State: current}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return seed, nil
	}
	if err != nil {
		return seed, err
	}
	var env struct {
		Checksum string          `json:"checksum"`
		State    json.RawMessage `json:"state"`
	}
	if err = json.Unmarshal(b, &env); err != nil {
		return seed, err
	}
	if digestOf(env.State) != env.Checksum {
		return seed, errors.New("checksum mismatch")
	}
	var old struct {
		Paired    bool            `json:"paired"`
		Writer    string          `json:"writer"`
		Epoch     int64           `json:"epoch"`
		Claiming  bool            `json:"claiming"`
		Committed json.RawMessage `json:"committed"`
	}
	if err = json.Unmarshal(env.State, &old); err != nil {
		return seed, err
	}
	var version struct {
		Revision    int64 `json:"revision"`
		WriterEpoch int64 `json:"writerEpoch"`
	}
	_ = json.Unmarshal(old.Committed, &version)
	state, err := config.ParseRuleSet(old.Committed)
	if err != nil {
		return seed, err
	}
	state.ClusterID = current.ClusterID
	// Snapshots were ordered by writer epoch, then revision within it.
	seed = Seed{State: state, Version: version.WriterEpoch<<24 | max(version.Revision, 1)}
	if old.Paired && old.Epoch > 0 {
		seed.Traffic = Traffic{Owner: old.Writer, Epoch: old.Epoch, Claiming: old.Claiming}
	}
	return seed, nil
}

// wake runs both loops now, e.g. after a local edit or a merge.
func (c *Controller) wake() {
	for _, ch := range []chan struct{}{c.kick, c.nudge} {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ready reports whether this node's listeners are bound for its current
// shared state.
func (c *Controller) ready() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.prepared != "" && c.prepared == c.store.Rules().Snapshot().Checksum
}

func (c *Controller) peerState() PeerState {
	snap := c.store.Rules().Snapshot()
	out := PeerState{NodeID: c.node, Digest: c.ledger.Digest(), Checksum: snap.Checksum, Revision: snap.Revision, Ready: c.ready(), Serving: c.mgr.Serving(), Traffic: c.ledger.Traffic()}
	if c.usage != nil {
		out.Usage = c.usage.Local()
	}
	return out
}

func (c *Controller) Status() Status {
	c.mu.RLock()
	link, syncErr, lastSync := c.link, c.syncErr, c.lastSync
	in, ingressErr, readyErr := c.ingress, c.ingressErr, c.readyErr
	var peer *PeerState
	if c.peerInfo != nil {
		p := *c.peerInfo
		peer = &p
	}
	c.mu.RUnlock()
	t := c.ledger.Traffic()
	digest := c.ledger.Digest()
	snap := c.store.Rules().Snapshot()
	out := Status{Enabled: true, NodeID: c.node, PeerID: c.cfg.PeerID, ClusterID: c.cfg.ID, Mode: c.cfg.Mode, Serving: c.mgr.Serving(), Ready: c.ready(), Ingress: in, Peer: PeerStatus{State: link}, Issues: []Issue{}}
	online := link == "online" && peer != nil
	add := func(code, msg string) { out.Issues = append(out.Issues, Issue{code, msg}) }
	if c.cfg.Failover() {
		out.Primary = c.cfg.Primary
		out.Role = "backup"
		if t.Epoch > 0 && t.Owner == c.node {
			out.Role = "primary"
		}
		if online {
			out.Peer.Role = "backup"
			if t.Epoch > 0 && t.Owner == c.cfg.PeerID {
				out.Peer.Role = "primary"
			}
		}
		if t.Owner == c.node && t.Claiming && in.State == "observed" && in.Owner != c.node {
			out.Ingress.State = "switching"
		}
	} else {
		out.Role = "active"
		if online {
			out.Peer.Role = "active"
		}
	}
	if online {
		out.Peer.Ready, out.Peer.Serving = peer.Ready, peer.Serving
	}
	switch {
	case link == "error":
		out.Sync = "error"
	case !online:
		out.Sync = "offline"
	case peer.Digest == digest:
		out.Sync = "synced"
	default:
		out.Sync = "syncing"
	}

	switch link {
	case "offline":
		add("peer_offline", syncErr)
	case "error":
		add("peer_error", syncErr)
	case "online":
		if syncErr != "" {
			add("sync_error", syncErr)
		}
	}
	if !out.Ready {
		add("not_ready", readyErr)
	}
	if online && !out.Peer.Ready {
		add("peer_not_ready", "")
	}
	if c.cfg.Failover() {
		switch {
		case in.State == "unavailable":
			add("router_unavailable", ingressErr)
		case ingressErr != "":
			add("ingress_error", ingressErr)
		}
		if in.State == "observed" && in.Owner == "" {
			add("ingress_unknown", in.Address)
		}
		if t.Owner == c.node && !t.Claiming && in.State == "observed" && in.Owner == c.cfg.PeerID {
			add("ingress_elsewhere", "")
		}
	}
	out.Issues = append(out.Issues, NodeIssues(c.store, c.mgr)...)

	out.Details = Details{Revision: snap.Revision, Checksum: snap.Checksum, Digest: digest, Epoch: t.Epoch, LastSync: lastSync}
	if peer != nil {
		out.Details.PeerChecksum, out.Details.PeerDigest, out.Details.PeerEpoch = peer.Checksum, peer.Digest, peer.Traffic.Epoch
	}
	return out
}

// NodeIssues reports what needs attention on any node, clustered or not:
// rules that cannot run on some node, and overrides of earlier releases
// that no longer apply.
func NodeIssues(store *config.Store, mgr *gateway.Manager) []Issue {
	var out []Issue
	for _, p := range mgr.Problems() {
		out = append(out, Issue{"rule_problem", p})
	}
	if o := store.Local().Node.RuleOverrides; len(o) > 0 {
		ids := make([]string, 0, len(o))
		for id := range o {
			ids = append(ids, string(id))
		}
		slices.Sort(ids)
		out = append(out, Issue{"legacy_overrides", strings.Join(ids, ", ")})
	}
	return out
}

// materialize installs the ledger's shared state as this node's rule set.
// Callers hold c.apply.
func (c *Controller) materialize() error {
	view := c.ledger.View()
	if c.store.Rules().Snapshot().Checksum != view.Checksum {
		return c.mgr.RestoreRules(view)
	}
	return nil
}

// refresh installs the shared state and binds its listeners. In failover
// mode they stay behind the closed gate until the router points here. The
// node is ready when every active rule that runs here is bound and, in
// failover mode, listens where the router sends traffic; a rule that cannot
// bind is reported but never stops the others.
func (c *Controller) refresh() error {
	c.apply.Lock()
	defer c.apply.Unlock()
	errs := []error{c.materialize(), c.mgr.Prepare()}
	if c.cfg.Failover() {
		errs = append(errs, c.mgr.ValidateIngress(c.cfg.Address))
	}
	err := errors.Join(errs...)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prepared, c.readyErr = c.store.Rules().Snapshot().Checksum, ""
	if err != nil {
		c.prepared, c.readyErr = "", err.Error()
	}
	return err
}

// merge adds the peer's entries and applies the result; delivered is set
// when the peer answered an exchange this node started.
func (c *Controller) merge(entries map[string]Entry, delivered time.Time) error {
	changed, err := c.ledger.Merge(entries, delivered)
	if err != nil {
		return err
	}
	now := c.now()
	c.mu.Lock()
	c.lastSync = &now
	c.mu.Unlock()
	if changed {
		c.apply.Lock()
		err = c.materialize()
		c.apply.Unlock()
		c.wake()
	}
	return err
}

// exchangeEntries sends all entries to the peer, which merges them and
// answers with all of its own.
func (c *Controller) exchangeEntries(ctx context.Context) error {
	c.exchange.Lock()
	defer c.exchange.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, PeerTimeout)
	defer cancel()
	sent := c.ledger.now()
	out, err := c.peer.Call(callCtx, "sync", PeerRequest{Entries: c.ledger.Entries()})
	if err != nil {
		return err
	}
	if out.State != nil {
		c.recordPeer(out.State)
	}
	return c.merge(out.Entries, sent)
}

// SyncStep exchanges state with the peer, merges the shared state when the
// nodes differ, and keeps the local listeners ready.
func (c *Controller) SyncStep(ctx context.Context) error {
	st, err := c.heartbeat(ctx)
	// The first contact always exchanges, so a node knows it holds the
	// peer's state before it may ever take over.
	if err == nil && (st.Digest != c.ledger.Digest() || !c.ledger.Synced()) {
		err = c.exchangeEntries(ctx)
		if err != nil {
			c.mu.Lock()
			c.syncErr = err.Error()
			c.mu.Unlock()
		}
	}
	if st != nil {
		c.handBack(*st)
	}
	// Readiness errors are reported separately; they are not sync failures.
	_ = c.refresh()
	return err
}

// heartbeat tells the peer this node's state and records the peer's.
// Errors that prove the peer is up but misconfigured never count towards
// takeover.
func (c *Controller) heartbeat(ctx context.Context) (*PeerState, error) {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	st := c.peerState()
	out, err := c.peer.Call(probe, "heartbeat", PeerRequest{State: &st})
	cancel()
	if err == nil && (out.State == nil || out.State.NodeID != c.cfg.PeerID) {
		err = &PeerFault{"peer omitted its state"}
	}
	if err != nil {
		now := c.now()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.peerFault = isFault(err)
		c.unhealthySince = time.Time{}
		if c.peerFault {
			c.offlineSince = time.Time{}
			c.link = "error"
		} else {
			if c.offlineSince.IsZero() {
				c.offlineSince = now
			}
			c.link = "offline"
		}
		c.syncErr = err.Error()
		return nil, err
	}
	c.recordPeer(out.State)
	return out.State, nil
}

// hear handles a heartbeat the peer sent.
func (c *Controller) hear(st PeerState) {
	if st.NodeID != c.cfg.PeerID {
		return
	}
	c.recordPeer(&st)
	if st.Digest != c.ledger.Digest() {
		c.wake()
	}
}

// recordPeer notes that the peer is up, its health, quota usage and traffic
// owner.
func (c *Controller) recordPeer(st *PeerState) {
	now := c.now()
	c.mu.Lock()
	c.peerInfo = st
	c.offlineSince = time.Time{}
	c.peerFault = false
	// The owner is unhealthy when it holds our shared state but cannot
	// forward it. Differing digests mean a merge is under way.
	if st.Traffic.Epoch > 0 && st.Traffic.Owner == st.NodeID && st.Digest == c.ledger.Digest() && !st.Ready {
		if c.unhealthySince.IsZero() {
			c.unhealthySince = now
		}
	} else {
		c.unhealthySince = time.Time{}
	}
	if c.link != "online" {
		c.syncErr = ""
	}
	c.link = "online"
	c.mu.Unlock()
	if c.usage != nil {
		c.usage.SetPeer(st.Usage)
	}
	c.adopt(st.Traffic)
}

// adopt follows the peer's traffic owner when it is newer: a higher epoch,
// or for equal epochs the lower node ID, so both nodes settle on the same.
func (c *Controller) adopt(peer Traffic) {
	if !c.cfg.Failover() || peer.Epoch == 0 {
		return
	}
	adopted := false
	_ = c.updateTraffic(func(t *Traffic) bool {
		if peer.Epoch < t.Epoch || peer.Epoch == t.Epoch && (peer.Owner == t.Owner || peer.Owner > t.Owner) {
			return false
		}
		// A node handed the role claims ingress, which also confirms a
		// router that already points here.
		*t = Traffic{Owner: peer.Owner, Epoch: peer.Epoch, Claiming: peer.Owner == c.node}
		adopted = true
		return true
	})
	if adopted {
		c.resetClaim()
		c.wake()
	}
}

func isFault(err error) bool {
	var fault *PeerFault
	var refused *RefusedError
	return errors.As(err, &fault) || errors.As(err, &refused)
}

// updateTraffic changes the traffic owner atomically; fn reports whether it
// changed anything.
func (c *Controller) updateTraffic(fn func(*Traffic) bool) error {
	c.owner.Lock()
	defer c.owner.Unlock()
	t := c.ledger.Traffic()
	if !fn(&t) {
		return nil
	}
	return c.ledger.SetTraffic(t)
}

// handBack passes ownership to the peer when the router was pointed at it
// from outside while both nodes hold the same state, instead of taking the
// traffic back.
func (c *Controller) handBack(st PeerState) {
	if !c.cfg.Failover() {
		return
	}
	c.mu.RLock()
	in := c.ingress
	c.mu.RUnlock()
	if in.State != "observed" || in.Owner != c.cfg.PeerID || !st.Ready || st.Digest != c.ledger.Digest() {
		return
	}
	changed := false
	_ = c.updateTraffic(func(t *Traffic) bool {
		if t.Epoch == 0 || t.Owner != c.node || t.Claiming {
			return false
		}
		*t = Traffic{Owner: c.cfg.PeerID, Epoch: t.Epoch + 1}
		changed = true
		return true
	})
	if changed {
		slog.Info("the router points at the peer; it is now the primary", "peer", c.cfg.PeerID)
		c.wake()
	}
}

// TrafficStep follows the router. Its DNAT destination is the only arbiter of
// who forwards: the gate opens exactly while the router points here. When
// the router cannot be read the last observed role stands, so a router API
// outage never interrupts forwarding. The owner points the router at itself
// when it has to; a backup takes over from a failed owner. In active mode
// both nodes forward all the time.
func (c *Controller) TrafficStep(ctx context.Context) error {
	if !c.cfg.Failover() {
		c.mgr.SetServing(true)
		return nil
	}
	c.traffic.Lock()
	defer c.traffic.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, RouterTimeout)
	in, err := c.upstream.Read(readCtx)
	cancel()
	if err != nil {
		c.mu.Lock()
		c.ingress.State = "unavailable"
		c.ingressErr = err.Error()
		c.mu.Unlock()
		return err
	}
	mine := in.Address == c.cfg.Address
	c.mgr.SetServing(mine)
	c.observe(in.Address)
	t := c.ledger.Traffic()
	switch {
	case t.Epoch == 0:
		err = c.settle(ctx, in, mine)
	case t.Owner == c.node && t.Claiming:
		err = c.claim(ctx, in, mine)
	case t.Owner == c.node && c.ownerOf(in.Address) == "":
		// The router points at neither node, e.g. after a reset: take it back
		// rather than leave the cluster without traffic.
		if err = c.updateTraffic(func(t *Traffic) bool {
			if t.Owner != c.node || t.Claiming {
				return false
			}
			t.Claiming = true
			return true
		}); err == nil {
			c.resetClaim()
			err = c.claim(ctx, in, mine)
		}
	case t.Owner != c.node && c.ready() && c.takeoverDue(ctx):
		err = c.takeover(ctx, in, mine)
	}
	c.mu.Lock()
	c.ingressErr = ""
	if err != nil {
		c.ingressErr = err.Error()
	}
	c.mu.Unlock()
	return err
}

func (c *Controller) ownerOf(address string) string {
	switch address {
	case c.cfg.Address:
		return c.node
	case c.cfg.PeerAddress:
		return c.cfg.PeerID
	}
	return ""
}

func (c *Controller) observe(address string) {
	c.mu.Lock()
	c.ingress = IngressStatus{State: "observed", Owner: c.ownerOf(address), Address: address}
	c.mu.Unlock()
}

// settle picks the first owner: the node the router already points at, else
// the configured primary, or this node if the primary is away.
func (c *Controller) settle(ctx context.Context, in Ingress, mine bool) error {
	if owner := c.ownerOf(in.Address); owner != "" {
		return c.updateTraffic(func(t *Traffic) bool {
			if t.Epoch != 0 {
				return false
			}
			*t = Traffic{Owner: owner, Epoch: 1}
			return true
		})
	}
	if c.cfg.Primary == c.node {
		if err := c.updateTraffic(func(t *Traffic) bool {
			if t.Epoch != 0 {
				return false
			}
			*t = Traffic{Owner: c.node, Epoch: 1, Claiming: true}
			return true
		}); err != nil {
			return err
		}
		c.resetClaim()
		return c.claim(ctx, in, mine)
	}
	if c.ready() && c.takeoverDue(ctx) {
		return c.takeover(ctx, in, mine)
	}
	return nil
}

// takeoverDue decides whether this backup should replace the owner, or the
// primary before any owner was chosen. Only a backup takes over, and an owner
// that lost ingress while cut off stays owner in its own view until it
// hears from the peer and follows it, so two nodes that cannot see each other
// never pass ingress back and forth. A node that never held the peer's state
// does not take over at all.
func (c *Controller) takeoverDue(ctx context.Context) bool {
	if !c.ledger.Synced() {
		return false
	}
	c.mu.RLock()
	offline, unhealthy, fault := c.offlineSince, c.unhealthySince, c.peerFault
	c.mu.RUnlock()
	wait := time.Duration(c.cfg.FailoverAfter) * time.Second
	now := c.now()
	switch {
	case fault:
		return false
	case !offline.IsZero() && now.Sub(offline) >= wait:
		// Repeat a direct probe right before acting on an aged observation.
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		st := c.peerState()
		_, err := c.peer.Call(probe, "heartbeat", PeerRequest{State: &st})
		return err != nil && !isFault(err)
	case !unhealthy.IsZero() && now.Sub(unhealthy) >= wait:
		return true
	}
	return false
}

// takeover makes this backup the owner at a new epoch, which the old owner
// follows once it hears of it, then points the router here.
func (c *Controller) takeover(ctx context.Context, in Ingress, mine bool) error {
	if err := c.updateTraffic(func(t *Traffic) bool {
		if t.Epoch > 0 && t.Owner == c.node {
			return false
		}
		*t = Traffic{Owner: c.node, Epoch: t.Epoch + 1, Claiming: true}
		return true
	}); err != nil {
		return err
	}
	slog.Warn("taking over ingress from the peer", "peer", c.cfg.PeerID)
	c.resetClaim()
	return c.claim(ctx, in, mine)
}

func (c *Controller) resetClaim() {
	c.mu.Lock()
	c.switchHold, c.claimTries = time.Time{}, 0
	c.mu.Unlock()
}

// claimed ends the claim of the current owner role.
func (c *Controller) claimed() error {
	return c.updateTraffic(func(t *Traffic) bool {
		if t.Owner != c.node || !t.Claiming {
			return false
		}
		t.Claiming = false
		return true
	})
}

// claim points the router at this owner. A switch whose outcome is
// uncertain is not repeated until OpenWrt's rollback window has passed; the
// router then shows whether it stuck. Router already pointing here at the
// first look may stem from such a switch before a restart, so that is held
// for one window too.
func (c *Controller) claim(ctx context.Context, in Ingress, mine bool) error {
	now := c.now()
	c.mu.Lock()
	if mine && c.switchHold.IsZero() {
		c.switchHold = now.Add(RollbackWindow)
	}
	hold, tries := c.switchHold, c.claimTries
	c.mu.Unlock()
	if now.Before(hold) {
		return nil
	}
	if mine {
		c.resetClaim()
		return c.claimed()
	}
	if tries >= maxClaimTries {
		return errors.New("the router keeps returning to the peer; check the node link and the router, then switch over again")
	}
	// Bind again right before switching: the router must never point at
	// listeners that are not ready.
	if err := c.refresh(); err != nil {
		return fmt.Errorf("this node is not ready to forward: %w", err)
	}
	// The peer may have taken over meanwhile; its heartbeat says so.
	if t := c.ledger.Traffic(); t.Owner != c.node || !t.Claiming {
		return nil
	}
	switchCtx, cancel := context.WithTimeout(ctx, RouterTimeout)
	err := c.upstream.Switch(switchCtx, in, c.cfg.Address)
	cancel()
	if errors.Is(err, ErrSwitchUncertain) {
		c.mu.Lock()
		c.switchHold = now.Add(RollbackWindow)
		c.claimTries++
		c.mu.Unlock()
	}
	if err != nil {
		return err
	}
	c.mgr.SetServing(true)
	c.observe(c.cfg.Address)
	c.resetClaim()
	return c.claimed()
}

// becomeOwner makes this node the owner that claims the router, on its own
// operator's or the peer's request.
func (c *Controller) becomeOwner() error {
	if !c.cfg.Failover() {
		return &RefusedError{"active mode has no traffic owner"}
	}
	if err := c.refresh(); err != nil {
		return &RefusedError{"node " + c.node + " is not ready to forward: " + err.Error()}
	}
	if err := c.updateTraffic(func(t *Traffic) bool {
		if t.Epoch > 0 && t.Owner == c.node {
			t.Claiming = true
		} else {
			*t = Traffic{Owner: c.node, Epoch: t.Epoch + 1, Claiming: true}
		}
		return true
	}); err != nil {
		return err
	}
	c.resetClaim()
	c.wake()
	return nil
}

// Switchover makes target, this node or its peer, the primary, which then
// points the router at itself. With the peer offline, switching to this node
// is a manual takeover; the router decides who forwards either way.
func (c *Controller) Switchover(ctx context.Context, target string) error {
	if !c.cfg.Failover() {
		return &RefusedError{"switching over applies to failover mode only"}
	}
	st, perr := c.heartbeat(ctx)
	if perr == nil && st.Digest != c.ledger.Digest() {
		if err := c.exchangeEntries(ctx); err != nil {
			return fmt.Errorf("the nodes could not exchange their shared state: %w", err)
		}
	}
	switch target {
	case c.node:
		if err := c.becomeOwner(); err != nil {
			return err
		}
		if perr == nil {
			// Tell the peer right away rather than at its next heartbeat.
			_, _ = c.heartbeat(ctx)
		}
		return c.TrafficStep(ctx)
	case c.cfg.PeerID:
		if perr != nil {
			return fmt.Errorf("the peer must be online to switch over to it: %w", perr)
		}
		callCtx, cancel := context.WithTimeout(ctx, PeerTimeout)
		defer cancel()
		if _, err := c.peer.Call(callCtx, "claim", PeerRequest{}); err != nil {
			return err
		}
		_, _ = c.heartbeat(ctx)
		return nil
	}
	return fmt.Errorf("unknown node %q", target)
}

func (c *Controller) Close() {
	c.closeOnce.Do(func() {
		if c.server != nil {
			_ = c.server.Close()
		}
		c.release()
	})
}

func (c *Controller) Run(ctx context.Context) {
	defer c.Close()
	// Bind the listeners before the first heartbeat, which may wait for an
	// absent peer.
	_ = c.refresh()
	interval := time.Duration(c.cfg.PollInterval) * time.Second
	var wg sync.WaitGroup
	loop := func(fn func(context.Context) error, kick <-chan struct{}) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(interval)
			defer tick.Stop()
			for {
				_ = fn(ctx)
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				case <-kick:
				}
			}
		}()
	}
	loop(c.SyncStep, c.kick)
	loop(c.TrafficStep, c.nudge)
	<-ctx.Done()
	c.mgr.SetServing(false)
	wg.Wait()
}

// Snapshot returns the shared state, for export.
func (c *Controller) Snapshot() config.RuleSet { return c.store.Rules().Snapshot() }
