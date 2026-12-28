package gost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lieyanc/FireGateway/internal/config"
)

func TestValidationSecurityBaselines(t *testing.T) {
	base := DefaultState(NetworkHints{CIDRs: []string{"192.168.1.0/24"}})
	base.Normalize()
	if err := base.Validate(); err != nil {
		t.Fatalf("default state should be valid: %v", err)
	}

	// Plaintext modes must be rejected.
	for _, badMode := range []string{"tcp", "relay", "http", "ws", "plain"} {
		st := base.Clone()
		st.Mode = badMode
		if err := st.Validate(); err == nil {
			t.Fatalf("expected plaintext/invalid mode %q to be rejected", badMode)
		}
	}

	// Invalid ports rejected.
	for _, badPort := range []int{0, -1, 65536, 70000} {
		st := base.Clone()
		st.ListenPort = badPort
		if err := st.Validate(); err == nil {
			t.Fatalf("expected invalid port %d to be rejected", badPort)
		}
	}

	// HTTP+TLS port collision with relay port rejected.
	st := base.Clone()
	st.HTTPEnabled = true
	st.HTTPListenPort = st.ListenPort
	if err := st.Validate(); err == nil {
		t.Fatalf("expected duplicate httpListenPort to be rejected")
	}

	// Empty ACL CIDR list must be rejected (Fail-Closed).
	st = base.Clone()
	st.ACL.CIDRs = nil
	if err := st.Validate(); err == nil {
		t.Fatalf("expected empty ACL CIDR list to be rejected")
	}

	// Catch-all and public CIDRs must be rejected.
	for _, badCIDR := range []string{"0.0.0.0/0", "::/0", "1.1.1.1/32", "8.8.8.0/24", "192.0.2.0/24", "169.254.0.0/16"} {
		st := base.Clone()
		st.ACL.CIDRs = []string{badCIDR}
		if err := st.Validate(); err == nil {
			t.Fatalf("expected forbidden CIDR %q to be rejected", badCIDR)
		}
	}

	// Loopback CIDR rejected while blockLoopback=true, allowed when explicitly false.
	st = base.Clone()
	st.ACL.CIDRs = []string{"127.0.0.0/8"}
	st.ACL.BlockLoopback = true
	if err := st.Validate(); err == nil {
		t.Fatalf("expected loopback CIDR to be rejected when blockLoopback=true")
	}
	st.ACL.BlockLoopback = false
	if err := st.Validate(); err != nil {
		t.Fatalf("expected loopback CIDR to be allowed when blockLoopback=false: %v", err)
	}

	// Private IPv4 & IPv6 ULA & CGNAT ranges accepted.
	st = base.Clone()
	st.ACL.CIDRs = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.50.0/24", "100.64.0.0/10", "fd00::/8"}
	st.ACL.Domains = []string{"*.home.arpa", ".lan", "corp.internal"}
	st.Normalize()
	if err := st.Validate(); err != nil {
		t.Fatalf("expected valid private CIDRs and domains: %v", err)
	}
	if len(st.ACL.Domains) != 3 || st.ACL.Domains[0] != "home.arpa" || st.ACL.Domains[1] != "lan" {
		t.Fatalf("unexpected normalized domains: %v", st.ACL.Domains)
	}

	// Port conflict detection against FireGateway rules and API.
	rules := []config.Rule{
		{ID: "1", Type: "tcp", Status: config.StatusActive, LocalHost: "0.0.0.0", LocalPort: 8443, TargetHost: "192.168.1.2", TargetPort: 8443},
	}
	if err := base.CheckPortConflicts(rules, 8080); err == nil {
		t.Fatalf("expected conflict with active TCP rule on port 8443")
	}
	if err := base.CheckPortConflicts(nil, 8443); err == nil {
		t.Fatalf("expected conflict with API port 8443")
	}

	// BinaryPath validation: reject relative, traversal, and non-gost binaries.
	for _, badBin := range []string{"gost", "./gost", "/usr/bin/../bin/gost", "/bin/sh", "/usr/bin/python3"} {
		st := base.Clone()
		st.BinaryPath = badBin
		if err := st.Validate(); err == nil {
			t.Fatalf("expected invalid binaryPath %q to be rejected", badBin)
		}
	}
	st = base.Clone()
	st.BinaryPath = "/usr/local/bin/gost"
	if err := st.Validate(); err != nil {
		t.Fatalf("expected canonical /usr/local/bin/gost to be accepted: %v", err)
	}
}

