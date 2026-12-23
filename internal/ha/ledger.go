package ha

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lieyanc/FireGateway/internal/config"
)

// Version orders changes: a hybrid logical clock in milliseconds, then the
// node that made the change. A node never issues a version lower than one
// it has seen, so an edit made after receiving another one wins over it.
type Version struct {
	T int64  `json:"t"`
	N string `json:"n,omitempty"`
}

func (v Version) Less(o Version) bool { return v.T < o.T || v.T == o.T && v.N < o.N }

// Entry is one item of the shared state: a rule, alias, user, tenant, API
// token, or the session secret. Deleted entries keep their last value.
type Entry struct {
	Born    Version         `json:"born"`
	Ver     Version         `json:"ver"`
	Deleted bool            `json:"deleted,omitempty"`
	Value   json.RawMessage `json:"value"`
}

const (
	kindRule   = "rule"
	kindAlias  = "alias"
	kindUser   = "user"
	kindTenant = "tenant"
	kindToken  = "token"
	kindMeta   = "meta"

	keySessionSecret = kindMeta + "/session-secret"
)

// Traffic records which node owns the router's ingress in failover mode.
// Epoch rises with every change of owner that this node starts, so a node
// that hears of a higher epoch follows it and two nodes never both claim.
type Traffic struct {
	Owner    string `json:"owner,omitempty"`
	Epoch    int64  `json:"epoch"`
	Claiming bool   `json:"claiming,omitempty"`
}

// tombstoneAge is how long deletions are remembered after the peer has
// received them.
const tombstoneAge = 30 * 24 * time.Hour

type ledgerDisk struct {
	Format    int              `json:"format"`
	NodeID    string           `json:"nodeId"`
	ClusterID string           `json:"clusterId"`
	Clock     int64            `json:"clock"`
	Entries   map[string]Entry `json:"entries"`
	// PeerSynced is when the peer last received all entries of this node.
	PeerSynced time.Time `json:"peerSynced,omitzero"`
	// Seed is the version of the replicated snapshot of an earlier release
	// this ledger started from, or 0.
	Seed    int64   `json:"seed,omitempty"`
	Traffic Traffic `json:"traffic"`
}

// Ledger is the durable, mergeable form of the shared state. Every node
// writes to its own ledger at any time; two ledgers merge entry by entry,
// keeping the later version of each, in any order and any number of times
// with the same result. rules.json is a materialized view of it.
type Ledger struct {
	op       sync.Mutex // serializes durable changes
	mu       sync.RWMutex
	path     string
	node     string
	now      func() time.Time
	disk     ledgerDisk
	view     config.RuleSet
	digest   string
	onChange func()
}

// Seed is the shared state a new ledger starts from.
type Seed struct {
	State config.RuleSet
	// Version orders snapshots replicated by an earlier release, which both
	// nodes of a pair hold; 0 means state of this node alone.
	Version int64
	Traffic Traffic
}

// OpenLedger loads the ledger at path, or creates one from seed.
func OpenLedger(path, node, cluster string, seed Seed) (*Ledger, error) {
	l := &Ledger{path: path, node: node, now: time.Now}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		d := ledgerDisk{Format: 1, NodeID: node, ClusterID: cluster, Entries: seedEntries(seed, node), Traffic: seed.Traffic, Seed: seed.Version}
		if err = l.save(d); err != nil {
			return nil, err
		}
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	var env struct {
		Checksum string          `json:"checksum"`
		State    json.RawMessage `json:"state"`
	}
	if err = json.Unmarshal(b, &env); err != nil {
		return nil, err
	}
	if digestOf(env.State) != env.Checksum {
		return nil, errors.New("sync ledger checksum mismatch")
	}
	var d ledgerDisk
	if err = json.Unmarshal(env.State, &d); err != nil {
		return nil, err
	}
	if d.Format != 1 || d.NodeID != node || d.ClusterID != cluster {
		return nil, errors.New("sync ledger belongs to another node or cluster")
	}
	if d.Entries == nil {
		d.Entries = map[string]Entry{}
	}
	l.install(d)
	return l, nil
}

