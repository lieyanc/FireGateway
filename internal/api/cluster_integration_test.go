package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lieyanc/FireGateway/internal/auth"
	"github.com/lieyanc/FireGateway/internal/config"
	"github.com/lieyanc/FireGateway/internal/events"
	"github.com/lieyanc/FireGateway/internal/gateway"
	"github.com/lieyanc/FireGateway/internal/ha"
	"github.com/lieyanc/FireGateway/internal/metrics"
)

type clusterNode struct {
	*harness
	ctrl *ha.Controller
}

// newPair starts two active-mode nodes that talk over the real, mutually
// authenticated node link on 127.0.0.1 and 127.0.0.2.
func newPair(t *testing.T) (a, b clusterNode) {
	t.Helper()
	link, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip("no second loopback address:", err)
	}
	port := link.Addr().(*net.TCPAddr).Port
	link.Close()
	makeNode := func(id, peer, ip, peerIP string) clusterNode {
		cfg := config.Default()
		cfg.Node.ID = id
		cfg.Cluster = &config.ClusterConfig{ID: "api-test", PeerID: peer, Mode: config.ModeActive, PeerPort: port, PeerToken: strings.Repeat("pair-test-token-", 3), Address: ip, PeerAddress: peerIP, PollInterval: 2}
		path := filepath.Join(t.TempDir(), "config.json")
		raw, _ := json.Marshal(cfg)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		store, _, err := config.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		broker := events.NewBroker()
		mgr := gateway.New(store, broker)
		mgr.Start()
		client, err := ha.NewPeerClient(*cfg.Cluster, id)
		if err != nil {
			t.Fatal(err)
		}
		ctrl, err := ha.NewController(store, mgr, nil, client)
		if err != nil {
			t.Fatal(err)
		}
		authSvc := auth.New(store)
		s := &Server{Deps: Deps{Store: store, Manager: mgr, Cluster: ctrl, Auth: authSvc, Broker: broker, Sampler: metrics.New(mgr, store, broker), Started: time.Now()}, boot: store.Get()}
		s.static = newStaticFS(fstest.MapFS{"index.html": {Data: []byte("app")}})
		if err := ctrl.Listen(); err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(s.routes())
		t.Cleanup(func() { ts.Close(); mgr.Stop(); ctrl.Close() })
		jar, _ := cookiejar.New(nil)
		return clusterNode{&harness{ts: ts, client: &http.Client{Jar: jar}, auth: authSvc, srv: s}, ctrl}
	}
	return makeNode("a", "b", "127.0.0.1", "127.0.0.2"), makeNode("b", "a", "127.0.0.2", "127.0.0.1")
}

