package api

import (
	"strings"
	"testing"

	"github.com/lieyanc/FireGateway/internal/gost"
)

func newGostHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	gm, err := gost.NewManager(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gm.Shutdown)
	h.srv.Gost = gm
	return h
}

func TestGostAPIAuthAndLifecycle(t *testing.T) {
	h := newGostHarness(t)

	// Unauthenticated request rejected.
	if code, _ := h.do(t, "GET", "/api/gost/status", ""); code != 401 {
		t.Fatalf("expected 401 unauthenticated, got %d", code)
	}

	h.setup(t)

	// Status & config accessible to admin.
	code, st := h.do(t, "GET", "/api/gost/status", "")
	if code != 200 || st["state"] != "stopped" {
		t.Fatalf("GET /api/gost/status: %d %v", code, st)
	}
	code, cfgResp := h.do(t, "GET", "/api/gost/config", "")
	if code != 200 || cfgResp["config"] == nil || cfgResp["detected"] == nil {
		t.Fatalf("GET /api/gost/config: %d %v", code, cfgResp)
	}

	// Reject plaintext mode.
	if code, out := h.do(t, "PUT", "/api/gost/config", `{"mode":"tcp"}`); code != 400 || out["field"] != "mode" {
		t.Fatalf("expected 400 validation on plaintext mode, got %d %v", code, out)
	}

	// Reject public CIDR in ACL.
	if code, out := h.do(t, "PUT", "/api/gost/config", `{"acl":{"cidrs":["1.1.1.0/24"],"blockLoopback":true,"bypassResolved":true}}`); code != 400 {
		t.Fatalf("expected 400 validation on public CIDR, got %d %v", code, out)
	}

	// Save valid config.
	code, out := h.do(t, "PUT", "/api/gost/config", `{"mode":"mtls","listenPort":18443,"publicHost":"home.example.com","httpEnabled":true,"httpListenPort":18444,"acl":{"cidrs":["192.168.1.0/24"],"domains":["home.arpa"],"blockLoopback":true,"bypassResolved":true}}`)
	if code != 200 {
		t.Fatalf("PUT /api/gost/config: %d %v", code, out)
	}

	// Partial ACL patch without booleans must keep blockLoopback & bypassResolved enabled.
	code, partialOut := h.do(t, "PUT", "/api/gost/config", `{"acl":{"cidrs":["192.168.1.0/24","10.0.0.0/8"]}}`)
	if code != 200 {
		t.Fatalf("partial PUT /api/gost/config: %d %v", code, partialOut)
	}
	partialCfg, _ := partialOut["config"].(map[string]any)
	partialACL, _ := partialCfg["acl"].(map[string]any)
	if partialACL["blockLoopback"] != true || partialACL["bypassResolved"] != true {
		t.Fatalf("partial ACL update cleared security flags: %v", partialACL)
	}

	// Generate self-signed cert.
	code, certResp := h.do(t, "POST", "/api/gost/cert/self-signed", `{"commonName":"home.example.com"}`)
	if code != 200 {
		t.Fatalf("POST /api/gost/cert/self-signed: %d %v", code, certResp)
	}
	certMap, _ := certResp["certificate"].(map[string]any)
	fp, _ := certMap["fingerprint"].(string)
	if len(fp) != 64 {
		t.Fatalf("expected 64-char sha256 fingerprint, got %q", fp)
	}

	// Create credential (auto-generated).
	code, credResp := h.do(t, "POST", "/api/gost/credentials", `{"remark":"PC + Android"}`)
	if code != 201 {
		t.Fatalf("POST /api/gost/credentials: %d %v", code, credResp)
	}
	item, _ := credResp["item"].(map[string]any)
	id, _ := item["id"].(string)
	pw, _ := credResp["password"].(string)
	if id == "" || len(pw) < 16 {
		t.Fatalf("expected id and password on create, got %v", credResp)
	}

	// List credentials must NOT leak plaintext password.
	code, listResp := h.do(t, "GET", "/api/gost/credentials", "")
	if code != 200 {
		t.Fatalf("GET /api/gost/credentials: %d", code)
	}
	items, _ := listResp["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 credential, got %d", len(items))
	}
	first, _ := items[0].(map[string]any)
	if _, leaked := first["password"]; leaked {
		t.Fatalf("password leaked in GET /api/gost/credentials")
	}

	// Export FireX config.
	if code, _ := h.do(t, "POST", "/api/gost/credentials/"+id+"/export", `{"server":"bad server"}`); code != 400 {
		t.Fatalf("expected 400 on invalid export server override, got %d", code)
	}
	code, expResp := h.do(t, "POST", "/api/gost/credentials/"+id+"/export", `{}`)
	if code != 200 {
		t.Fatalf("POST export: %d %v", code, expResp)
	}
	relayYAML, _ := expResp["relayYaml"].(string)
	if !strings.Contains(relayYAML, "type: gost-relay") || !strings.Contains(relayYAML, "mux: true") || !strings.Contains(relayYAML, fp) {
		t.Fatalf("unexpected relayYaml:\n%s", relayYAML)
	}
	if expResp["httpForm"] == nil {
		t.Fatalf("expected httpForm when httpEnabled=true")
	}

	// Rotate password.
	code, rotResp := h.do(t, "POST", "/api/gost/credentials/"+id+"/rotate", `{}`)
	if code != 200 || rotResp["password"] == pw {
		t.Fatalf("rotate failed: %d %v", code, rotResp)
	}

	// Delete credential.
	if code, _ := h.do(t, "DELETE", "/api/gost/credentials/"+id, ""); code != 204 {
		t.Fatalf("DELETE credential: %d", code)
	}

	// Logs endpoint.
	if code, _ := h.do(t, "GET", "/api/gost/logs", ""); code != 200 {
		t.Fatalf("GET /api/gost/logs: %d", code)
	}
}

func TestGostAPIForbiddenForTenantMembers(t *testing.T) {
	h := newGostHarness(t)
	h.setup(t)

	// Create a tenant and a member user, then sign in as the member.
	if code, out := h.do(t, "POST", "/api/tenants", `{"id":"t1","name":"Team 1","portRanges":[[20000,20010]],"quota":{}}`); code != 201 {
		t.Fatalf("create tenant: %d %v", code, out)
	}
	if code, out := h.do(t, "POST", "/api/users", `{"username":"member1","password":"password123","role":"member","tenantId":"t1"}`); code != 201 {
		t.Fatalf("create member: %d %v", code, out)
	}
	if code, out := h.do(t, "POST", "/api/auth/login", `{"username":"member1","password":"password123"}`); code != 200 {
		t.Fatalf("login member: %d %v", code, out)
	}

	for _, ep := range []struct{ method, path string }{
		{"GET", "/api/gost/status"},
		{"GET", "/api/gost/config"},
		{"PUT", "/api/gost/config"},
		{"GET", "/api/gost/credentials"},
		{"POST", "/api/gost/credentials"},
		{"GET", "/api/gost/logs"},
	} {
		if code, _ := h.do(t, ep.method, ep.path, `{}`); code != 403 {
			t.Fatalf("expected 403 for member on %s %s, got %d", ep.method, ep.path, code)
		}
	}
}
