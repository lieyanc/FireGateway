package ha

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lieyanc/FireGateway/internal/config"
	"github.com/lieyanc/FireGateway/internal/events"
	"github.com/lieyanc/FireGateway/internal/gateway"
)

type fakeRouter struct {
	mu       sync.Mutex
	address  string
	switches int
}

func (r *fakeRouter) Read(context.Context) (Ingress, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Ingress{Address: r.address}, nil
}

func (r *fakeRouter) Switch(_ context.Context, _ Ingress, address string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.address = address
	r.switches++
	return nil
}

func (r *fakeRouter) at() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.address
}

func (r *fakeRouter) set(address string) {
	r.mu.Lock()
	r.address = address
	r.mu.Unlock()
}

// memPeer delivers node requests straight to the peer's handler.
type memPeer struct {
	mu     sync.Mutex
	from   string
	target *Controller
	down   bool
}

func (p *memPeer) setDown(down bool) {
	p.mu.Lock()
	p.down = down
	p.mu.Unlock()
}

func (p *memPeer) Call(_ context.Context, method string, req PeerRequest) (PeerResponse, error) {
	p.mu.Lock()
	down, target := p.down, p.target
	p.mu.Unlock()
	if down {
		return PeerResponse{}, errors.New("peer connection failed: connection refused")
	}
	req.Protocol, req.ClusterID, req.NodeID, req.Receiver, req.Method = Protocol, target.cfg.ID, p.from, target.node, method
	req.Topology = topology(target.cfg, target.node)
	body, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	target.peerHandler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1", bytes.NewReader(body)))
	if rec.Code != 200 {
		return PeerResponse{}, &PeerFault{rec.Body.String()}
	}
	var out PeerResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		return out, &PeerFault{"invalid peer response"}
	}
	if out.Error != "" {
		if out.Code == "refused" {
			return out, &RefusedError{out.Error}
		}
		return out, &PeerFault{out.Error}
	}
	return out, nil
}

type testNode struct {
	c    *Controller
	mgr  *gateway.Manager
	link *memPeer
}

type pair struct {
	a, b   testNode
	router *fakeRouter
	clock  *clockAt
}

func newFailoverPair(t *testing.T, rules ...config.Rule) *pair {
	t.Helper()
	p := &pair{router: &fakeRouter{address: "10.0.0.9"}, clock: &clockAt{time.Unix(1_700_000_000, 0)}}
	make := func(id, peer, ip, peerIP string) testNode {
		cfg := config.Default()
		cfg.Node.ID = id
		cfg.Cluster = &config.ClusterConfig{ID: "pair", PeerID: peer, Mode: config.ModeFailover, Primary: "a", PeerPort: 9091,
			PeerToken: strings.Repeat("pair-test-token-", 3), Address: ip, PeerAddress: peerIP, RouterURL: "http://router/ubus",
			Username: "u", Password: "p", Redirects: []string{"dmz"}, PollInterval: 2, FailoverAfter: 10}
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		raw, _ := json.Marshal(cfg)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if len(rules) > 0 {
			seed := config.NewRuleSet("pair", 1, rules, nil, nil)
			b, _ := json.Marshal(seed)
			if err := os.WriteFile(filepath.Join(dir, "rules.json"), b, 0600); err != nil {
				t.Fatal(err)
			}
		}
		store, _, err := config.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		mgr := gateway.New(store, events.NewBroker())
		mgr.Start()
		link := &memPeer{from: id}
		c, err := NewController(store, mgr, p.router, link)
		if err != nil {
			t.Fatal(err)
		}
		c.now = p.clock.now
		t.Cleanup(func() { mgr.Stop(); c.Close() })
		return testNode{c, mgr, link}
	}
	p.a = make("a", "b", "127.0.0.1", "127.0.0.2")
	p.b = make("b", "a", "127.0.0.2", "127.0.0.1")
	p.a.link.target, p.b.link.target = p.b.c, p.a.c
	return p
}

