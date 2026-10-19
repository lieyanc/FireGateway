package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var ErrRevisionConflict = errors.New("rule revision changed; refresh and retry")
var ErrClusterUnavailable = errors.New("cluster replication is not ready; rule writes are unavailable")

// SchemaVersion is the current rules file format. Versions 1 and 2 are read
// and rewritten on first start.
const SchemaVersion = 3

// RuleSet is the shared state of a node: forwarding rules, address aliases
// and accounts. Checksum covers the content only, so two nodes holding the
// same state agree on it; Revision counts local changes and is for display.
type RuleSet struct {
	SchemaVersion int     `json:"schemaVersion"`
	ClusterID     string  `json:"clusterId"`
	Revision      int64   `json:"revision"`
	Checksum      string  `json:"checksum"`
	Rules         []Rule  `json:"rules"`
	Aliases       []Alias `json:"aliases,omitempty"`
	// Access is omitted until accounts are migrated.
	Access *Access `json:"access,omitempty"`
}

// MaxSnapshotSize bounds the shared state, including accounts.
const MaxSnapshotSize = 1 << 20

func NewRuleSet(clusterID string, revision int64, rules []Rule, aliases []Alias, access *Access) RuleSet {
	if rules == nil {
		rules = []Rule{}
	}
	s := RuleSet{SchemaVersion: SchemaVersion, ClusterID: clusterID, Revision: revision, Rules: rules, Aliases: aliases, Access: access.Clone()}
	if len(s.Aliases) == 0 {
		s.Aliases = nil
	}
	s.Checksum = s.digest()
	return s
}

func (s RuleSet) digest() string {
	b, _ := json.Marshal(struct {
		ClusterID string  `json:"clusterId"`
		Rules     []Rule  `json:"rules"`
		Aliases   []Alias `json:"aliases,omitempty"`
		Access    *Access `json:"access,omitempty"`
	}{s.ClusterID, s.Rules, s.Aliases, s.Access})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s RuleSet) Verify() error {
	if b, _ := json.Marshal(s); len(b) > MaxSnapshotSize {
		return errors.New("rule snapshot exceeds the 1 MiB limit")
	}
	if s.SchemaVersion != SchemaVersion || s.Revision < 1 || s.Rules == nil {
		return errors.New("invalid rule snapshot version or rules")
	}
	if s.Checksum != s.digest() {
		return errors.New("rule snapshot checksum mismatch")
	}
	seen := make(map[RuleID]bool)
	for _, r := range s.Rules {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("rule %s: %w", r.ID, err)
		}
		if seen[r.ID] {
			return fmt.Errorf("duplicate rule id %s", r.ID)
		}
		seen[r.ID] = true
		if r.Owner != "" && s.Access == nil {
			return fmt.Errorf("rule %s has an owner but no tenants are defined", r.ID)
		}
	}
	names := map[string]bool{}
	for i := range s.Aliases {
		a := &s.Aliases[i]
		if err := a.Validate(); err != nil {
			return fmt.Errorf("alias %s: %w", a.Name, err)
		}
		if names[a.Name] {
			return fmt.Errorf("duplicate alias %s", a.Name)
		}
		names[a.Name] = true
	}
	if s.Access != nil {
		if err := s.Access.Validate(s.Rules); err != nil {
			return err
		}
	}
	return nil
}

// legacyRuleSet is the format of releases with a single configuration
// writer. Its checksum also covered the revision and writer fields.
type legacyRuleSet struct {
	SchemaVersion  int     `json:"schemaVersion"`
	ClusterID      string  `json:"clusterId"`
	Revision       int64   `json:"revision"`
	WriterEpoch    int64   `json:"writerEpoch,omitempty"`
	WriterID       string  `json:"writerId,omitempty"`
	ParentChecksum string  `json:"parentChecksum,omitempty"`
	Checksum       string  `json:"checksum"`
	Rules          []Rule  `json:"rules"`
	Access         *Access `json:"access,omitempty"`
}

// ParseRuleSet decodes a rules snapshot of any supported format and verifies
// it. Older formats are converted to the current one.
func ParseRuleSet(b []byte) (RuleSet, error) {
	var head struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return RuleSet{}, err
	}
	if head.SchemaVersion == SchemaVersion {
		var s RuleSet
		if err := json.Unmarshal(b, &s); err != nil {
			return RuleSet{}, err
		}
		return s, s.Verify()
	}
	var old legacyRuleSet
	if err := json.Unmarshal(b, &old); err != nil {
		return RuleSet{}, err
	}
	if old.SchemaVersion != 1 && old.SchemaVersion != 2 {
		return RuleSet{}, fmt.Errorf("unsupported rules schema version %d", old.SchemaVersion)
	}
	sum := old.Checksum
	old.Checksum = ""
	raw, _ := json.Marshal(old)
	h := sha256.Sum256(raw)
	if hex.EncodeToString(h[:]) != sum {
		return RuleSet{}, errors.New("rule snapshot checksum mismatch")
	}
	revision := old.Revision
	if revision < 1 {
		revision = 1
	}
	s := NewRuleSet(old.ClusterID, revision, old.Rules, nil, old.Access)
	return s, s.Verify()
}