func TestGenerateYAML(t *testing.T) {
	st := DefaultState(NetworkHints{CIDRs: []string{"192.168.10.0/24"}})
	st.Mode = ModeMTLS
	st.ListenPort = 8443
	st.HTTPEnabled = true
	st.HTTPListenPort = 8444
	st.NoDelay = true
	st.UDPBufferSize = 8192
	st.ACL.Domains = []string{"home.arpa"}
	st.Credentials = []Credential{
		{ID: "c1", Username: "alice", Password: "super-secret-password-1", Enabled: true},
		{ID: "c2", Username: "disabled_user", Password: "should-not-appear-2", Enabled: false},
	}

	// Non-loopback API address must be refused.
	if _, err := GenerateYAML(st, "/tmp/c.crt", "/tmp/c.key", &InternalAPIConfig{
		Addr: "0.0.0.0:18080", Username: "u", Password: "p",
	}); err == nil {
		t.Fatalf("expected non-loopback GOST API address to be rejected")
	}

	y, err := GenerateYAML(st, "/data/gost/certs/server.crt", "/data/gost/certs/server.key", &InternalAPIConfig{
		Addr: "127.0.0.1:18080", Username: "apiu", Password: "apipassword",
	})
	if err != nil {
		t.Fatalf("GenerateYAML failed: %v", err)
	}

	for _, want := range []string{
		`addr: "127.0.0.1:18080"`,
		`name: "lan-allow"`,
		`whitelist: true`,
		`"192.168.10.0/24"`,
		`".home.arpa"`,
		`name: "loopback-deny"`,
		`whitelist: false`,
		`"127.0.0.0/8"`,
		`"::1/128"`,
		`"::/128"`,
		`bypass.resolved: true`,
		`type: "relay"`,
		`type: "mtls"`,
		`nodelay: true`,
		`udpBufferSize: 8192`,
		`bind: false`,
		`type: "http"`,
		`probeResist: "code:404"`,
		`username: "alice"`,
	} {
		if !strings.Contains(y, want) {
			t.Errorf("generated YAML missing %q:\n%s", want, y)
		}
	}
	if strings.Contains(y, "disabled_user") || strings.Contains(y, "should-not-appear-2") {
		t.Errorf("disabled credential leaked into generated YAML")
	}

	// Zero enabled credentials must still emit a fail-closed dummy auther.
	st.Credentials = nil
	yEmpty, err := GenerateYAML(st, "/tmp/c.crt", "/tmp/c.key", nil)
	if err != nil {
		t.Fatalf("GenerateYAML with empty creds failed: %v", err)
	}
	if !strings.Contains(yEmpty, `__disabled_`) {
		t.Errorf("expected fail-closed dummy auther when no credentials enabled:\n%s", yEmpty)
	}
}

func TestCertSelfSignedAndImport(t *testing.T) {
	dir := t.TempDir()
	info, err := GenerateSelfSignedCert(dir, SelfSignedOptions{
		CommonName:   "home.example.com",
		Hosts:        []string{"home.example.com", "203.0.113.10"},
		ValidityDays: 365,
	})
	if err != nil {
		t.Fatalf("GenerateSelfSignedCert: %v", err)
	}
	if !info.Available || !info.SelfSigned || info.Expired {
		t.Fatalf("unexpected cert info: %+v", info)
	}
	if len(info.Fingerprint) != 64 {
		t.Fatalf("expected 64-char sha256 fingerprint, got %q", info.Fingerprint)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(info.KeyFile)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected key file mode 0600, got %o", fi.Mode().Perm())
		}
	}

	// Re-import the same PEM into another dir.
	certPEM, _ := os.ReadFile(info.CertFile)
	keyPEM, _ := os.ReadFile(info.KeyFile)
	dir2 := t.TempDir()
	imported, err := ImportCertPair(dir2, certPEM, keyPEM)
	if err != nil {
		t.Fatalf("ImportCertPair: %v", err)
	}
	if imported.Fingerprint != info.Fingerprint {
		t.Fatalf("fingerprint mismatch after import")
	}

	// Invalid PEM must be rejected.
	if _, err := ImportCertPair(dir2, []byte("not a cert"), keyPEM); err == nil {
		t.Fatalf("expected invalid PEM to be rejected")
	}
}