// sync runs one sync step on each node, which merges whatever differs.
func sync(t *testing.T, nodes ...clusterNode) {
	t.Helper()
	for _, n := range nodes {
		if err := n.ctrl.SyncStep(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range nodes[1:] {
		if n.ctrl.Status().Details.Digest != nodes[0].ctrl.Status().Details.Digest {
			t.Fatal("nodes did not converge")
		}
	}
}

func ids(t *testing.T, n clusterNode) []string {
	t.Helper()
	code, out := n.do(t, "GET", "/api/rules", "")
	if code != 200 {
		t.Fatalf("list rules: %d %v", code, out)
	}
	var got []string
	for _, item := range out["items"].([]any) {
		got = append(got, item.(map[string]any)["id"].(string))
	}
	return got
}

func TestBothNodesWriteAndMerge(t *testing.T) {
	a, b := newPair(t)
	// Accounts set up on one node reach the other.
	a.setup(t)
	sync(t, a, b)
	if b.auth.SetupAvailable() {
		t.Fatal("the peer still offers first-time setup")
	}
	b.harness = b.login(t, "admin", "password123")
	if code, out := b.do(t, "POST", "/api/cluster/test-peer", ""); code != 200 || out["nodeId"] != "a" {
		t.Fatalf("peer probe over the node link: %d %v", code, out)
	}

	// Either node takes edits; they appear on the other.
	rule := `{"type":"tcp","status":"inactive","localPort":8080,"targetHost":"127.0.0.1","targetPort":3000}`
	if code, out := b.do(t, "POST", "/api/rules", rule); code != 201 || out["id"] != "1" {
		t.Fatalf("create on b: %d %v", code, out)
	}
	sync(t, b, a)
	if got := ids(t, a); len(got) != 1 || got[0] != "1" {
		t.Fatalf("a did not receive b's rule: %v", got)
	}

	// Rules created on both nodes while apart are both kept, even under the
	// same id; the younger one moves to a derived id.
	other := `{"type":"tcp","status":"inactive","localPort":8081,"targetHost":"127.0.0.1","targetPort":3001}`
	if code, out := a.do(t, "POST", "/api/rules", other); code != 201 || out["id"] != "2" {
		t.Fatalf("create on a: %d %v", code, out)
	}
	third := `{"type":"tcp","status":"inactive","localPort":8082,"targetHost":"127.0.0.1","targetPort":3002}`
	if code, out := b.do(t, "POST", "/api/rules", third); code != 201 || out["id"] != "2" {
		t.Fatalf("create on b: %d %v", code, out)
	}
	sync(t, a, b)
	got := ids(t, b)
	if len(got) != 3 || got[0] != "1" || got[1] != "2" || !strings.HasPrefix(got[2], "2-") {
		t.Fatalf("rules after a split: %v", got)
	}
	if _, out := b.do(t, "GET", "/api/rules/2", ""); out["localPort"] != float64(8081) {
		t.Fatal("the older rule lost its id")
	}

	// The later edit of the same rule wins on both nodes.
	if code, _ := a.do(t, "PUT", "/api/rules/1", strings.Replace(rule, "3000", "4000", 1)); code != 200 {
		t.Fatal("edit on a")
	}
	time.Sleep(2 * time.Millisecond)
	if code, _ := b.do(t, "PUT", "/api/rules/1", strings.Replace(rule, "3000", "5000", 1)); code != 200 {
		t.Fatal("edit on b")
	}
	sync(t, a, b)
	for _, n := range []clusterNode{a, b} {
		if _, out := n.do(t, "GET", "/api/rules/1", ""); out["targetPort"] != float64(5000) {
			t.Fatalf("the later edit did not win: %v", out["targetPort"])
		}
	}

	// A deletion reaches the peer.
	if code, _ := b.do(t, "DELETE", "/api/rules/"+got[2], ""); code != 204 {
		t.Fatal("delete on b")
	}
	sync(t, b, a)
	if got := ids(t, a); len(got) != 2 {
		t.Fatalf("deletion not merged: %v", got)
	}

	// An alias defined on one node resolves rules written on the other.
	if code, out := b.do(t, "PUT", "/api/aliases/app", `{"address":"self","nodes":{"b":"192.0.2.20"}}`); code != 200 {
		t.Fatalf("alias: %d %v", code, out)
	}
	sync(t, b, a)
	if code, out := a.do(t, "PUT", "/api/rules/2", strings.Replace(other, `"127.0.0.1"`, `"app"`, 1)); code != 200 {
		t.Fatalf("rule with alias: %d %v", code, out)
	}
	sync(t, a, b)
	_, out := a.do(t, "GET", "/api/aliases", "")
	item := out["items"].([]any)[0].(map[string]any)
	resolved := item["resolved"].(map[string]any)
	if resolved["a"] != "127.0.0.1" || resolved["b"] != "192.0.2.20" || item["usedBy"] != `rule "2"` {
		t.Fatalf("alias view: %v", item)
	}
	if code, _ := b.do(t, "DELETE", "/api/aliases/app", ""); code != 409 {
		t.Fatal("deleted an alias in use")
	}

	// Tenants and members created on one node log in on the other.
	if code, out := b.do(t, "POST", "/api/tenants", `{"id":"team1","name":"Team 1","portRanges":[[20000,20099]]}`); code != 201 {
		t.Fatalf("tenant: %d %v", code, out)
	}
	if code, out := b.do(t, "POST", "/api/users", `{"username":"alice","password":"password123","tenantId":"team1"}`); code != 201 {
		t.Fatalf("user: %d %v", code, out)
	}
	sync(t, b, a)
	alice := a.login(t, "alice", "password123")
	if _, out := alice.do(t, "GET", "/api/aliases", ""); out["items"].([]any)[0].(map[string]any)["address"] != nil || out["nodes"].([]any)[1].(map[string]any)["address"] != nil {
		t.Fatalf("members see addresses: %v", out)
	}
	if code, out := alice.do(t, "POST", "/api/rules", tcpRule("20001")); code != 201 || out["owner"] != "team1" {
		t.Fatalf("member write: %d %v", code, out)
	}

	// Imports work on any node.
	if code, out := b.do(t, "POST", "/api/rules/import", `{"mode":"merge","forward":[{"id":"imported","type":"udp","status":"inactive","localPort":5353,"targetHost":"127.0.0.1","targetPort":53}]}`); code != 200 {
		t.Fatalf("import on b: %d %v", code, out)
	}
	sync(t, b, a)
	if code, _ := a.do(t, "GET", "/api/rules/imported", ""); code != 200 {
		t.Fatal("import did not reach a")
	}

	// An edit based on a list that changed meanwhile is refused.
	stale := a.ruleVersion(t)
	if code, _ := b.do(t, "DELETE", "/api/rules/imported", ""); code != 204 {
		t.Fatal("delete on b")
	}
	sync(t, b, a)
	if code, _ := a.do(t, "PUT", "/api/rules/2", other, "If-Match", stale); code != 409 {
		t.Fatalf("stale version accepted: %d", code)
	}

	st := a.ctrl.Status()
	if st.Mode != "active" || st.Role != "active" || st.Sync != "synced" || !st.Serving || st.Peer.Role != "active" {
		t.Fatalf("status: %+v", st)
	}
	// Node-to-node calls are not reachable through the management API.
	if code, _ := b.do(t, "POST", "/v1", `{"protocol":5}`); code == 200 {
		t.Fatal("management API serves the node link")
	}
}
