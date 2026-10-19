package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitMigrationAndPrivateNodeSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"auth":{"username":"admin","passwordHash":"private"},"forward":[{"id":"web","type":"tcp","status":"active","localHost":"0.0.0.0","localPort":8080,"targetHost":"127.0.0.1","targetPort":3000}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), `"forward"`) {
		t.Fatal("legacy rules still stored with node secrets")
	}
	b, _ = os.ReadFile(s.Rules().Path())
	if strings.Contains(string(b), "private") || strings.Contains(string(b), "passwordHash") {
		t.Fatal("secrets leaked into shared rules")
	}
	if !strings.Contains(string(b), `"web"`) {
		t.Fatal("migration lost the rule")
	}
	rev := s.Rules().Snapshot().Revision
	if _, err = s.Update(func(c *Config) error { c.Auth.Username = "renamed"; return nil }); err != nil {
		t.Fatal(err)
	}
	if s.Rules().Snapshot().Revision != rev {
		t.Fatal("local settings changed shared revision")
	}
	reopened, state, err := Open(path)
	if err != nil || state != Loaded || len(reopened.Get().Forward) != 1 {
		t.Fatalf("reopen: %v %v", state, err)
	}
}

func TestRuleSnapshotConflictsAndCorruption(t *testing.T) {
	s, _, err := Open(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := s.Rules().Snapshot()
	rules := []Rule{{ID: "web", Type: "tcp", Status: "active", LocalHost: "127.0.0.1", LocalPort: 8000, TargetHost: "127.0.0.1", TargetPort: 9000}}
	next, err := s.Rules().Update(first, rules, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Revision != first.Revision+1 {
		t.Fatalf("revision %d after %d", next.Revision, first.Revision)
	}
	if _, err := s.Rules().Update(first, nil, nil, nil); err != ErrRevisionConflict {
		t.Fatalf("stale write: %v", err)
	}
	// The same content restored again is no change.
	if err := s.Rules().Restore(next); err != nil || s.Rules().Snapshot().Revision != next.Revision {
		t.Fatalf("restoring the same state advanced the revision: %v", err)
	}
	b, _ := json.Marshal(next)
	corrupt := strings.Replace(string(b), "9000", "9999", 1)
	if _, err := ParseRuleSet([]byte(corrupt)); err == nil {
		t.Fatal("accepted bad checksum")
	}
}

func TestChecksumCoversContentOnly(t *testing.T) {
	rules := []Rule{{ID: "web", Type: "tcp", Status: "active", LocalPort: 8000, TargetHost: "self", TargetPort: 9000}}
	a := NewRuleSet("dmz", 1, rules, nil, nil)
	b := NewRuleSet("dmz", 7, rules, nil, nil)
	if a.Checksum != b.Checksum {
		t.Fatal("nodes with the same state at different revisions disagree")
	}
	c := NewRuleSet("dmz", 1, rules, []Alias{{Name: "nas", Address: "192.0.2.5"}}, nil)
	if c.Checksum == a.Checksum {
		t.Fatal("aliases are not covered")
	}
}

func TestLegacyRuleSnapshotUpgrades(t *testing.T) {
	old := legacyRuleSet{SchemaVersion: 2, ClusterID: "dmz", Revision: 4, WriterEpoch: 2, WriterID: "a", ParentChecksum: "x",
		Rules: []Rule{{ID: "1", Type: "tcp", Status: "active", LocalPort: 80, TargetHost: "10.0.0.1", TargetPort: 80}}}
	raw, _ := json.Marshal(old)
	sum := sha256.Sum256(raw)
	old.Checksum = hex.EncodeToString(sum[:])
	b, _ := json.Marshal(old)
	path := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openRules(path, nil, "dmz")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot(); got.SchemaVersion != SchemaVersion || got.Revision != 4 || len(got.Rules) != 1 {
		t.Fatalf("upgrade: %+v", got)
	}
	written, _ := os.ReadFile(path)
	if strings.Contains(string(written), "writerEpoch") {
		t.Fatal("upgraded file kept writer fields")
	}
	if _, err := openRules(path, nil, "dmz"); err != nil {
		t.Fatalf("upgraded file does not reopen: %v", err)
	}
}

func TestClusterSettingsUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c := testConnection()
	raw := `{"node":{"id":"a","ruleOverrides":{"web":{"targetPort":4000}}},"cluster":{"id":"dmz","peerId":"b","initialWriter":"b","peerPort":9091,"peerToken":"` + c.Cluster.PeerToken + `","address":"192.0.2.10","peerAddress":"192.0.2.11","routerUrl":"https://router.example/ubus","username":"u","password":"p","redirects":["dmz"],"pollInterval":2,"failoverAfter":10}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	s, state, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cc := s.Get().Cluster
	if state != Completed || cc.Primary != "b" || cc.Mode != ModeFailover || cc.InitialWriter != "" {
		t.Fatalf("upgrade: state %v %+v", state, cc)
	}
	if len(s.Get().Node.RuleOverrides) != 1 {
		t.Fatal("legacy overrides were dropped before an administrator cleared them")
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "initialWriter") || !strings.Contains(string(b), `"primary": "b"`) {
		t.Fatalf("upgraded settings not saved: %s", b)
	}
}

func TestAliasResolution(t *testing.T) {
	c := &Config{Node: NodeConfig{ID: "a"}, Cluster: &ClusterConfig{PeerID: "b", Address: "192.0.2.10", PeerAddress: "192.0.2.11"}, Aliases: []Alias{
		{Name: "app", Address: "self", Nodes: map[string]string{"b": "192.0.2.20"}},
		{Name: "nas", Address: "nas.lan"},
		{Name: "only-b", Nodes: map[string]string{"b": "10.0.0.2"}},
		{Name: "loop1", Address: "loop2"},
		{Name: "loop2", Address: "loop1"},
	}}
	cases := []struct {
		node, name, want string
		alias            bool
	}{
		{"a", "self", "192.0.2.10", true},
		{"b", "SELF", "192.0.2.11", true},
		{"a", "b", "192.0.2.11", true},
		{"a", "app", "192.0.2.10", true},
		{"b", "app", "192.0.2.20", true},
		{"a", "nas", "nas.lan", true},
		{"a", "example.com", "example.com", false},
		{"a", "10.1.2.3", "10.1.2.3", false},
		{"b", "only-b", "10.0.0.2", true},
	}
	for _, tc := range cases {
		got, alias, err := c.Hosts(tc.node).Lookup(tc.name)
		if err != nil || got != tc.want || alias != tc.alias {
			t.Errorf("%s on %s: %q %v %v, want %q", tc.name, tc.node, got, alias, err, tc.want)
		}
	}
	if _, _, err := c.Hosts("a").Lookup("only-b"); err == nil {
		t.Error("an alias without an address on a node resolved there")
	}
	if _, _, err := c.Hosts("a").Lookup("loop1"); !errors.Is(err, ErrAliasLoop) {
		t.Errorf("loop: %v", err)
	}
	standalone := &Config{Node: NodeConfig{ID: "solo"}}
	if got, _, _ := standalone.Hosts("solo").Lookup("self"); got != "127.0.0.1" {
		t.Errorf("standalone self is %q", got)
	}
}

func TestPlaceRunsRulesWhereTheyListen(t *testing.T) {
	c := &Config{Node: NodeConfig{ID: "a"}, Cluster: &ClusterConfig{PeerID: "b", Address: "192.0.2.10", PeerAddress: "192.0.2.11"}}
	rule := func(listen string) Rule {
		return Rule{ID: "r", Type: "tcp", Status: "active", LocalHost: listen, LocalPort: 80, TargetHost: "self", TargetPort: 8080}
	}
	for _, tc := range []struct{ node, listen, elsewhere string }{
		{"a", "", ""},
		{"a", "self", ""},
		{"b", "self", ""},
		{"a", "b", "b"},
		{"b", "b", ""},
		{"a", "192.0.2.11", "b"},
		{"a", "0.0.0.0", ""},
	} {
		effective, elsewhere, err := c.Hosts(tc.node).Place(rule(tc.listen))
		if err != nil || elsewhere != tc.elsewhere {
			t.Errorf("%s on %s: elsewhere %q %v, want %q", tc.listen, tc.node, elsewhere, err, tc.elsewhere)
		}
		if want := c.Hosts(tc.node).Nodes[tc.node]; effective.TargetHost != want {
			t.Errorf("self target on %s resolved to %q", tc.node, effective.TargetHost)
		}
	}
}

func TestAliasValidation(t *testing.T) {
	for _, a := range []Alias{
		{Name: "Upper", Address: "1.2.3.4"},
		{Name: "self", Address: "1.2.3.4"},
		{Name: "localhost", Address: "1.2.3.4"},
		{Name: "10.0.0.1", Address: "1.2.3.4"},
		{Name: "empty"},
		{Name: "bad node", Address: "1.2.3.4"},
		{Name: "x", Nodes: map[string]string{"a b": "1.2.3.4"}},
	} {
		if a.Validate() == nil {
			t.Errorf("accepted %+v", a)
		}
	}
	a := Alias{Name: " NAS ", Address: " 192.0.2.5 ", Nodes: map[string]string{"a": " "}}
	a.Normalize()
	if a.Validate() != nil || a.Name != "nas" || a.Nodes != nil {
		t.Errorf("normalize: %+v", a)
	}
}

func TestMigrationConflictPreservesOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	c.Forward = []Rule{{ID: "different", Type: "tcp", Status: "inactive", LocalPort: 1, TargetHost: "localhost", TargetPort: 2}}
	b, _ := json.Marshal(c)
	_ = os.WriteFile(path, b, 0o600)
	if _, _, err := Open(path); err == nil {
		t.Fatal("silently discarded conflicting inline rules")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(b) {
		t.Fatal("failed migration changed original config")
	}
}