func sameRules(a, b []Rule) bool {
	x, _ := json.Marshal(NewRuleSet("", 1, a, nil, nil).Rules)
	y, _ := json.Marshal(NewRuleSet("", 1, b, nil, nil).Rules)
	return string(x) == string(y)
}

// RuleBackend records a local change of the shared state, e.g. in the
// replication log of a cluster, and returns the state to install.
type RuleBackend interface {
	Commit(previous, next RuleSet) (RuleSet, error)
}

type RuleStore struct {
	mu        sync.Mutex
	rw        sync.RWMutex
	path      string
	cur       RuleSet
	backend   RuleBackend
	clustered bool
}

func openRules(path string, legacy []Rule, clusterID string) (*RuleStore, error) {
	s := &RuleStore{path: path, clustered: clusterID != ""}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.cur = NewRuleSet(clusterID, 1, legacy, nil, nil)
		if err := s.cur.Verify(); err != nil {
			return nil, err
		}
		return s, writeJSONFile(path, s.cur)
	}
	if err != nil {
		return nil, err
	}
	var head struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	_ = json.Unmarshal(b, &head)
	if s.cur, err = ParseRuleSet(b); err != nil {
		return nil, err
	}
	rewrite := head.SchemaVersion != SchemaVersion
	if s.cur.ClusterID != clusterID {
		// Standalone rules are adopted when a cluster is first enabled, and a
		// node that leaves a cluster keeps its copy of the shared state. A file
		// of one cluster is never relabelled for another.
		if s.cur.ClusterID != "" && clusterID != "" {
			return nil, fmt.Errorf("rules file belongs to cluster %q, configured cluster is %q; use a separate rulesFile when joining another cluster", s.cur.ClusterID, clusterID)
		}
		s.cur = NewRuleSet(clusterID, s.cur.Revision, s.cur.Rules, s.cur.Aliases, s.cur.Access)
		if err := s.cur.Verify(); err != nil {
			return nil, err
		}
		rewrite = true
	}
	if len(legacy) > 0 && !sameRules(legacy, s.cur.Rules) {
		return nil, errors.New("both inline forward and rulesFile contain different rules; resolve the conflict before migration")
	}
	if rewrite {
		if err := writeJSONFile(path, s.cur); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *RuleStore) Path() string { return s.path }
func (s *RuleStore) Snapshot() RuleSet {
	s.rw.RLock()
	defer s.rw.RUnlock()
	b, _ := json.Marshal(s.cur)
	var out RuleSet
	_ = json.Unmarshal(b, &out)
	return out
}

// Access returns a copy of the shared accounts, or nil before migration.
func (s *RuleStore) Access() *Access {
	s.rw.RLock()
	defer s.rw.RUnlock()
	return s.cur.Access.Clone()
}
func (s *RuleStore) SetBackend(b RuleBackend) { s.mu.Lock(); defer s.mu.Unlock(); s.backend = b }

func (s *RuleStore) Update(previous RuleSet, rules []Rule, aliases []Alias, access *Access) (RuleSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.Snapshot()
	if previous.Checksum != cur.Checksum {
		return cur, ErrRevisionConflict
	}
	next := NewRuleSet(cur.ClusterID, cur.Revision+1, rules, aliases, access)
	if err := next.Verify(); err != nil {
		return cur, err
	}
	if s.clustered && s.backend == nil {
		return cur, ErrClusterUnavailable
	}
	if s.backend != nil {
		var err error
		next, err = s.backend.Commit(cur, next)
		if err != nil {
			return cur, err
		}
		if err = next.Verify(); err != nil {
			return cur, err
		}
	}
	if err := s.install(next); err != nil {
		return cur, err
	}
	return next, nil
}

func (s *RuleStore) install(next RuleSet) error {
	if err := writeJSONFile(s.path, next); err != nil {
		return fmt.Errorf("save rules: %w", err)
	}
	// Decode into a fresh value: fields omitted from the JSON, such as an
	// emptied alias list, must not keep their previous contents.
	b, _ := json.Marshal(next)
	var cur RuleSet
	_ = json.Unmarshal(b, &cur)
	s.rw.Lock()
	s.cur = cur
	s.rw.Unlock()
	return nil
}

// Reload re-reads a standalone rules file edited while the process ran.
func (s *RuleStore) Reload() error {
	if s.clustered {
		return errors.New("cluster rules must be changed through the management API")
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	next, err := ParseRuleSet(b)
	if err != nil {
		return err
	}
	return s.Restore(next)
}

func writeJSONFile(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".firegateway-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = f.Write(append(b, '\n')); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	// Persist the directory entry as well as the file contents on Unix.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Restore installs shared state that did not originate from a local write,
// such as state merged from the peer. A change in content advances the
// local revision.
func (s *RuleStore) Restore(next RuleSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.Snapshot()
	if next.ClusterID != cur.ClusterID {
		return errors.New("cluster id mismatch")
	}
	next = NewRuleSet(next.ClusterID, cur.Revision, next.Rules, next.Aliases, next.Access)
	if next.Checksum == cur.Checksum {
		return nil
	}
	next.Revision = cur.Revision + 1
	if err := next.Verify(); err != nil {
		return err
	}
	return s.install(next)
}