func (p *pair) step(t *testing.T, nodes ...testNode) {
	t.Helper()
	ctx := context.Background()
	for _, n := range nodes {
		_ = n.c.SyncStep(ctx)
		_ = n.c.TrafficStep(ctx)
	}
}

func role(n testNode) string { return n.c.Status().Role }

func TestPrimaryClaimsFirstAndBackupTakesOver(t *testing.T) {
	p := newFailoverPair(t)
	p.step(t, p.a, p.b)
	if p.router.at() != "127.0.0.1" || role(p.a) != "primary" || role(p.b) != "backup" {
		t.Fatalf("first claim: router %s, a %s, b %s", p.router.at(), role(p.a), role(p.b))
	}
	if !p.a.mgr.Serving() || p.b.mgr.Serving() {
		t.Fatal("gates do not follow the router")
	}
	// The primary goes away: the backup waits failoverAfter, then takes over.
	p.b.link.setDown(true)
	p.a.link.setDown(true)
	p.step(t, p.b)
	if p.router.at() != "127.0.0.1" {
		t.Fatal("took over without waiting")
	}
	p.clock.step(11 * time.Second)
	p.step(t, p.b)
	if p.router.at() != "127.0.0.2" || role(p.b) != "primary" || !p.b.mgr.Serving() {
		t.Fatalf("takeover: router %s, b %s", p.router.at(), role(p.b))
	}
	// The old primary, cut off, stops forwarding but never claims back.
	p.step(t, p.a)
	if p.a.mgr.Serving() || p.router.at() != "127.0.0.2" {
		t.Fatal("the old primary took the router back")
	}
	if !hasIssue(p.a.c.Status(), "ingress_elsewhere") {
		t.Fatalf("issues: %+v", p.a.c.Status().Issues)
	}
	// Back in touch, it follows the newer owner.
	p.a.link.setDown(false)
	p.b.link.setDown(false)
	p.step(t, p.a, p.b)
	if role(p.a) != "backup" || role(p.b) != "primary" || p.a.c.Status().Details.Epoch != 2 {
		t.Fatalf("after recovery: a %s, b %s", role(p.a), role(p.b))
	}
	p.clock.step(time.Minute)
	p.step(t, p.a, p.b)
	if p.router.at() != "127.0.0.2" || p.router.switches != 2 {
		t.Fatalf("ingress moved again: %s after %d switches", p.router.at(), p.router.switches)
	}
}

func hasIssue(s Status, code string) bool {
	for _, i := range s.Issues {
		if i.Code == code {
			return true
		}
	}
	return false
}

func TestNodeWithoutThePeersStateNeverTakesOver(t *testing.T) {
	p := newFailoverPair(t)
	p.router.set("127.0.0.1")
	p.a.link.setDown(true)
	p.b.link.setDown(true)
	p.step(t, p.b)
	p.clock.step(time.Minute)
	p.step(t, p.b)
	if p.router.at() != "127.0.0.1" || role(p.b) != "backup" {
		t.Fatal("a node that never met its peer took over")
	}
}