func digestOf(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// seedEntries turns existing shared state into entries at versions below
// any real edit. A snapshot replicated by an earlier release seeds the same
// items on both nodes: no node name, and the snapshot's version, so the
// newer of two lagging snapshots wins. State of a standalone node seeds
// items of its own, born at their position to keep their order.
func seedEntries(seed Seed, node string) map[string]Entry {
	out := map[string]Entry{}
	for key, v := range entriesOf(seed.State) {
		e := Entry{Ver: Version{T: seed.Version}, Value: v}
		if seed.Version == 0 {
			e.Ver.N = node
			e.Born.N = node
			if kind, _ := splitKey(key); kind == kindRule {
				e.Born.T = int64(slices.IndexFunc(seed.State.Rules, func(r config.Rule) bool { return kindRule+"/"+string(r.ID) == key }) + 1)
			}
		}
		out[key] = e
	}
	return out
}

// seeded reports an entry still as seeded from a replicated snapshot.
func seeded(e Entry) bool { return e.Ver.N == "" && e.Ver.T > 0 }

func splitKey(key string) (kind, id string) {
	kind, id, _ = strings.Cut(key, "/")
	return kind, id
}

type entryItem struct {
	key   string
	value json.RawMessage
}

// orderedEntriesOf breaks shared state into entries in declaration order
// alongside a key lookup map so bulk commits assign versions deterministically.
func orderedEntriesOf(s config.RuleSet) ([]entryItem, map[string]json.RawMessage) {
	var ordered []entryItem
	byKey := map[string]json.RawMessage{}
	put := func(kind, id string, v any) {
		b, _ := json.Marshal(v)
		key := kind + "/" + id
		ordered = append(ordered, entryItem{key: key, value: b})
		byKey[key] = b
	}
	for _, r := range s.Rules {
		put(kindRule, string(r.ID), r)
	}
	for _, a := range s.Aliases {
		put(kindAlias, a.Name, a)
	}
	if a := s.Access; a != nil {
		b, _ := json.Marshal(a.SessionSecret)
		ordered = append(ordered, entryItem{key: keySessionSecret, value: b})
		byKey[keySessionSecret] = b
		for _, u := range a.Users {
			put(kindUser, u.ID, u)
		}
		for _, t := range a.Tenants {
			put(kindTenant, t.ID, t)
		}
		for _, t := range a.Tokens {
			put(kindToken, t.ID, t)
		}
	}
	return ordered, byKey
}

// entriesOf breaks shared state into the values of its entries by key.
func entriesOf(s config.RuleSet) map[string]json.RawMessage {
	_, byKey := orderedEntriesOf(s)
	return byKey
}

func (l *Ledger) state() ledgerDisk {
	l.mu.RLock()
	defer l.mu.RUnlock()
	d := l.disk
	d.Entries = make(map[string]Entry, len(l.disk.Entries))
	for k, e := range l.disk.Entries {
		d.Entries[k] = e
	}
	return d
}

// View returns a copy of the shared state the entries describe.
func (l *Ledger) View() config.RuleSet {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return clone(l.view)
}

// Digest identifies the entries; nodes holding the same entries agree on it.
func (l *Ledger) Digest() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.digest
}

// Entries returns all entries, for sending to the peer.
func (l *Ledger) Entries() map[string]Entry { return l.state().Entries }

func (l *Ledger) Traffic() Traffic {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.disk.Traffic
}

// Synced reports whether this node ever exchanged its entries with the peer.
func (l *Ledger) Synced() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return !l.disk.PeerSynced.IsZero()
}

func (l *Ledger) SetTraffic(t Traffic) error {
	l.op.Lock()
	defer l.op.Unlock()
	d := l.state()
	if d.Traffic == t {
		return nil
	}
	d.Traffic = t
	return l.save(d)
}

func (l *Ledger) save(d ledgerDisk) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err = atomicJSON(l.path, struct {
		Checksum string          `json:"checksum"`
		State    json.RawMessage `json:"state"`
	}{digestOf(b), b}); err != nil {
		return err
	}
	l.install(d)
	return nil
}

func (l *Ledger) install(d ledgerDisk) {
	view, sum := materialize(d), entriesDigest(d.Entries)
	l.mu.Lock()
	l.disk, l.view, l.digest = d, view, sum
	l.mu.Unlock()
}