func TestFireXExportFormat(t *testing.T) {
	dir := t.TempDir()
	cert, err := GenerateSelfSignedCert(dir, SelfSignedOptions{CommonName: "gw.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	st := DefaultState(NetworkHints{CIDRs: []string{"192.168.1.0/24"}})
	st.Mode = ModeMTLS
	st.ListenPort = 8443
	st.PublicHost = "gw.example.com"
	st.PublicPort = 9443
	st.HTTPEnabled = true
	st.HTTPListenPort = 8444
	st.ACL.Domains = []string{"home.arpa"}
	cred := Credential{ID: "c1", Username: "fg_user1", Password: "secret#password!123", Enabled: true}
	hints := NetworkHints{CIDRs: []string{"192.168.1.0/24"}, DNSServers: []string{"192.168.1.1"}}

	exp := BuildFireXExport(st, cred, cert, hints, ExportOptions{})
	for _, want := range []string{
		"type: gost-relay",
		"server: gw.example.com",
		"port: 9443",
		`username: "fg_user1"`,
		`password: "secret#password!123"`,
		"tls: true",
		"udp: true",
		"mux: true",
		"sni: gw.example.com",
		`fingerprint: "` + cert.Fingerprint + `"`,
	} {
		if !strings.Contains(exp.RelayYAML, want) {
			t.Errorf("RelayYAML missing %q:\n%s", want, exp.RelayYAML)
		}
	}
	if strings.Contains(exp.RelayYAML, "forward:") {
		t.Errorf("RelayYAML must NOT contain forward:")
	}
	if strings.HasPrefix(exp.RelayYAML, "name:") || strings.Contains(exp.RelayYAML, "\nname:") {
		t.Errorf("RelayYAML must NOT contain name:")
	}
	if strings.Contains(exp.RelayYAML, "skip-cert-verify") {
		t.Errorf("RelayYAML should use fingerprint pinning instead of skip-cert-verify by default")
	}
	if exp.HTTPForm == nil || exp.HTTPForm.Port != 8444 || !exp.HTTPForm.TLS {
		t.Fatalf("expected HTTPForm when httpEnabled=true, got %+v", exp.HTTPForm)
	}
	if !strings.Contains(exp.Routing.RulesText, "IP-CIDR,192.168.1.0/24,no-resolve") ||
		!strings.Contains(exp.Routing.RulesText, "DOMAIN-SUFFIX,home.arpa") {
		t.Errorf("unexpected routing rules: %s", exp.Routing.RulesText)
	}

	// Plain TLS mode (non-mtls) must NOT emit mux: true.
	st.Mode = ModeTLS
	expTLS := BuildFireXExport(st, cred, cert, hints, ExportOptions{})
	if strings.Contains(expTLS.RelayYAML, "mux: true") {
		t.Errorf("mode=tls must not emit mux: true:\n%s", expTLS.RelayYAML)
	}
}

func TestStorePermissionsAndCredentialsCRUD(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	c1, err := mgr.CreateCredential(ctx, CredentialInput{Remark: "PC + Phone"})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if c1.Username == "" || len(c1.Password) < 16 {
		t.Fatalf("expected strong auto-generated username & password, got %+v", c1)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, "gost", "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected state.json mode 0600, got %o", fi.Mode().Perm())
		}
	}

	// Duplicate username rejected.
	if _, err := mgr.CreateCredential(ctx, CredentialInput{Username: c1.Username, Password: "anotherpassword123"}); err == nil {
		t.Fatalf("expected duplicate username conflict")
	}

	// List must redact password.
	list := mgr.ListCredentials()
	if len(list) != 1 || !list[0].PasswordSet || list[0].Remark != "PC + Phone" {
		t.Fatalf("unexpected list: %+v", list)
	}

	// Disable and rotate.
	disabled := false
	v, err := mgr.UpdateCredential(ctx, c1.ID, CredentialPatch{Enabled: &disabled})
	if err != nil || v.Enabled {
		t.Fatalf("UpdateCredential: %v %+v", err, v)
	}
	rot, err := mgr.RotateCredential(ctx, c1.ID, "")
	if err != nil || rot.Password == c1.Password || rot.RotatedAt == nil {
		t.Fatalf("RotateCredential failed: %v %+v", err, rot)
	}

	// Delete.
	if err := mgr.DeleteCredential(ctx, c1.ID); err != nil {
		t.Fatalf("DeleteCredential: %v", err)
	}
	if len(mgr.ListCredentials()) != 0 {
		t.Fatalf("expected 0 credentials after delete")
	}

	// Log sanitization.
	san := SanitizeLogLine(`Authorization: Basic dXNlcjpwYXNz password="secret123" raw=MySuperSecret99`, []string{"MySuperSecret99"})
	if strings.Contains(san, "dXNlcjpwYXNz") || strings.Contains(san, "secret123") || strings.Contains(san, "MySuperSecret99") {
		t.Fatalf("log sanitization failed: %s", san)
	}
}

