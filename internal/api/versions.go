package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lieyanc/FireGateway/internal/config"
	"github.com/lieyanc/FireGateway/internal/gateway"
)

// ruleMutation reports whether a request changes the shared rules; those
// writes honor If-Match.
func ruleMutation(method, p string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		return false
	}
	if p == "/api/rules" || p == "/api/rules/import" || p == "/api/rules/batch" {
		return true
	}
	if strings.HasPrefix(p, "/api/rules/") && !strings.HasSuffix(p, "/restart") && !strings.HasPrefix(p, "/api/rules/import/") {
		return method == http.MethodPut || method == http.MethodDelete || strings.HasSuffix(p, "/enable") || strings.HasSuffix(p, "/disable")
	}
	return false
}

// ruleVersion digests the rules a scope can see; a tenant's version also
// covers its own limits. Changes outside the scope do not alter it.
func ruleVersion(scope gateway.Scope, set config.RuleSet) string {
	view := struct {
		Rules  []config.Rule  `json:"rules"`
		Tenant *config.Tenant `json:"tenant,omitempty"`
	}{Rules: []config.Rule{}}
	for _, r := range set.Rules {
		if scope.Owns(&r) {
			view.Rules = append(view.Rules, r)
		}
	}
	if scope.Tenant != "" && set.Access != nil {
		view.Tenant = set.Access.Tenant(scope.Tenant)
	}
	b, _ := json.Marshal(view)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// withRuleVersion refuses a rule write whose If-Match names a version of the
// rules other than the current one, so an edit based on a stale list, e.g.
// one changed meanwhile on the peer, is not applied blindly. Replies carry
// the version after the write.
func (s *Server) withRuleVersion(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ruleMutation(r.Method, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if want := strings.Trim(r.Header.Get("If-Match"), `"`); want != "" && ruleVersion(scopeOf(r), s.Store.Rules().Snapshot()) != want {
			failErr(w, config.ErrRevisionConflict)
			return
		}
		next.ServeHTTP(&versionWriter{ResponseWriter: w, version: func() string { return ruleVersion(scopeOf(r), s.Store.Rules().Snapshot()) }}, r)
	})
}

// versionWriter sets the ETag when the handler, done with its write, sends
// the reply header.
type versionWriter struct {
	http.ResponseWriter
	version func() string
	done    bool
}

func (w *versionWriter) WriteHeader(status int) {
	if !w.done {
		w.done = true
		if status < 300 {
			w.Header().Set("ETag", `"`+w.version()+`"`)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *versionWriter) Write(b []byte) (int, error) {
	if !w.done {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}
