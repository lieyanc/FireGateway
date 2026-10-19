package gateway

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/lieyanc/FireGateway/internal/config"
)

var ErrAliasNotFound = errors.New("alias not found")

// PutAlias creates or replaces an alias and moves the rules that use it.
func (m *Manager) PutAlias(a config.Alias) (config.Alias, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a.Normalize()
	if err := a.Validate(); err != nil {
		return a, err
	}
	before := m.store.Get()
	if before.Hosts(before.Node.ID).Builtin(a.Name) {
		return a, &config.FieldError{Field: "name", Msg: fmt.Sprintf("%q already names a node", a.Name)}
	}
	for id := range a.Nodes {
		if !slices.Contains(before.NodeIDs(), id) {
			return a, &config.FieldError{Field: "nodes", Msg: fmt.Sprintf("%q is not a member of this cluster", id)}
		}
	}
	cfg, err := m.store.Update(func(c *config.Config) error {
		i := slices.IndexFunc(c.Aliases, func(x config.Alias) bool { return x.Name == a.Name })
		if i >= 0 {
			c.Aliases[i] = a
		} else {
			c.Aliases = append(c.Aliases, a)
			slices.SortFunc(c.Aliases, func(x, y config.Alias) int { return strings.Compare(x.Name, y.Name) })
		}
		for _, node := range c.NodeIDs() {
			if _, _, err := c.Hosts(node).Lookup(a.Name); errors.Is(err, config.ErrAliasLoop) {
				return &config.FieldError{Field: "address", Msg: err.Error()}
			}
		}
		return m.firstProblem(c)
	})
	if err != nil {
		return a, err
	}
	m.sync(before.Forward, cfg.Forward)
	slog.Info("alias saved", "alias", a.Name)
	m.publish("reloaded", "")
	return a, nil
}

// DeleteAlias removes an alias that no rule or other alias refers to.
func (m *Manager) DeleteAlias(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	name = strings.ToLower(name)
	_, err := m.store.Update(func(c *config.Config) error {
		i := slices.IndexFunc(c.Aliases, func(x config.Alias) bool { return x.Name == name })
		if i < 0 {
			return ErrAliasNotFound
		}
		if user := AliasUser(c, name); user != "" {
			return &ConflictError{Msg: fmt.Sprintf("alias %q is used by %s", name, user)}
		}
		c.Aliases = slices.Delete(c.Aliases, i, i+1)
		return nil
	})
	if err != nil {
		return err
	}
	slog.Info("alias deleted", "alias", name)
	m.publish("reloaded", "")
	return nil
}

// AliasUser names a rule or alias that refers to the alias name, or "".
func AliasUser(c *config.Config, name string) string {
	for _, r := range c.Forward {
		if strings.EqualFold(r.LocalHost, name) || strings.EqualFold(r.TargetHost, name) {
			return fmt.Sprintf("rule %q", r.ID)
		}
	}
	for _, a := range c.Aliases {
		if a.Name == name {
			continue
		}
		refs := strings.EqualFold(a.Address, name)
		for _, v := range a.Nodes {
			refs = refs || strings.EqualFold(v, name)
		}
		if refs {
			return fmt.Sprintf("alias %q", a.Name)
		}
	}
	return ""
}

// Place resolves a rule for this node; see config.Hosts.Place.
func (m *Manager) Place(r config.Rule) (config.Rule, string, error) { return m.hosts().Place(r) }
