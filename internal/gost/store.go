package gost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Store persists the GOST State atomically to <dir>/state.json with mode 0600.
type Store struct {
	dir  string
	path string
	mu   sync.Mutex
	rw   sync.RWMutex
	cur  *State
}

// OpenStore loads <dir>/state.json or initializes safe defaults in memory.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create gost dir: %w", err)
	}
	s := &Store{
		dir:  dir,
		path: filepath.Join(dir, "state.json"),
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		st := DefaultState(DetectNetwork())
		st.Normalize()
		s.cur = st
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read gost state: %w", err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse gost state: %w", err)
	}
	st.Normalize()
	if err := st.Validate(); err != nil {
		return nil, fmt.Errorf("invalid gost state: %w", err)
	}
	s.cur = &st
	return s, nil
}

func (s *Store) Dir() string  { return s.dir }
func (s *Store) Path() string { return s.path }

// Get returns a deep clone of the current state.
func (s *Store) Get() *State {
	s.rw.RLock()
	defer s.rw.RUnlock()
	return s.cur.Clone()
}

// CredentialSecrets returns a lightweight snapshot of non-empty credential
// passwords without cloning the full state.
func (s *Store) CredentialSecrets() []string {
	s.rw.RLock()
	defer s.rw.RUnlock()
	if s.cur == nil || len(s.cur.Credentials) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.cur.Credentials))
	for _, c := range s.cur.Credentials {
		if c.Password != "" {
			out = append(out, c.Password)
		}
	}
	return out
}

// Update mutates a copy of the state, normalizes and validates it, writes it
// atomically with mode 0600, and publishes the new state.
func (s *Store) Update(fn func(st *State) error) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cur.Clone()
	if err := fn(next); err != nil {
		return nil, err
	}
	next.Normalize()
	if err := next.Validate(); err != nil {
		return nil, err
	}
	if err := s.write(next); err != nil {
		return nil, err
	}
	s.rw.Lock()
	s.cur = next
	s.rw.Unlock()
	return next.Clone(), nil
}

func (s *Store) write(st *State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, append(b, '\n'), 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".gost-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	defer f.Close()
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