func entriesDigest(entries map[string]Entry) string {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	h := sha256.New()
	for _, k := range keys {
		e := entries[k]
		fmt.Fprintf(h, "%s|%d|%s|%d|%s|%t|%s\n", k, e.Born.T, e.Born.N, e.Ver.T, e.Ver.N, e.Deleted, digestOf(e.Value))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// tick issues a version later than every version this node has seen.
func (d *ledgerDisk) tick(now time.Time) Version {
	t := now.UnixMilli()
	if t <= d.Clock {
		t = d.Clock + 1
	}
	d.Clock = t
	return Version{T: t, N: d.NodeID}
}

// Commit records a local edit: every entry that differs between previous
// and next gets a new version. It implements config.RuleBackend.
func (l *Ledger) Commit(previous, next config.RuleSet) (config.RuleSet, error) {
	l.op.Lock()
	defer l.op.Unlock()
	d := l.state()
	beforeOrdered, before := orderedEntriesOf(previous)
	afterOrdered, after := orderedEntriesOf(next)
	now := l.now()
	changed := false
	for _, item := range afterOrdered {
		if old, ok := before[item.key]; ok && string(old) == string(item.value) {
			continue
		}
		ver := d.tick(now)
		// An id re-used after a deletion keeps its birth: it names the same
		// item, so a node that missed the deletion takes the new value.
		e, ok := d.Entries[item.key]
		if !ok {
			e.Born = ver
		}
		e.Ver, e.Deleted, e.Value = ver, false, item.value
		d.Entries[item.key] = e
		changed = true
	}
	for _, item := range beforeOrdered {
		if _, ok := after[item.key]; ok {
			continue
		}
		if e, ok := d.Entries[item.key]; ok && !e.Deleted {
			e.Ver, e.Deleted = d.tick(now), true
			d.Entries[item.key] = e
			changed = true
		}
	}
	if !changed {
		return next, nil
	}
	if err := l.save(d); err != nil {
		return previous, err
	}
	l.changed()
	out := l.View()
	out.Revision = next.Revision
	return out, nil
}

func (l *Ledger) changed() {
	if l.onChange != nil {
		l.onChange()
	}
}

// Merge adds the peer's entries. delivered is when the peer, having merged
// all entries of this node, answered with all of its own; deletions it has
// seen since may be forgotten in time. A merge that does not prove this
// passes the zero time. It reports whether this node's entries changed.
func (l *Ledger) Merge(remote map[string]Entry, delivered time.Time) (bool, error) {
	l.op.Lock()
	defer l.op.Unlock()
	d := l.state()
	before := entriesDigest(d.Entries)
	merge(&d, remote, l.now().Add(-tombstoneAge))
	complete := !delivered.IsZero()
	if complete {
		d.PeerSynced = delivered
	}
	prune(&d, l.now().Add(-tombstoneAge))
	changed := entriesDigest(d.Entries) != before
	if !changed && !complete {
		return false, nil
	}
	if err := l.save(d); err != nil {
		return false, err
	}
	return changed, nil
}

// merge folds remote into d. The result does not depend on the order or
// repetition of merges, so two nodes that exchanged entries hold the same.
func merge(d *ledgerDisk, remote map[string]Entry, forgotten time.Time) {
	keys := make([]string, 0, len(remote))
	for k := range remote {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, key := range keys {
		re := remote[key]
		if re.Ver.T > d.Clock {
			d.Clock = re.Ver.T
		}
		le, ok := d.Entries[key]
		switch kind, _ := splitKey(key); {
		case !ok && seeded(re) && d.Seed > re.Ver.T:
			// An item of an older snapshot than ours, which deleted it.
			re.Deleted, re.Ver = true, Version{T: d.Seed}
			d.Entries[key] = re
		case !ok:
			// Deletions old enough to be forgotten here are not taken back.
			if !re.Deleted || re.Ver.T >= forgotten.UnixMilli() || re.Ver.N == "" {
				d.Entries[key] = re
			}
		case le.Born == re.Born || kind != kindRule:
			d.Entries[key] = later(le, re)
		case sameRule(le.Value, re.Value):
			// The same rule entered on both nodes, e.g. before they first met.
			d.Entries[key] = newer(le, re)
		case le.Deleted || re.Deleted:
			d.Entries[key] = later(le, re)
		default:
			// Two different rules were created under one id while the nodes
			// were apart. The older keeps the id; the younger moves.
			older, younger := le, re
			if re.Born.Less(le.Born) {
				older, younger = re, le
			}
			d.Entries[key] = older
			rehome(d, key, younger)
		}
	}
	// Items of our older snapshot that a newer one dropped are deleted.
	var snapshot int64
	for _, re := range remote {
		if seeded(re) {
			snapshot = max(snapshot, re.Ver.T)
		}
	}
	for key, le := range d.Entries {
		if _, ok := remote[key]; !ok && seeded(le) && le.Ver.T < snapshot {
			le.Deleted, le.Ver = true, Version{T: snapshot}
			d.Entries[key] = le
		}
	}
}

// later returns the entry with the higher version and the earlier birth,
// as the same item may have been seeded or entered on both nodes. Of two
// different items under one id where one is deleted, the live one wins.
func later(a, b Entry) Entry {
	if a.Born != b.Born && a.Deleted != b.Deleted {
		if a.Deleted {
			return b
		}
		return a
	}
	return newer(a, b)
}

// newer returns the entry with the higher version, born at the earlier of
// the two births.
func newer(a, b Entry) Entry {
	win := a
	if a.Ver.Less(b.Ver) || a.Ver == b.Ver && digestOf(b.Value) > digestOf(a.Value) {
		win = b
	}
	win.Born = a.Born
	if b.Born.Less(a.Born) {
		win.Born = b.Born
	}
	return win
}

func sameRule(a, b json.RawMessage) bool {
	var x, y config.Rule
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	x.ID, y.ID = "", ""
	p, _ := json.Marshal(x)
	q, _ := json.Marshal(y)
	return string(p) == string(q)
}

// rehome stores e, a rule that lost its id to an older one, under an id
// derived from its birth, which both nodes derive alike.
func rehome(d *ledgerDisk, key string, e Entry) {
	_, id := splitKey(key)
	sum := digestOf([]byte(fmt.Sprintf("%d|%s", e.Born.T, e.Born.N)))
	for n := 4; n <= len(sum); n += 4 {
		base := id
		if len(base) > 63-n {
			base = base[:63-n]
		}
		next := config.RuleID(base + "-" + sum[:n])
		var r config.Rule
		if json.Unmarshal(e.Value, &r) != nil {
			return
		}
		r.ID = next
		e.Value, _ = json.Marshal(r)
		target := kindRule + "/" + string(next)
		if cur, ok := d.Entries[target]; ok && cur.Born != e.Born {
			continue
		} else if ok {
			e = later(cur, e)
		}
		d.Entries[target] = e
		return
	}
}

// prune forgets deletions older than cutoff that the peer has received.
// Deletions from an upgrade are kept, as are deleted tenants that merged
// users or rules still refer to: the view keeps showing those tenants.
func prune(d *ledgerDisk, cutoff time.Time) {
	if d.PeerSynced.IsZero() {
		return
	}
	limit := min(cutoff.UnixMilli(), d.PeerSynced.UnixMilli())
	var used map[string]bool
	for k, e := range d.Entries {
		if !e.Deleted || e.Ver.T >= limit || e.Ver.N == "" {
			continue
		}
		if kind, id := splitKey(k); kind == kindTenant {
			if used == nil {
				used = tenantsInUse(*d)
			}
			if used[id] {
				continue
			}
		}
		delete(d.Entries, k)
	}
}

// tenantsInUse lists the tenants that live users or rules belong to.
func tenantsInUse(d ledgerDisk) map[string]bool {
	used := map[string]bool{}
	for _, u := range live[config.User](d, kindUser, false) {
		if u.value.TenantID != "" {
			used[u.value.TenantID] = true
		}
	}
	for _, r := range live[config.Rule](d, kindRule, false) {
		if r.value.Owner != "" {
			used[r.value.Owner] = true
		}
	}
	return used
}

type born[T any] struct {
	born  Version
	id    string
	value T
}

func live[T any](d ledgerDisk, kind string, all bool) []born[T] {
	var out []born[T]
	for key, e := range d.Entries {
		k, id := splitKey(key)
		if k != kind || e.Deleted && !all {
			continue
		}
		var v T
		if err := json.Unmarshal(e.Value, &v); err != nil {
			slog.Warn("ignoring an unreadable shared entry", "entry", key, "err", err)
			continue
		}
		out = append(out, born[T]{e.Born, id, v})
	}
	slices.SortFunc(out, func(a, b born[T]) int {
		switch {
		case a.born.Less(b.born):
			return -1
		case b.born.Less(a.born):
			return 1
		}
		return compareIDs(a.id, b.id)
	})
	return out
}

// compareIDs orders numeric ids by value, so seeded rules keep the order
// in which earlier releases numbered them.
func compareIDs(a, b string) int {
	x, errA := strconv.ParseUint(a, 10, 64)
	y, errB := strconv.ParseUint(b, 10, 64)
	switch {
	case errA == nil && errB == nil:
		return cmp.Compare(x, y)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// materialize builds the shared state from the entries. Edits merged from
// two nodes can leave references the nodes would have refused on their own;
// they are resolved the same way on every node, without losing entries:
// a deleted tenant that still has users or rules stays, tokens of deleted
// users go, and a username taken twice gets a suffix on the younger account.
func materialize(d ledgerDisk) config.RuleSet {
	var rules []config.Rule
	for _, r := range live[config.Rule](d, kindRule, false) {
		r.value.ID = config.RuleID(r.id)
		if err := r.value.Validate(); err != nil {
			slog.Warn("ignoring an invalid shared rule", "ruleId", r.id, "err", err)
			continue
		}
		rules = append(rules, r.value)
	}
	var aliases []config.Alias
	for _, a := range live[config.Alias](d, kindAlias, false) {
		a.value.Name = a.id
		if err := a.value.Validate(); err != nil {
			slog.Warn("ignoring an invalid shared alias", "alias", a.id, "err", err)
			continue
		}
		aliases = append(aliases, a.value)
	}
	slices.SortFunc(aliases, func(a, b config.Alias) int { return strings.Compare(a.Name, b.Name) })

	var access *config.Access
	if e, ok := d.Entries[keySessionSecret]; ok && !e.Deleted {
		access = &config.Access{Users: []config.User{}, Tenants: []config.Tenant{}, Tokens: []config.APIToken{}}
		_ = json.Unmarshal(e.Value, &access.SessionSecret)
		access.Users, access.Tenants, access.Tokens = repairAccess(d, rules)
	}
	for i := range rules {
		if r := &rules[i]; r.Owner != "" && (access == nil || access.Tenant(r.Owner) == nil) {
			r.Owner = ""
		}
	}
	return config.NewRuleSet(d.ClusterID, 1, rules, aliases, access)
}

func repairAccess(d ledgerDisk, rules []config.Rule) ([]config.User, []config.Tenant, []config.APIToken) {
	users := []config.User{}
	names := map[string]bool{}
	for _, u := range live[config.User](d, kindUser, false) {
		u.value.ID = u.id
		if config.ValidateID(config.RuleID(u.id)) != nil || config.ValidateUsername(u.value.Username) != nil ||
			u.value.Role != config.RoleAdmin && u.value.Role != config.RoleMember || u.value.Role == config.RoleAdmin && u.value.TenantID != "" {
			slog.Warn("ignoring an invalid shared user", "user", u.id)
			continue
		}
		name := u.value.Username
		for _, suffix := range []string{u.id[max(0, len(u.id)-4):], u.id} {
			if !names[strings.ToLower(name)] {
				break
			}
			// Usernames are at most 64 characters, suffix included.
			base := []rune(u.value.Username)
			base = base[:min(len(base), 63-len(suffix))]
			name = strings.TrimSpace(string(base)) + "-" + suffix
		}
		u.value.Username = name
		names[strings.ToLower(name)] = true
		users = append(users, u.value)
	}
	used := map[string]bool{}
	for _, u := range users {
		if u.TenantID != "" {
			used[u.TenantID] = true
		}
	}
	for _, r := range rules {
		if r.Owner != "" {
			used[r.Owner] = true
		}
	}
	tenants := []config.Tenant{}
	known := map[string]bool{}
	for _, t := range live[config.Tenant](d, kindTenant, true) {
		if d.Entries[kindTenant+"/"+t.id].Deleted && !used[t.id] {
			continue
		}
		t.value.ID = t.id
		if config.ValidateTenant(&t.value) != nil {
			slog.Warn("ignoring an invalid shared tenant", "tenant", t.id)
			continue
		}
		tenants = append(tenants, t.value)
		known[t.id] = true
	}
	kept := users[:0]
	for _, u := range users {
		if u.Role != config.RoleMember || known[u.TenantID] {
			kept = append(kept, u)
		}
	}
	users = kept
	ids := map[string]bool{}
	for _, u := range users {
		ids[u.ID] = true
	}
	tokens := []config.APIToken{}
	for _, t := range live[config.APIToken](d, kindToken, false) {
		t.value.ID = t.id
		if ids[t.value.UserID] && config.ValidateID(config.RuleID(t.id)) == nil {
			tokens = append(tokens, t.value)
		}
	}
	return users, tenants, tokens
}

func clone[T any](v T) T { b, _ := json.Marshal(v); var out T; _ = json.Unmarshal(b, &out); return out }

// atomicJSON replaces path with v durably: a crash leaves the old file or
// the new one, never a mix.
func atomicJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".fg-sync-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = f.Write(b); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return replaceDurable(f.Name(), path)
}