func TestPartialPatchPreservesSecurityDefaultsAndRollback(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Partial ACL patch specifying only cidrs must NOT reset blockLoopback/bypassResolved to false.
	newCIDRs := []string{"10.10.0.0/16"}
	cfg, err := mgr.UpdateConfig(ctx, ConfigPatch{
		ACL: &ACLPatch{CIDRs: &newCIDRs},
	})
	if err != nil {
		t.Fatalf("partial ACL UpdateConfig failed: %v", err)
	}
	if !cfg.ACL.BlockLoopback || !cfg.ACL.BypassResolved {
		t.Fatalf("partial ACL patch silently disabled security booleans: %+v", cfg.ACL)
	}
	if len(cfg.ACL.CIDRs) != 1 || cfg.ACL.CIDRs[0] != "10.10.0.0/16" {
		t.Fatalf("unexpected CIDRs: %v", cfg.ACL.CIDRs)
	}

	// Partial TLS patch specifying only SNI must preserve mode & minVersion.
	sni := "home.example.com"
	cfg, err = mgr.UpdateConfig(ctx, ConfigPatch{
		TLS: &TLSPatch{SNI: &sni},
	})
	if err != nil {
		t.Fatalf("partial TLS UpdateConfig failed: %v", err)
	}
	if cfg.TLS.Mode != TLSModeSelfSigned || cfg.TLS.MinVersion != TLSVersion12 || cfg.TLS.SNI != sni {
		t.Fatalf("partial TLS patch clobbered fields: %+v", cfg.TLS)
	}

	// StartService failure (missing binary) must roll back Enabled to false.
	missingBin := filepath.Join(dir, "nonexistent", "gost")
	_, err = mgr.UpdateConfig(ctx, ConfigPatch{BinaryPath: &missingBin})
	if err != nil {
		t.Fatalf("set binaryPath: %v", err)
	}
	if err := mgr.StartService(ctx); err == nil {
		t.Fatalf("expected StartService to fail with missing binary")
	}
	if mgr.Config().Enabled {
		t.Fatalf("StartService failure left Enabled=true in persisted state")
	}

	// RotateCredential with short password must return FieldError on "password".
	cred, err := mgr.CreateCredential(ctx, CredentialInput{Remark: "test"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.RotateCredential(ctx, cred.ID, "short")
	var fe *config.FieldError
	if !errors.As(err, &fe) || fe.Field != "password" {
		t.Fatalf("expected FieldError on password, got %v", err)
	}
}

func TestProxyURLResolutionAndExportSafety(t *testing.T) {
	if got := resolveReleaseURL("github", ""); got != gostReleaseAPI {
		t.Fatalf("github release url = %q", got)
	}
	if got := resolveReleaseURL(" Proxy ", "https://mirror.example/ "); got != "https://mirror.example/api/releases/go-gost/gost/latest" {
		t.Fatalf("proxy release url = %q", got)
	}
	if got := resolveReleaseURL("proxy", ""); got != gostReleaseAPI {
		t.Fatalf("empty proxy release url = %q, want direct github fallback %q", got, gostReleaseAPI)
	}
	rawAsset := "https://github.com/go-gost/gost/releases/download/v3.2.6/gost_3.2.6_linux_amd64.tar.gz"
	if got := resolveAssetDownloadURL("proxy", "https://mirror.example/", rawAsset); got != "https://mirror.example/download/go-gost/gost/v3.2.6/gost_3.2.6_linux_amd64.tar.gz" {
		t.Fatalf("proxy asset url = %q", got)
	}
	if got := resolveAssetDownloadURL("github", "https://mirror.example/", rawAsset); got != rawAsset {
		t.Fatalf("github asset url = %q", got)
	}

	// yamlSafeScalar must quote YAML keywords, numbers, and leading dashes/dots.
	for _, tricky := range []string{"true", "false", "null", "yes", "1234", "1.2", "---", ".nan", "-host"} {
		q := yamlSafeScalar(tricky)
		if !strings.HasPrefix(q, `"`) || !strings.HasSuffix(q, `"`) {
			t.Fatalf("expected yamlSafeScalar(%q) to be quoted, got %q", tricky, q)
		}
	}
	if got := yamlSafeScalar("home.example.com"); got != "home.example.com" {
		t.Fatalf("unexpected yamlSafeScalar for domain: %q", got)
	}

	// ExportOptions validation rejects invalid server/sni/ports.
	if err := (ExportOptions{Server: "bad host name"}).Validate(); err == nil {
		t.Fatalf("expected invalid server to fail validation")
	}
	if err := (ExportOptions{SNI: "bad/sni"}).Validate(); err == nil {
		t.Fatalf("expected invalid sni to fail validation")
	}
	if err := (ExportOptions{Port: 70000}).Validate(); err == nil {
		t.Fatalf("expected out-of-range port to fail validation")
	}
	if err := (ExportOptions{Server: "home.example.com", SNI: "home.example.com", Port: 8443}).Validate(); err != nil {
		t.Fatalf("expected valid ExportOptions: %v", err)
	}
}
