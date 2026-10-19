package gateway

import (
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lieyanc/FireGateway/internal/config"
	"github.com/lieyanc/FireGateway/internal/events"
)

func TestPreparedGateAndLocalServiceForwarding(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upstream.Close() })
	go func() {
		for {
			c, err := upstream.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	m, store := newManager(t)
	m.clustered = true
	if _, err := m.PutAlias(config.Alias{Name: "svc", Address: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	rule := tcpRule(freePort(t))
	rule.ID = "web"
	rule.TargetHost = "svc"
	rule.TargetPort = upstream.Addr().(*net.TCPAddr).Port
	if _, err := m.Create(Admin, rule); err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(rule.LocalPort))
	closed, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.SetDeadline(time.Now().Add(time.Second))
	_, _ = closed.Write([]byte("standby"))
	if n, _ := closed.Read(make([]byte, 16)); n != 0 {
		t.Fatal("standby forwarded traffic")
	}
	closed.Close()
	m.SetServing(true)
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	_, _ = c.Write([]byte("hello"))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("alias target not used: %q %v", buf, err)
	}
	if store.Get().Forward[0].TargetHost != "svc" {
		t.Fatal("shared target was modified")
	}
	// Closing the gate refuses new connections and lets established ones finish.
	m.SetServing(false)
	_, _ = c.Write([]byte("again"))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "again" {
		t.Fatalf("closing the gate broke an established connection: %v", err)
	}
	late, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	_ = late.SetDeadline(time.Now().Add(time.Second))
	_, _ = late.Write([]byte("late"))
	if n, _ := late.Read(buf); n != 0 {
		t.Fatal("closed gate forwarded a new connection")
	}
}

func TestPrepareKeepsHealthyRulesWhenOneCannotBind(t *testing.T) {
	m, _ := newManager(t)
	m.clustered = true
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })
	good, bad := tcpRule(freePort(t)), tcpRule(busy.Addr().(*net.TCPAddr).Port)
	good.ID, bad.ID = "good", "bad"
	good.LocalHost, bad.LocalHost = "127.0.0.1", "127.0.0.1"
	for _, r := range []config.Rule{good, bad} {
		if _, err := m.Create(Admin, r); err != nil {
			t.Fatal(err)
		}
	}
	err = m.Prepare()
	if err == nil || !strings.Contains(err.Error(), "rule bad") || strings.Contains(err.Error(), "rule good") {
		t.Fatalf("unexpected prepare result: %v", err)
	}
	if rn := m.Runner("good"); rn == nil || rn.Listeners() == 0 {
		t.Fatal("a failing rule tore down a healthy one")
	}
	busy.Close()
	if err = m.Prepare(); err != nil {
		t.Fatalf("prepare did not retry the freed port: %v", err)
	}
}

// newClusterManager runs node "a" of an active-mode pair whose peer "b" has
// the address 127.0.0.2.
func newClusterManager(t *testing.T) (*Manager, *config.Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	store, _, err := config.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	err = store.UpdateClusterConnection(func(c *config.ClusterConnection) error {
		*c = config.ClusterConnection{NodeID: "a", Cluster: &config.ClusterConfig{ID: "pair", PeerID: "b", Mode: config.ModeActive, PeerPort: 9091,
			PeerToken: strings.Repeat("test-only-secret", 3), Address: "127.0.0.1", PeerAddress: "127.0.0.2", PollInterval: 2}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if store, _, err = config.Open(path); err != nil {
		t.Fatal(err)
	}
	// Without a cluster controller, local writes need no replication.
	store.Rules().SetBackend(passThrough{})
	m := New(store, events.NewBroker())
	m.Start()
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	m.SetServing(true)
	t.Cleanup(m.Stop)
	return m, store
}

type passThrough struct{}

func (passThrough) Commit(_, next config.RuleSet) (config.RuleSet, error) { return next, nil }

func TestRulesRunWhereTheyListen(t *testing.T) {
	m, _ := newClusterManager(t)
	here, there := tcpRule(freePort(t)), tcpRule(freePort(t))
	here.ID, here.LocalHost, here.Status = "here", "self", config.StatusActive
	there.ID, there.LocalHost, there.Status = "there", "b", config.StatusActive
	for _, r := range []config.Rule{here, there} {
		if _, err := m.Create(Admin, r); err != nil {
			t.Fatal(err)
		}
	}
	if rt := m.Runtime(&here); rt.State != StateRunning {
		t.Fatalf("rule on self: %+v", rt)
	}
	if rt := m.Runtime(&there); rt.State != StateRemote || m.Runner("there") != nil || !strings.Contains(rt.Error, "node b") {
		t.Fatalf("rule on the peer's address: %+v", rt)
	}
	if err := m.Prepare(); err != nil {
		t.Fatalf("a rule of the peer made this node unready: %v", err)
	}
	// A wildcard rule on the same port collides with "there" on node b only.
	wild := tcpRule(there.LocalPort)
	wild.ID, wild.LocalHost = "wild", "0.0.0.0"
	if _, err := m.Create(Admin, wild); err == nil || !strings.Contains(err.Error(), "on node b") {
		t.Fatalf("conflict on the peer not reported: %v", err)
	}
}

func TestAliasChangeMovesRules(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip("no second loopback address:", err)
	}
	t.Cleanup(func() { upstream.Close() })
	go func() {
		for {
			c, err := upstream.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	m, _ := newManager(t)
	if _, err := m.PutAlias(config.Alias{Name: "svc", Address: "192.0.2.99"}); err != nil {
		t.Fatal(err)
	}
	rule := tcpRule(freePort(t))
	rule.TargetHost, rule.TargetPort = "svc", upstream.Addr().(*net.TCPAddr).Port
	created, err := m.Create(Admin, rule)
	if err != nil {
		t.Fatal(err)
	}
	rn := m.Runner(created.ID)
	if _, err := m.PutAlias(config.Alias{Name: "svc", Address: "127.0.0.2"}); err != nil {
		t.Fatal(err)
	}
	if m.Runner(created.ID) != rn {
		t.Fatal("a new target re-bound the listener")
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(rule.LocalPort)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = c.Write([]byte("moved"))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "moved" {
		t.Fatalf("rule still uses the old alias address: %v", err)
	}
	if err := m.DeleteAlias("svc"); err == nil {
		t.Fatal("deleted an alias a rule uses")
	}
}

func TestMergedProblemsDoNotBlockOtherEdits(t *testing.T) {
	m, store := newManager(t)
	port := freePort(t)
	a, b := tcpRule(port), tcpRule(port)
	a.ID, b.ID = "a", "b"
	a.Status, b.Status = config.StatusActive, config.StatusActive
	cur := store.Rules().Snapshot()
	merged := config.NewRuleSet(cur.ClusterID, 1, []config.Rule{a, b}, nil, nil)
	if err := m.RestoreRules(merged); err != nil {
		t.Fatal(err)
	}
	if p := m.Problems(); len(p) != 1 || !strings.Contains(p[0], "overlaps") {
		t.Fatalf("problems: %v", p)
	}
	if _, err := m.Create(Admin, tcpRule(freePort(t))); err != nil {
		t.Fatalf("an existing conflict blocked an unrelated edit: %v", err)
	}
	if err := m.Delete(Admin, "b"); err != nil || len(m.Problems()) != 0 {
		t.Fatalf("resolving the conflict: %v %v", err, m.Problems())
	}
}
