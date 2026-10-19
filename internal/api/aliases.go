package api

import (
	"net/http"

	"github.com/lieyanc/FireGateway/internal/auth"
	"github.com/lieyanc/FireGateway/internal/config"
	"github.com/lieyanc/FireGateway/internal/gateway"
)

type aliasView struct {
	config.Alias
	// Resolved is the address the alias stands for on each node; Errors
	// holds the nodes where it cannot be resolved.
	Resolved map[string]string `json:"resolved"`
	Errors   map[string]string `json:"errors,omitempty"`
	// UsedBy names a rule or alias that refers to this one.
	UsedBy string `json:"usedBy,omitempty"`
}

type nodeView struct {
	ID      string `json:"id"`
	Address string `json:"address,omitempty"`
	Self    bool   `json:"self"`
}

func resolve(c *config.Config, name string) (map[string]string, map[string]string) {
	resolved, errs := map[string]string{}, map[string]string{}
	for _, node := range c.NodeIDs() {
		if addr, _, err := c.Hosts(node).Lookup(name); err != nil {
			errs[node] = err.Error()
		} else {
			resolved[node] = addr
		}
	}
	if len(errs) == 0 {
		errs = nil
	}
	return resolved, errs
}

// listAliases returns the alias table, the built-in names and what each
// name stands for on every node.
func (s *Server) listAliases(w http.ResponseWriter, r *http.Request) {
	c := s.Store.Get()
	nodes := []nodeView{}
	builtin := []aliasView{}
	self, _ := resolve(c, config.AliasSelf)
	builtin = append(builtin, aliasView{Alias: config.Alias{Name: config.AliasSelf}, Resolved: self})
	h := c.Hosts(c.Node.ID)
	for _, id := range c.NodeIDs() {
		nodes = append(nodes, nodeView{ID: id, Address: h.Nodes[id], Self: id == c.Node.ID})
		if addr := h.Nodes[id]; addr != "" {
			resolved, _ := resolve(c, id)
			builtin = append(builtin, aliasView{Alias: config.Alias{Name: id, Address: addr}, Resolved: resolved})
		}
	}
	items := []aliasView{}
	for _, a := range c.Aliases {
		resolved, errs := resolve(c, a.Name)
		items = append(items, aliasView{Alias: a, Resolved: resolved, Errors: errs, UsedBy: gateway.AliasUser(c, a.Name)})
	}
	if !auth.FromContext(r.Context()).Admin() {
		// Members pick names for their rules; addresses of the network and
		// other tenants' rules are not theirs to see.
		for i := range nodes {
			nodes[i].Address = ""
		}
		for _, list := range [][]aliasView{builtin, items} {
			for i := range list {
				list[i] = aliasView{Alias: config.Alias{Name: list[i].Name}, Resolved: map[string]string{}}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "builtin": builtin, "items": items})
}

func (s *Server) putAlias(w http.ResponseWriter, r *http.Request) {
	var a config.Alias
	if !decode(w, r, &a, 16<<10) {
		return
	}
	a.Name = r.PathValue("name")
	saved, err := s.Manager.PutAlias(a)
	if err != nil {
		failErr(w, err)
		return
	}
	c := s.Store.Get()
	resolved, errs := resolve(c, saved.Name)
	writeJSON(w, http.StatusOK, aliasView{Alias: saved, Resolved: resolved, Errors: errs, UsedBy: gateway.AliasUser(c, saved.Name)})
}

func (s *Server) deleteAlias(w http.ResponseWriter, r *http.Request) {
	if err := s.Manager.DeleteAlias(r.PathValue("name")); err != nil {
		failErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