func TestSwitchoverFromEitherNode(t *testing.T) {
	p := newFailoverPair(t)
	p.step(t, p.a, p.b)
	ctx := context.Background()
	if err := p.a.c.Switchover(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	p.step(t, p.b, p.a)
	if p.router.at() != "127.0.0.2" || role(p.b) != "primary" || role(p.a) != "backup" {
		t.Fatalf("switch to peer: router %s, a %s, b %s", p.router.at(), role(p.a), role(p.b))
	}
	if err := p.a.c.Switchover(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	p.step(t, p.b, p.a)
	if p.router.at() != "127.0.0.1" || role(p.a) != "primary" || role(p.b) != "backup" {
		t.Fatalf("switch to self: router %s, a %s, b %s", p.router.at(), role(p.a), role(p.b))
	}
	if err := p.a.c.Switchover(ctx, "c"); err == nil {
		t.Fatal("switched to an unknown node")
	}
}

func TestOwnerHandsOverWhenTheRouterWasMovedOutside(t *testing.T) {
	p := newFailoverPair(t)
	p.step(t, p.a, p.b)
	p.router.set("127.0.0.2")
	p.step(t, p.a, p.b)
	p.clock.step(time.Minute)
	p.step(t, p.a, p.b)
	if role(p.b) != "primary" || role(p.a) != "backup" || !p.b.mgr.Serving() || p.router.switches != 1 {
		t.Fatalf("hand over: a %s, b %s, switches %d", role(p.a), role(p.b), p.router.switches)
	}
	if hasIssue(p.b.c.Status(), "ingress_error") {
		t.Fatalf("issues: %+v", p.b.c.Status().Issues)
	}
}

func TestBackupReplacesAnOwnerThatCannotForward(t *testing.T) {
	port := freeLoopbackPort(t)
	busy, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	rule := testRule("web", port)
	rule.LocalHost = "self"
	p := newFailoverPair(t, rule)
	p.router.set("127.0.0.1")
	p.step(t, p.a, p.b)
	if p.a.c.Status().Ready || !p.b.c.Status().Ready {
		t.Fatal("readiness does not reflect the occupied port")
	}
	p.clock.step(11 * time.Second)
	p.step(t, p.b)
	if p.router.at() != "127.0.0.2" || role(p.b) != "primary" {
		t.Fatalf("unhealthy owner kept ingress: router %s, b %s", p.router.at(), role(p.b))
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestLegacyJournalMigrates(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Node.ID = "a"
	cfg.Cluster = &config.ClusterConfig{ID: "pair", PeerID: "b", Mode: config.ModeFailover, Primary: "a", PeerPort: 9091,
		PeerToken: strings.Repeat("pair-test-token-", 3), Address: "127.0.0.1", PeerAddress: "127.0.0.2", RouterURL: "http://router/ubus",
		Username: "u", Password: "p", Redirects: []string{"dmz"}, PollInterval: 2, FailoverAfter: 10}
	raw, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	// The committed snapshot of the previous release, with its own checksum.
	type legacy struct {
		SchemaVersion int           `json:"schemaVersion"`
		ClusterID     string        `json:"clusterId"`
		Revision      int64         `json:"revision"`
		WriterEpoch   int64         `json:"writerEpoch"`
		WriterID      string        `json:"writerId"`
		Checksum      string        `json:"checksum"`
		Rules         []config.Rule `json:"rules"`
	}
	committed := legacy{SchemaVersion: 2, ClusterID: "pair", Revision: 7, WriterEpoch: 3, WriterID: "b", Rules: []config.Rule{testRule("1", 80)}}
	body, _ := json.Marshal(committed)
	committed.Checksum = digestOf(body)
	state, _ := json.Marshal(map[string]any{"format": 1, "nodeId": "a", "paired": true, "writer": "b", "epoch": 3, "committed": committed})
	journal, _ := json.Marshal(map[string]any{"checksum": digestOf(state), "state": json.RawMessage(state)})
	rulesPath := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(rulesPath+".ha.json", journal, 0600); err != nil {
		t.Fatal(err)
	}
	store, _, err := config.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mgr := gateway.New(store, events.NewBroker())
	c, err := NewController(store, mgr, &fakeRouter{}, &memPeer{from: "a", down: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if tr := c.ledger.Traffic(); tr.Owner != "b" || tr.Epoch != 3 {
		t.Fatalf("traffic owner: %+v", tr)
	}
	if got := store.Get().Forward; len(got) != 1 || got[0].ID != "1" {
		t.Fatalf("rules: %+v", got)
	}
	if _, err := os.Stat(rulesPath + ".ha.json.migrated"); err != nil {
		t.Fatal("old journal not archived")
	}
}

func TestOwnerReclaimsARouterPointingNowhere(t *testing.T) {
	p := newFailoverPair(t)
	p.step(t, p.a, p.b)
	p.router.set("10.0.0.9")
	p.step(t, p.a, p.b)
	p.clock.step(time.Minute)
	p.step(t, p.a, p.b)
	if p.router.at() != "127.0.0.1" || role(p.a) != "primary" || !p.a.mgr.Serving() {
		t.Fatalf("after a router reset: router %s, a %s", p.router.at(), role(p.a))
	}
}
