package config

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// Alias names an address in the shared state, like an entry in a hosts
// file. Rules may use the name wherever they take a host. Nodes gives the
// address per node ID; nodes without an entry use Address.
type Alias struct {
	Name    string            `json:"name"`
	Address string            `json:"address,omitempty"`
	Nodes   map[string]string `json:"nodes,omitempty"`
	Remark  string            `json:"remark,omitempty"`
}

// ErrAliasLoop means aliases refer to each other in a cycle.
var ErrAliasLoop = errors.New("aliases refer to each other in a loop")

// AliasSelf stands for the address of the node that resolves it.
const AliasSelf = "self"

// Normalize lowercases the name, as host names are case-insensitive, and
// drops empty per-node entries.
func (a *Alias) Normalize() {
	a.Name = strings.ToLower(strings.TrimSpace(a.Name))
	a.Address = strings.TrimSpace(a.Address)
	a.Remark = strings.TrimSpace(a.Remark)
	for id, v := range a.Nodes {
		if v = strings.TrimSpace(v); v == "" {
			delete(a.Nodes, id)
		} else {
			a.Nodes[id] = v
		}
	}
	if len(a.Nodes) == 0 {
		a.Nodes = nil
	}
}

func (a *Alias) Validate() error {
	if a.Name != strings.ToLower(a.Name) || !validHost(a.Name) {
		return &FieldError{"name", "use a lowercase host name: letters, digits, '-', '_' and '.'"}
	}
	if _, err := netip.ParseAddr(a.Name); err == nil {
		return &FieldError{"name", "an alias name cannot be an IP address"}
	}
	if a.Name == AliasSelf || a.Name == "localhost" {
		return &FieldError{"name", fmt.Sprintf("%q is reserved", a.Name)}
	}
	if a.Address == "" && len(a.Nodes) == 0 {
		return &FieldError{"address", "give an address, for all nodes or per node"}
	}
	if a.Address != "" && !validHost(a.Address) {
		return &FieldError{"address", "use an IP address, host name or alias"}
	}
	for id, v := range a.Nodes {
		if ValidateID(RuleID(id)) != nil {
			return &FieldError{"nodes", fmt.Sprintf("invalid node id %q", id)}
		}
		if !validHost(v) {
			return &FieldError{"nodes." + id, "use an IP address, host name or alias"}
		}
	}
	if len(a.Remark) > 256 {
		return &FieldError{"remark", "remark must be at most 256 characters"}
	}
	return nil
}

// Hosts resolves alias names as one node sees them.
type Hosts struct {
	// Node is the node the names are resolved for.
	Node string
	// Nodes maps the ID of each cluster member to its LAN address.
	Nodes   map[string]string
	Aliases map[string]Alias
}

// NodeIDs lists this node and its peer, or this node alone when standalone.
func (c *Config) NodeIDs() []string {
	ids := []string{c.Node.ID}
	if c.Cluster != nil {
		ids = append(ids, c.Cluster.PeerID)
	}
	return ids
}

// Hosts returns the resolver for node, one of NodeIDs.
func (c *Config) Hosts(node string) Hosts {
	h := Hosts{Node: node, Nodes: map[string]string{}, Aliases: make(map[string]Alias, len(c.Aliases))}
	if cc := c.Cluster; cc != nil {
		h.Nodes[c.Node.ID] = cc.Address
		h.Nodes[cc.PeerID] = cc.PeerAddress
	}
	for _, a := range c.Aliases {
		h.Aliases[a.Name] = a
	}
	return h
}

// Builtin reports whether name is resolved without the alias table: self
// and the IDs of the cluster members.
func (h Hosts) Builtin(name string) bool {
	if strings.EqualFold(name, AliasSelf) {
		return true
	}
	for id := range h.Nodes {
		if strings.EqualFold(name, id) {
			return true
		}
	}
	return false
}

// Lookup resolves name to an IP address or a DNS host name. ok is false when
// name is no alias and stands for itself.
func (h Hosts) Lookup(name string) (addr string, ok bool, err error) {
	addr = name
	for depth := 0; ; depth++ {
		if depth > 8 {
			return "", true, fmt.Errorf("alias %q: %w", name, ErrAliasLoop)
		}
		next, found, err := h.step(addr)
		if err != nil || !found {
			return addr, ok, err
		}
		addr, ok = next, true
	}
}

func (h Hosts) step(name string) (string, bool, error) {
	if name == "" {
		return "", false, nil
	}
	if _, err := netip.ParseAddr(strings.Trim(name, "[]")); err == nil {
		return "", false, nil
	}
	lower := strings.ToLower(name)
	if lower == AliasSelf {
		if a := h.Nodes[h.Node]; a != "" {
			return a, true, nil
		}
		return "127.0.0.1", true, nil
	}
	for id, a := range h.Nodes {
		if strings.EqualFold(id, name) && a != "" {
			return a, true, nil
		}
	}
	a, found := h.Aliases[lower]
	if !found {
		return "", false, nil
	}
	if v := a.Nodes[h.Node]; v != "" {
		return v, true, nil
	}
	if a.Address == "" {
		return "", true, fmt.Errorf("alias %q has no address on node %s", a.Name, h.Node)
	}
	return a.Address, true, nil
}

// Place returns r with alias names replaced by the addresses they stand for
// on this node. elsewhere names the other cluster member whose address r
// listens on; such a rule runs only there.
func (h Hosts) Place(r Rule) (effective Rule, elsewhere string, err error) {
	effective = r
	if effective.LocalHost, _, err = h.Lookup(r.LocalHost); err != nil {
		return r, "", &FieldError{"localHost", err.Error()}
	}
	if effective.TargetHost, _, err = h.Lookup(r.TargetHost); err != nil {
		return r, "", &FieldError{"targetHost", err.Error()}
	}
	if listen, err := netip.ParseAddr(strings.Trim(effective.LocalHost, "[]")); err == nil {
		ids := make([]string, 0, len(h.Nodes))
		for id := range h.Nodes {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if a, err := netip.ParseAddr(h.Nodes[id]); err == nil && id != h.Node && a == listen.Unmap() {
				return effective, id, nil
			}
		}
	}
	return effective, "", effective.Validate()
}
