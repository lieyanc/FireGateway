package ha

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lieyanc/FireGateway/internal/config"
)

func testRule(id string, port int) config.Rule {
	return config.Rule{ID: config.RuleID(id), Type: "tcp", Status: config.StatusActive, LocalPort: port, TargetHost: "127.0.0.1", TargetPort: port + 1000}
}

// clockAt lets a test move a ledger's wall clock.
type clockAt struct{ t time.Time }

func (c *clockAt) now() time.Time       { return c.t }
func (c *clockAt) step(d time.Duration) { c.t = c.t.Add(d) }

func openTestLedger(t *testing.T, node string, seed config.RuleSet, clock *clockAt) *Ledger {
	t.Helper()
	return openSeeded(t, node, Seed{State: seed}, clock)
}

func openSeeded(t *testing.T, node string, seed Seed, clock *clockAt) *Ledger {
	t.Helper()
	l, err := OpenLedger(filepath.Join(t.TempDir(), "rules.json.sync.json"), node, "pair", seed)
	if err != nil {
		t.Fatal(err)
	}
	l.now = clock.now
	return l
}

// edit applies fn to the ledger's state as a local write would.
func edit(t *testing.T, l *Ledger, fn func(*config.RuleSet)) {
	t.Helper()
	prev := l.View()
	next := l.View()
	b, _ := json.Marshal(next)
	_ = json.Unmarshal(b, &next)
	fn(&next)
	next = config.NewRuleSet(prev.ClusterID, prev.Revision+1, next.Rules, next.Aliases, next.Access)
	if _, err := l.Commit(prev, next); err != nil {
		t.Fatal(err)
	}
}

