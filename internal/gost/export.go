package gost

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/lieyanc/FireGateway/internal/config"
)

// Export warning codes for UI localization while keeping human-readable Warnings.
const (
	WarnPublicHostMissing  = "public_host_missing"
	WarnCertUnavailable    = "cert_unavailable"
	WarnCertExpired        = "cert_expired"
	WarnCredentialDisabled = "credential_disabled"
)

// ExportOptions customizes FireX / Mihomo output for a credential.
type ExportOptions struct {
	Server         string `json:"server,omitempty"`
	Port           int    `json:"port,omitempty"`
	HTTPPort       int    `json:"httpPort,omitempty"`
	SNI            string `json:"sni,omitempty"`
	SkipCertVerify bool   `json:"skipCertVerify,omitempty"`
	PinFingerprint *bool  `json:"pinFingerprint,omitempty"`
}

// Validate checks caller-supplied export overrides so exported YAML stays valid.
func (o ExportOptions) Validate() error {
	if s := strings.TrimSpace(o.Server); s != "" && !validHostOrIP(s) {
		return &config.FieldError{Field: "server", Msg: "server must be a valid domain name or IP address"}
	}
	if s := strings.TrimSpace(o.SNI); s != "" && !validHostOrIP(s) {
		return &config.FieldError{Field: "sni", Msg: "sni must be a valid domain name or IP address"}
	}
	if o.Port != 0 && !validPort(o.Port) {
		return &config.FieldError{Field: "port", Msg: "port must be 1-65535"}
	}
	if o.HTTPPort != 0 && !validPort(o.HTTPPort) {
		return &config.FieldError{Field: "httpPort", Msg: "httpPort must be 1-65535"}
	}
	return nil
}

// FireXExport contains ready-to-paste Mihomo YAML and routing guidance for FireX.
type FireXExport struct {
	CredentialID   string             `json:"credentialId"`
	Username       string             `json:"username"`
	Password       string             `json:"password"`
	Mode           string             `json:"mode"`
	RelayYAML      string             `json:"relayYaml"`
	HTTPForm       *HTTPProxyForm     `json:"httpForm,omitempty"`
	HTTPYAML       string             `json:"httpYaml,omitempty"`
	Routing        RoutingSuggestions `json:"routing"`
	Warnings       []string           `json:"warnings,omitempty"`
	WarningCodes   []string           `json:"warningCodes,omitempty"`
	CertPinned     bool               `json:"certPinned"`
	CertSelfSigned bool               `json:"certSelfSigned"`
}

