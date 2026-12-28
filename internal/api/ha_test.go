package api

import (
	"strings"
	"testing"
)

func TestNodeAliasesAPIAndReadiness(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/api/node", "/api/cluster", "/api/aliases"} {
		if code, _ := h.do(t, "GET", path, ""); code != 401 {
			t.Fatalf("%s was public", path)
		}
	}
	if code, _ := h.do(t, "GET", "/ready", ""); code != 503 {
		t.Fatalf("empty gateway ready: %d", code)
	}
	h.setup(t)
	if code, out := h.do(t, "GET", "/api/cluster", ""); code != 200 || out["role"] != "standalone" || out["mode"] != "standalone" {
		t.Fatalf("cluster status: %d %v", code, out)
	}
	for _, body := range []string{`{"address":"1.2.3.4"}`, `{}`} {
		name := "Self"
		if body == `{}` {
			name = "empty"
		}
		if code, _ := h.do(t, "PUT", "/api/aliases/"+name, body); code != 400 {
			t.Fatalf("invalid alias %s accepted: %d", name, code)
		}
	}
	if code, out := h.do(t, "PUT", "/api/aliases/svc", `{"address":"127.0.0.1","remark":"local service"}`); code != 200 || out["name"] != "svc" {
		t.Fatalf("alias: %d %v", code, out)
	}
	if code, out := h.do(t, "POST", "/api/rules", `{"id":"web","type":"tcp","status":"inactive","localHost":"self","localPort":8000,"targetHost":"svc","targetPort":9000}`); code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	_, out := h.do(t, "GET", "/api/node", "")
	placed := out["rules"].([]any)[0].(map[string]any)
	if placed["localHost"] != "127.0.0.1" || placed["targetHost"] != "127.0.0.1" || placed["node"] != nil {
		t.Fatalf("placement: %v", placed)
	}
	if _, ok := out["auth"]; ok {
		t.Fatal("node endpoint exposes credentials")
	}
	_, out = h.do(t, "GET", "/api/rules/web", "")
	if out["targetHost"] != "svc" {
		t.Fatal("alias resolution leaked into the shared rule")
	}
	_, out = h.do(t, "GET", "/api/aliases", "")
	if b := out["builtin"].([]any); len(b) != 1 || b[0].(map[string]any)["name"] != "self" {
		t.Fatalf("standalone built-ins: %v", b)
	}
	if code, out := h.do(t, "DELETE", "/api/aliases/svc", ""); code != 409 || !strings.Contains(out["message"].(string), `rule "web"`) {
		t.Fatalf("deleted an alias in use: %d %v", code, out)
	}
	if code, _ := h.do(t, "DELETE", "/api/rules/web", ""); code != 204 {
		t.Fatal("delete rule")
	}
	if code, _ := h.do(t, "DELETE", "/api/aliases/svc", ""); code != 204 {
		t.Fatal("delete unused alias")
	}
	if code, _ := h.do(t, "DELETE", "/api/aliases/svc", ""); code != 404 {
		t.Fatal("deleted a missing alias")
	}
	if code, out := h.do(t, "DELETE", "/api/node/overrides", ""); code != 200 || len(out["legacyOverrides"].([]any)) != 0 {
		t.Fatalf("clear overrides: %d %v", code, out)
	}
	if code, _ := h.do(t, "POST", "/api/cluster/switchover", `{"target":"a"}`); code != 400 {
		t.Fatal("switchover without a cluster")
	}
	if code, snap := h.do(t, "GET", "/api/cluster/snapshot", ""); code != 200 {
		t.Fatalf("cluster snapshot: %d %v", code, snap)
	} else if _, hasAccess := snap["access"]; hasAccess {
		t.Fatalf("cluster snapshot leaked access credentials: %v", snap)
	}
}