// exchange merges both ways, as one sync step does.
func exchange(t *testing.T, a, b *Ledger) {
	t.Helper()
	if _, err := b.Merge(a.Entries(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Merge(b.Entries(), a.now()); err != nil {
		t.Fatal(err)
	}
	if a.Digest() != b.Digest() {
		t.Fatal("ledgers did not converge")
	}
}

func ruleIDs(s config.RuleSet) string {
	var ids []string
	for _, r := range s.Rules {
		ids = append(ids, string(r.ID))
	}
	return strings.Join(ids, ",")
}

func emptySet() config.RuleSet { return config.NewRuleSet("pair", 1, nil, nil, nil) }

func TestLedgerLaterEditWinsAndDeletesPropagate(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	a := openTestLedger(t, "a", emptySet(), clock)
	b := openTestLedger(t, "b", emptySet(), clock)
	edit(t, a, func(s *config.RuleSet) { s.Rules = append(s.Rules, testRule("1", 80)) })
	exchange(t, a, b)
	if ruleIDs(b.View()) != "1" {
		t.Fatalf("b: %s", ruleIDs(b.View()))
	}
	// Both nodes edit rule 1 while apart; b's edit is later.
	edit(t, a, func(s *config.RuleSet) { s.Rules[0].TargetPort = 1 })
	clock.step(time.Millisecond)
	edit(t, b, func(s *config.RuleSet) { s.Rules[0].TargetPort = 2 })
	exchange(t, a, b)
	if a.View().Rules[0].TargetPort != 2 {
		t.Fatal("the earlier edit won")
	}
	// An edit made after seeing the peer's wins even with a slow wall clock.
	clock.step(-time.Hour)
	edit(t, a, func(s *config.RuleSet) { s.Rules[0].TargetPort = 3 })
	exchange(t, a, b)
	if b.View().Rules[0].TargetPort != 3 {
		t.Fatal("an edit made later lost to a clock running behind")
	}
	edit(t, b, func(s *config.RuleSet) { s.Rules = nil })
	exchange(t, a, b)
	if len(a.View().Rules) != 0 {
		t.Fatal("deletion lost")
	}
	// A node that missed the deletion and later the id's reuse adopts the
	// new rule instead of bringing back the old one.
	stale := openTestLedger(t, "a", emptySet(), clock)
	if _, err := stale.Merge(map[string]Entry{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	old := a.Entries()
	edit(t, b, func(s *config.RuleSet) { s.Rules = []config.Rule{testRule("1", 90)} })
	if _, err := a.Merge(b.Entries(), a.now()); err != nil {
		t.Fatal(err)
	}
	c := openTestLedger(t, "c", emptySet(), clock)
	// c holds rule 1 from before its deletion.
	e := old[kindRule+"/1"]
	e.Deleted = false
	if _, err := c.Merge(map[string]Entry{kindRule + "/1": e}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	exchange(t, c, a)
	if v := a.View(); ruleIDs(v) != "1" || v.Rules[0].LocalPort != 90 {
		t.Fatalf("re-used id: %+v", v.Rules)
	}
}

func TestLedgerKeepsRulesCreatedApartUnderOneID(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	a := openTestLedger(t, "a", emptySet(), clock)
	b := openTestLedger(t, "b", emptySet(), clock)
	edit(t, a, func(s *config.RuleSet) { s.Rules = append(s.Rules, testRule("5", 80)) })
	clock.step(time.Millisecond)
	edit(t, b, func(s *config.RuleSet) { s.Rules = append(s.Rules, testRule("5", 81)) })
	// Merging in either order gives the same result.
	a2 := openTestLedger(t, "a", emptySet(), clock)
	if _, err := a2.Merge(a.Entries(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	exchange(t, b, a)
	if _, err := a2.Merge(b.Entries(), a2.now()); err != nil {
		t.Fatal(err)
	}
	if a2.Digest() != a.Digest() {
		t.Fatal("merge order changed the result")
	}
	v := a.View()
	if len(v.Rules) != 2 || v.Rules[0].ID != "5" || v.Rules[0].LocalPort != 80 || !strings.HasPrefix(string(v.Rules[1].ID), "5-") || v.Rules[1].LocalPort != 81 {
		t.Fatalf("rules created apart: %+v", v.Rules)
	}
	if err := v.Verify(); err != nil {
		t.Fatal(err)
	}
	// The moved rule keeps taking edits on both nodes.
	moved := string(v.Rules[1].ID)
	edit(t, b, func(s *config.RuleSet) {
		for i := range s.Rules {
			if string(s.Rules[i].ID) == moved {
				s.Rules[i].TargetPort = 7
			}
		}
	})
	exchange(t, a, b)
	if a.View().Rules[1].TargetPort != 7 {
		t.Fatal("edit of a moved rule lost")
	}
}

func TestLedgerSeedsMergeWithoutChanges(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	shared := config.NewRuleSet("pair", 3, []config.Rule{testRule("1", 80), testRule("2", 81)}, nil,
		&config.Access{SessionSecret: strings.Repeat("s", 32), Users: []config.User{{ID: "u1", Username: "admin", Role: config.RoleAdmin, PasswordHash: "x"}}, Tenants: []config.Tenant{}, Tokens: []config.APIToken{}})
	a := openTestLedger(t, "a", shared, clock)
	b := openTestLedger(t, "b", shared, clock)
	exchange(t, a, b)
	if a.View().Checksum != shared.Checksum {
		t.Fatal("identical seeds changed the shared state")
	}
	// Any real edit wins over seeded state.
	edit(t, b, func(s *config.RuleSet) { s.Rules[1].TargetPort = 9 })
	exchange(t, a, b)
	if a.View().Rules[1].TargetPort != 9 || ruleIDs(a.View()) != "1,2" {
		t.Fatal("edit after seeding")
	}
	// Two standalone nodes with different rules under the same ids keep both.
	c := openTestLedger(t, "c", config.NewRuleSet("pair", 1, []config.Rule{testRule("1", 1000)}, nil, nil), clock)
	exchange(t, a, c)
	if got := ruleIDs(c.View()); !strings.HasPrefix(got, "1,2,1-") && !strings.HasPrefix(got, "1,1-") {
		t.Fatalf("first contact of different nodes: %s", got)
	}
	if len(c.View().Rules) != 3 {
		t.Fatalf("first contact lost a rule: %+v", c.View().Rules)
	}
}

func TestLedgerRepairsMergedAccounts(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	access := &config.Access{SessionSecret: strings.Repeat("s", 32), Users: []config.User{}, Tenants: []config.Tenant{}, Tokens: []config.APIToken{}}
	a := openTestLedger(t, "a", config.NewRuleSet("pair", 1, nil, nil, access), clock)
	b := openTestLedger(t, "b", config.NewRuleSet("pair", 1, nil, nil, access), clock)
	edit(t, a, func(s *config.RuleSet) {
		s.Access.Tenants = append(s.Access.Tenants, config.Tenant{ID: "t1", Name: "Team", PortRanges: []config.PortRange{}})
		s.Access.Users = append(s.Access.Users, config.User{ID: "ua", Username: "admin", Role: config.RoleAdmin, PasswordHash: "x"},
			config.User{ID: "uv", Username: "victim", Role: config.RoleAdmin, PasswordHash: "x"})
		s.Access.Tokens = append(s.Access.Tokens, config.APIToken{ID: "k1", UserID: "uv"})
	})
	exchange(t, a, b)
	clock.step(time.Millisecond)
	// Apart: a deletes the tenant and a user; b gives the tenant a member,
	// and creates a second "admin".
	edit(t, a, func(s *config.RuleSet) {
		s.Access.Tenants = nil
		s.Access.Tokens = nil
		s.Access.Users = s.Access.Users[:1]
	})
	edit(t, b, func(s *config.RuleSet) {
		s.Access.Users = append(s.Access.Users, config.User{ID: "um", Username: "member", Role: config.RoleMember, TenantID: "t1", PasswordHash: "x"},
			config.User{ID: "ub", Username: "ADMIN", Role: config.RoleAdmin, PasswordHash: "x"})
		s.Access.Tokens = append(s.Access.Tokens, config.APIToken{ID: "k2", UserID: "uv"})
	})
	exchange(t, a, b)
	v := a.View()
	if err := v.Verify(); err != nil {
		t.Fatalf("merged accounts are inconsistent: %v", err)
	}
	if v.Access.Tenant("t1") == nil || v.Access.User("um") == nil {
		t.Fatal("a tenant deleted on one node lost its new member")
	}
	if v.Access.User("uv") != nil || len(v.Access.Tokens) != 0 {
		t.Fatal("a deleted user or its tokens came back")
	}
	if u := v.Access.User("ub"); u == nil || u.Username != "ADMIN-ub" || v.Access.User("ua").Username != "admin" {
		t.Fatalf("duplicate usernames: %+v", v.Access.Users)
	}
}

func TestLedgerForgetsOldDeletionsThePeerHas(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	a := openTestLedger(t, "a", emptySet(), clock)
	b := openTestLedger(t, "b", emptySet(), clock)
	edit(t, a, func(s *config.RuleSet) { s.Rules = append(s.Rules, testRule("1", 80)) })
	exchange(t, a, b)
	edit(t, a, func(s *config.RuleSet) { s.Rules = nil })
	clock.step(tombstoneAge + time.Hour)
	// Unsent deletions are kept however old they are.
	if _, err := a.Merge(map[string]Entry{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Entries()[kindRule+"/1"]; !ok {
		t.Fatal("forgot a deletion the peer never received")
	}
	// Each node forgets once it has delivered its entries itself; the one
	// that still remembers does not teach the deletion back.
	for _, pair := range [][2]*Ledger{{a, b}, {b, a}, {a, b}} {
		from, to := pair[0], pair[1]
		if _, err := to.Merge(from.Entries(), time.Time{}); err != nil {
			t.Fatal(err)
		}
		if _, err := from.Merge(to.Entries(), from.now()); err != nil {
			t.Fatal(err)
		}
	}
	if a.Digest() != b.Digest() {
		t.Fatal("ledgers did not converge")
	}
	if _, ok := a.Entries()[kindRule+"/1"]; ok {
		t.Fatal("old deletion kept forever")
	}
	if len(b.View().Rules) != 0 {
		t.Fatal("forgotten deletion brought the rule back")
	}
}

func TestLedgerPersistsAndDetectsCorruption(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.json.sync.json")
	l, err := OpenLedger(path, "a", "pair", Seed{State: emptySet(), Traffic: Traffic{Owner: "a", Epoch: 2}})
	if err != nil {
		t.Fatal(err)
	}
	l.now = clock.now
	edit(t, l, func(s *config.RuleSet) { s.Rules = append(s.Rules, testRule("1", 80)) })
	again, err := OpenLedger(path, "a", "pair", Seed{State: emptySet()})
	if err != nil || again.Digest() != l.Digest() || again.Traffic().Epoch != 2 {
		t.Fatalf("reopen: %v", err)
	}
	if _, err := OpenLedger(path, "b", "pair", Seed{State: emptySet()}); err == nil {
		t.Fatal("opened another node's ledger")
	}
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), "1080", "1081", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLedger(path, "a", "pair", Seed{State: emptySet()}); err == nil {
		t.Fatal("accepted a corrupted ledger")
	}
}

func TestLedgerUpgradeFromLaggingSnapshots(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	older := config.NewRuleSet("pair", 9, []config.Rule{testRule("1", 80), testRule("2", 81)}, nil, nil)
	newerRules := []config.Rule{testRule("1", 80), testRule("3", 83)}
	newerRules[0].TargetPort = 5
	newer := config.NewRuleSet("pair", 10, newerRules, nil, nil)
	a := openSeeded(t, "a", Seed{State: newer, Version: 3<<24 | 10}, clock)
	b := openSeeded(t, "b", Seed{State: older, Version: 3<<24 | 9}, clock)
	// b was upgraded first and edited before meeting a.
	edit(t, b, func(s *config.RuleSet) { s.Rules[0].Name = "edited" })
	exchange(t, b, a)
	v := a.View()
	if ruleIDs(v) != "1,3" {
		t.Fatalf("rules after the upgrade: %s", ruleIDs(v))
	}
	if v.Rules[0].Name != "edited" {
		t.Fatal("an edit made after the upgrade was lost")
	}
	if err := v.Verify(); err != nil {
		t.Fatal(err)
	}
	// Seeds of the same snapshot are the same items: a deletion before the
	// first contact sticks.
	c := openSeeded(t, "a", Seed{State: newer, Version: 3<<24 | 10}, clock)
	d := openSeeded(t, "b", Seed{State: newer, Version: 3<<24 | 10}, clock)
	edit(t, c, func(s *config.RuleSet) { s.Rules = s.Rules[:1] })
	exchange(t, d, c)
	if ruleIDs(d.View()) != "1" {
		t.Fatalf("deletion before first contact: %s", ruleIDs(d.View()))
	}
}

func TestLedgerKeepsLongDuplicateUsernamesValid(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	access := &config.Access{SessionSecret: strings.Repeat("s", 32), Users: []config.User{}, Tenants: []config.Tenant{}, Tokens: []config.APIToken{}}
	a := openTestLedger(t, "a", config.NewRuleSet("pair", 1, nil, nil, access), clock)
	b := openTestLedger(t, "b", config.NewRuleSet("pair", 1, nil, nil, access), clock)
	long := strings.Repeat("n", 64)
	edit(t, a, func(s *config.RuleSet) {
		s.Access.Users = append(s.Access.Users, config.User{ID: "ua", Username: long, Role: config.RoleAdmin, PasswordHash: "x"})
	})
	clock.step(time.Millisecond)
	edit(t, b, func(s *config.RuleSet) {
		s.Access.Users = append(s.Access.Users, config.User{ID: "ub", Username: long, Role: config.RoleAdmin, PasswordHash: "x"})
	})
	exchange(t, a, b)
	if err := a.View().Verify(); err != nil {
		t.Fatalf("merged view invalid: %v", err)
	}
	if u := a.View().Access.User("ub"); u == nil || !strings.HasSuffix(u.Username, "-ub") {
		t.Fatalf("renamed user: %+v", u)
	}
}

func TestLedgerKeepsDeletedTenantsInUse(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	access := &config.Access{SessionSecret: strings.Repeat("s", 32), Users: []config.User{}, Tenants: []config.Tenant{{ID: "t1", Name: "Team", PortRanges: []config.PortRange{}}}, Tokens: []config.APIToken{}}
	a := openTestLedger(t, "a", emptySet(), clock)
	b := openTestLedger(t, "b", emptySet(), clock)
	edit(t, a, func(s *config.RuleSet) { s.Access = access })
	exchange(t, a, b)
	edit(t, a, func(s *config.RuleSet) { s.Access.Tenants = nil })
	edit(t, b, func(s *config.RuleSet) {
		s.Access.Users = append(s.Access.Users, config.User{ID: "um", Username: "member", Role: config.RoleMember, TenantID: "t1", PasswordHash: "x"})
	})
	exchange(t, a, b)
	clock.step(tombstoneAge + time.Hour)
	exchange(t, a, b)
	exchange(t, a, b)
	if v := a.View(); v.Access.Tenant("t1") == nil || v.Access.User("um") == nil {
		t.Fatal("a tenant in use was forgotten with its deletion")
	}
}

func TestLedgerPassiveSideKeepsDeletionsUntilDelivered(t *testing.T) {
	clock := &clockAt{time.Unix(1_700_000_000, 0)}
	a := openTestLedger(t, "a", emptySet(), clock)
	b := openTestLedger(t, "b", emptySet(), clock)
	edit(t, a, func(s *config.RuleSet) { s.Rules = append(s.Rules, testRule("1", 80)) })
	exchange(t, a, b)
	exchange(t, b, a)
	edit(t, a, func(s *config.RuleSet) { s.Rules = nil })
	clock.step(tombstoneAge + time.Hour)
	// b starts the exchange; a only answers, so it may not forget yet.
	if _, err := a.Merge(b.Entries(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Merge(a.Entries(), b.now()); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	if len(a.View().Rules) != 0 || len(b.View().Rules) != 0 {
		t.Fatal("a deletion came back")
	}
}