// HTTPProxyForm mirrors the FireX built-in HTTP/HTTPS proxy form fields.
type HTTPProxyForm struct {
	Server         string `json:"server"`
	Port           int    `json:"port"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	TLS            bool   `json:"tls"`
	SNI            string `json:"sni,omitempty"`
	Fingerprint    string `json:"fingerprint,omitempty"`
	SkipCertVerify bool   `json:"skipCertVerify"`
}

// RoutingSuggestions provides the LAN CIDRs, DNS servers, and domain suffixes
// recommended for FireX private LAN split-routing.
type RoutingSuggestions struct {
	CIDRs      []string `json:"cidrs"`
	DNSServers []string `json:"dnsServers"`
	Domains    []string `json:"domains"`
	RulesText  string   `json:"rulesText"`
}

// BuildFireXExport produces a Mihomo `gost-relay` single-proxy YAML snippet
// (without `name` or `forward`), optional `http+tls` form/YAML, and FireX LAN
// split-routing suggestions for cred.
func BuildFireXExport(s *State, cred Credential, cert CertInfo, hints NetworkHints, opts ExportOptions) FireXExport {
	var warnings []string
	var warningCodes []string
	addWarn := func(code, msg string) {
		warningCodes = append(warningCodes, code)
		warnings = append(warnings, msg)
	}

	server := strings.TrimSpace(opts.Server)
	if server == "" {
		server = strings.TrimSpace(s.PublicHost)
	}
	if server == "" {
		server = "<YOUR_PUBLIC_HOST_OR_IP>"
		addWarn(WarnPublicHostMissing, "publicHost is not configured yet; replace the placeholder server before importing into FireX")
	}

	port := opts.Port
	if port <= 0 {
		port = s.EffectivePublicPort()
	}

	sni := strings.TrimSpace(opts.SNI)
	if sni == "" {
		sni = resolveSNI(s, server, cert)
	}

	pin := cert.SelfSigned
	if opts.PinFingerprint != nil {
		pin = *opts.PinFingerprint
	}
	if opts.SkipCertVerify {
		pin = false
	}

	fingerprint := ""
	if pin {
		if cert.Available && cert.Fingerprint != "" {
			fingerprint = cert.Fingerprint
		} else {
			addWarn(WarnCertUnavailable, "TLS certificate is not yet generated or readable; SHA-256 fingerprint is unavailable")
		}
	}
	if cert.Available && cert.Expired {
		addWarn(WarnCertExpired, "active TLS certificate is expired")
	}
	if !cred.Enabled {
		addWarn(WarnCredentialDisabled, "this credential is currently disabled and cannot authenticate until enabled")
	}

	relayYAML := renderMihomoRelayYAML(server, port, cred.Username, cred.Password, s.Mode == ModeMTLS, sni, fingerprint, opts.SkipCertVerify)

	exp := FireXExport{
		CredentialID:   cred.ID,
		Username:       cred.Username,
		Password:       cred.Password,
		Mode:           s.Mode,
		RelayYAML:      relayYAML,
		Routing:        buildRoutingSuggestions(s, hints),
		Warnings:       warnings,
		WarningCodes:   warningCodes,
		CertPinned:     fingerprint != "",
		CertSelfSigned: cert.SelfSigned,
	}

	if s.HTTPEnabled {
		httpPort := opts.HTTPPort
		if httpPort <= 0 {
			httpPort = s.EffectiveHTTPPublicPort()
		}
		exp.HTTPForm = &HTTPProxyForm{
			Server:         server,
			Port:           httpPort,
			Username:       cred.Username,
			Password:       cred.Password,
			TLS:            true,
			SNI:            sni,
			Fingerprint:    fingerprint,
			SkipCertVerify: opts.SkipCertVerify,
		}
		exp.HTTPYAML = renderMihomoHTTPYAML(server, httpPort, cred.Username, cred.Password, sni, fingerprint, opts.SkipCertVerify)
	}

	return exp
}

func resolveSNI(s *State, server string, cert CertInfo) string {
	if s.TLS.SNI != "" {
		return s.TLS.SNI
	}
	if server != "" && !strings.HasPrefix(server, "<") {
		if _, err := netip.ParseAddr(server); err != nil {
			return server
		}
	}
	if len(cert.DNSNames) > 0 {
		return cert.DNSNames[0]
	}
	return ""
}

// renderMihomoRelayYAML outputs a single Mihomo `gost-relay` proxy object
// aligned with MetaCubeX/mihomo adapter/outbound/gost_relay.go.
// Intentionally omits `name` (overridden by FireX) and `forward` (dynamic full-LAN proxy).
func renderMihomoRelayYAML(server string, port int, username, password string, mux bool, sni, fingerprint string, skipCertVerify bool) string {
	var b strings.Builder
	b.WriteString("type: gost-relay\n")
	b.WriteString("server: " + yamlSafeScalar(server) + "\n")
	b.WriteString(fmt.Sprintf("port: %d\n", port))
	b.WriteString("username: " + yamlQuote(username) + "\n")
	b.WriteString("password: " + yamlQuote(password) + "\n")
	b.WriteString("tls: true\n")
	b.WriteString("udp: true\n")
	if mux {
		b.WriteString("mux: true\n")
	}
	if sni != "" {
		b.WriteString("sni: " + yamlSafeScalar(sni) + "\n")
	}
	if fingerprint != "" {
		b.WriteString("fingerprint: " + yamlQuote(fingerprint) + "\n")
	} else if skipCertVerify {
		b.WriteString("skip-cert-verify: true\n")
	}
	return b.String()
}

func renderMihomoHTTPYAML(server string, port int, username, password, sni, fingerprint string, skipCertVerify bool) string {
	var b strings.Builder
	b.WriteString("type: http\n")
	b.WriteString("server: " + yamlSafeScalar(server) + "\n")
	b.WriteString(fmt.Sprintf("port: %d\n", port))
	b.WriteString("username: " + yamlQuote(username) + "\n")
	b.WriteString("password: " + yamlQuote(password) + "\n")
	b.WriteString("tls: true\n")
	if sni != "" {
		b.WriteString("sni: " + yamlSafeScalar(sni) + "\n")
	}
	if fingerprint != "" {
		b.WriteString("fingerprint: " + yamlQuote(fingerprint) + "\n")
	} else if skipCertVerify {
		b.WriteString("skip-cert-verify: true\n")
	}
	return b.String()
}

func buildRoutingSuggestions(s *State, hints NetworkHints) RoutingSuggestions {
	cidrs := append([]string{}, s.ACL.CIDRs...)
	if cidrs == nil {
		cidrs = []string{}
	}
	domains := append([]string{}, s.ACL.Domains...)
	if domains == nil {
		domains = []string{}
	}
	dnsServers := append([]string{}, hints.DNSServers...)
	if dnsServers == nil {
		dnsServers = []string{}
	}

	var lines []string
	for _, cidr := range cidrs {
		if p, err := netip.ParsePrefix(cidr); err == nil && p.Addr().Is6() {
			lines = append(lines, "IP-CIDR6,"+cidr+",no-resolve")
		} else {
			lines = append(lines, "IP-CIDR,"+cidr+",no-resolve")
		}
	}
	for _, dom := range domains {
		lines = append(lines, "DOMAIN-SUFFIX,"+dom)
	}

	return RoutingSuggestions{
		CIDRs:      cidrs,
		DNSServers: dnsServers,
		Domains:    domains,
		RulesText:  strings.Join(lines, "\n"),
	}
}

func yamlSafeScalar(s string) string {
	if s == "" {
		return yamlQuote(s)
	}
	if s[0] == '-' || s[0] == '.' {
		return yamlQuote(s)
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "on", "off", "y", "n", "~", ".nan", ".inf", "-.inf", "+.inf":
		return yamlQuote(s)
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return yamlQuote(s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_'
		if !ok {
			return yamlQuote(s)
		}
	}
	return s
}
