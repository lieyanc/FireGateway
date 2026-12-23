package gost

import (
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/lieyanc/FireGateway/internal/config"
)

var (
	privateRanges = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("100.64.0.0/10"), // CGNAT / Tailscale / ISP shared LAN
		netip.MustParsePrefix("fc00::/7"),      // IPv6 ULA
	}
	loopbackRanges = []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
	}
	linkLocalRanges = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("0.0.0.0/8"),
	}
)

// Normalize trims whitespace, canonicalizes CIDRs and domain suffixes, and
// fills safe defaults for omitted optional fields.
func (s *State) Normalize() {
	s.BinaryPath = strings.TrimSpace(s.BinaryPath)
	s.Mode = strings.ToLower(strings.TrimSpace(s.Mode))
	if s.Mode == "" {
		s.Mode = ModeMTLS
	}
	s.ListenHost = strings.TrimSpace(s.ListenHost)
	if s.ListenHost == "" {
		s.ListenHost = DefaultListenHost
	}
	if s.UDPBufferSize == 0 {
		s.UDPBufferSize = DefaultUDPBufferSize
	}
	if s.HTTPListenPort == 0 {
		s.HTTPListenPort = DefaultHTTPPort
	}
	s.PublicHost = strings.TrimSpace(s.PublicHost)
	s.TLS.Mode = strings.ToLower(strings.TrimSpace(s.TLS.Mode))
	if s.TLS.Mode == "" {
		s.TLS.Mode = TLSModeSelfSigned
	}
	s.TLS.CertFile = strings.TrimSpace(s.TLS.CertFile)
	s.TLS.KeyFile = strings.TrimSpace(s.TLS.KeyFile)
	s.TLS.SNI = strings.TrimSpace(s.TLS.SNI)
	if s.TLS.MinVersion == "" {
		s.TLS.MinVersion = TLSVersion12
	}

	cidrs := make([]string, 0, len(s.ACL.CIDRs))
	seenCIDR := map[string]bool{}
	for _, raw := range s.ACL.CIDRs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if p, err := parseCIDROrIP(raw); err == nil {
			canon := p.Masked().String()
			if !seenCIDR[canon] {
				seenCIDR[canon] = true
				cidrs = append(cidrs, canon)
			}
		} else {
			cidrs = append(cidrs, raw) // keep raw so Validate reports the exact field error
		}
	}
	s.ACL.CIDRs = cidrs

	domains := make([]string, 0, len(s.ACL.Domains))
	seenDom := map[string]bool{}
	for _, raw := range s.ACL.Domains {
		norm := normalizeDomainSuffix(raw)
		if norm == "" {
			continue
		}
		if !seenDom[norm] {
			seenDom[norm] = true
			domains = append(domains, norm)
		}
	}
	s.ACL.Domains = domains

	if s.Credentials == nil {
		s.Credentials = []Credential{}
	}
}

// Validate enforces all security baselines: mandatory TLS, valid ports,
// fail-closed private LAN whitelist, loopback protection, and valid credentials.
func (s *State) Validate() error {
	if s.BinaryPath != "" {
		if err := validateBinaryPath(s.BinaryPath); err != nil {
			return err
		}
	}
	if s.Mode != ModeMTLS && s.Mode != ModeTLS {
		return &config.FieldError{
			Field: "mode",
			Msg:   "plaintext modes are forbidden; mode must be mtls or tls",
		}
	}
	if !validListenHost(s.ListenHost) {
		return &config.FieldError{Field: "listenHost", Msg: "listenHost must be a valid IP address"}
	}
	if !validPort(s.ListenPort) {
		return &config.FieldError{Field: "listenPort", Msg: "listenPort must be 1-65535"}
	}
	if s.UDPBufferSize < 512 || s.UDPBufferSize > 65536 {
		return &config.FieldError{Field: "udpBufferSize", Msg: "udpBufferSize must be between 512 and 65536 bytes"}
	}
	if s.PublicPort != 0 && !validPort(s.PublicPort) {
		return &config.FieldError{Field: "publicPort", Msg: "publicPort must be 1-65535"}
	}
	if s.HTTPEnabled {
		if !validPort(s.HTTPListenPort) {
			return &config.FieldError{Field: "httpListenPort", Msg: "httpListenPort must be 1-65535"}
		}
		if s.HTTPListenPort == s.ListenPort {
			return &config.FieldError{Field: "httpListenPort", Msg: "httpListenPort must differ from listenPort"}
		}
		if s.HTTPPublicPort != 0 && !validPort(s.HTTPPublicPort) {
			return &config.FieldError{Field: "httpPublicPort", Msg: "httpPublicPort must be 1-65535"}
		}
	}
	if s.PublicHost != "" && !validHostOrIP(s.PublicHost) {
		return &config.FieldError{Field: "publicHost", Msg: "publicHost must be a valid domain name or IP address"}
	}

	switch s.TLS.Mode {
	case TLSModeSelfSigned, TLSModeImported:
	case TLSModeExternal:
		if s.TLS.CertFile == "" {
			return &config.FieldError{Field: "tls.certFile", Msg: "certFile is required in external certificate mode"}
		}
		if s.TLS.KeyFile == "" {
			return &config.FieldError{Field: "tls.keyFile", Msg: "keyFile is required in external certificate mode"}
		}
	default:
		return &config.FieldError{Field: "tls.mode", Msg: "tls.mode must be self-signed, imported, or external"}
	}
	if s.TLS.MinVersion != TLSVersion12 && s.TLS.MinVersion != TLSVersion13 {
		return &config.FieldError{Field: "tls.minVersion", Msg: "tls.minVersion must be VersionTLS12 or VersionTLS13"}
	}
	if s.TLS.SNI != "" && !validHostOrIP(s.TLS.SNI) {
		return &config.FieldError{Field: "tls.sni", Msg: "tls.sni must be a valid domain name or IP address"}
	}

	if err := ValidateACL(s.ACL); err != nil {
		return err
	}

	seenIDs := map[string]bool{}
	seenUsers := map[string]bool{}
	for i, c := range s.Credentials {
		if err := ValidateCredential(c); err != nil {
			if fe, ok := err.(*config.FieldError); ok {
				return &config.FieldError{Field: fmt.Sprintf("credentials[%d].%s", i, fe.Field), Msg: fe.Msg}
			}
			return err
		}
		if seenIDs[c.ID] {
			return &config.FieldError{Field: fmt.Sprintf("credentials[%d].id", i), Msg: "duplicate credential id"}
		}
		seenIDs[c.ID] = true
		lower := strings.ToLower(c.Username)
		if seenUsers[lower] {
			return &config.FieldError{Field: fmt.Sprintf("credentials[%d].username", i), Msg: fmt.Sprintf("duplicate username %q", c.Username)}
		}
		seenUsers[lower] = true
	}

	return nil
}

// ValidateACL ensures the egress whitelist is strictly non-empty, private-only
// (never allowing public Internet egress), and respects loopback protection.
func ValidateACL(acl ACLConfig) error {
	if len(acl.CIDRs) == 0 {
		return &config.FieldError{
			Field: "acl.cidrs",
			Msg:   "at least one private LAN CIDR is required (fail-closed egress whitelist)",
		}
	}
	if len(acl.CIDRs) > 128 {
		return &config.FieldError{Field: "acl.cidrs", Msg: "at most 128 CIDRs allowed"}
	}
	for i, raw := range acl.CIDRs {
		field := fmt.Sprintf("acl.cidrs[%d]", i)
		p, err := parseCIDROrIP(raw)
		if err != nil {
			return &config.FieldError{Field: field, Msg: fmt.Sprintf("invalid IP or CIDR %q", raw)}
		}
		p = p.Masked()
		if p.Bits() == 0 {
			return &config.FieldError{Field: field, Msg: fmt.Sprintf("catch-all CIDR %q is forbidden", raw)}
		}
		if isWithinAny(p, linkLocalRanges) {
			return &config.FieldError{Field: field, Msg: fmt.Sprintf("link-local or unspecified CIDR %q is not allowed", raw)}
		}
		if isWithinAny(p, loopbackRanges) {
			if acl.BlockLoopback {
				return &config.FieldError{Field: field, Msg: fmt.Sprintf("loopback CIDR %q conflicts with blockLoopback protection", raw)}
			}
			continue
		}
		if !isWithinAny(p, privateRanges) {
			return &config.FieldError{
				Field: field,
				Msg:   fmt.Sprintf("public or non-private CIDR %q is forbidden; only private LAN ranges (RFC1918, 100.64.0.0/10, fc00::/7) are permitted", raw),
			}
		}
	}

	if len(acl.Domains) > 128 {
		return &config.FieldError{Field: "acl.domains", Msg: "at most 128 domain suffixes allowed"}
	}
	for i, d := range acl.Domains {
		field := fmt.Sprintf("acl.domains[%d]", i)
		if !validDomainSuffix(d) {
			return &config.FieldError{Field: field, Msg: fmt.Sprintf("invalid LAN domain suffix %q", d)}
		}
		lower := strings.ToLower(d)
		if acl.BlockLoopback && (lower == "localhost" || strings.HasSuffix(lower, ".localhost")) {
			return &config.FieldError{Field: field, Msg: "localhost suffix conflicts with blockLoopback protection"}
		}
	}
	return nil
}

// ValidateCredential validates a single GOST auther credential.
func ValidateCredential(c Credential) error {
	if c.ID == "" {
		return &config.FieldError{Field: "id", Msg: "credential id is required"}
	}
	if n := utf8.RuneCountInString(c.Username); n < 1 || n > 64 || strings.TrimSpace(c.Username) != c.Username {
		return &config.FieldError{Field: "username", Msg: "username must be 1-64 characters without surrounding spaces"}
	}
	if strings.ContainsAny(c.Username, ":\r\n\t ") {
		return &config.FieldError{Field: "username", Msg: "username must not contain spaces, colons, or control characters"}
	}
	if len(c.Username) > 255 {
		return &config.FieldError{Field: "username", Msg: "username exceeds GOST relay 255-byte limit"}
	}
	if len(c.Password) < 8 || len(c.Password) > 128 {
		return &config.FieldError{Field: "password", Msg: "password must be 8-128 characters"}
	}
	if strings.ContainsAny(c.Password, "\r\n") {
		return &config.FieldError{Field: "password", Msg: "password must not contain newlines"}
	}
	if utf8.RuneCountInString(c.Remark) > 200 {
		return &config.FieldError{Field: "remark", Msg: "remark must be at most 200 characters"}
	}
	return nil
}

// CheckPortConflicts checks whether the GOST TCP listen ports overlap with any
// active FireGateway forwarding rule or the management API port.
func (s *State) CheckPortConflicts(rules []config.Rule, apiPort int) error {
	ports := []struct {
		field string
		port  int
	}{
		{"listenPort", s.ListenPort},
	}
	if s.HTTPEnabled {
		ports = append(ports, struct {
			field string
			port  int
		}{"httpListenPort", s.HTTPListenPort})
	}
	for _, p := range ports {
		if apiPort > 0 && p.port == apiPort {
			return &config.FieldError{Field: p.field, Msg: fmt.Sprintf("port %d conflicts with FireGateway management API", p.port)}
		}
		for _, r := range rules {
			if !r.Active() || strings.ToLower(r.Type) != "tcp" {
				continue
			}
			mappings, err := r.Mappings()
			if err != nil {
				continue
			}
			for _, m := range mappings {
				if m.Local == p.port {
					return &config.FieldError{
						Field: p.field,
						Msg:   fmt.Sprintf("port %d conflicts with active TCP forwarding rule %q", p.port, r.ID),
					}
				}
			}
		}
	}
	return nil
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

func validateBinaryPath(p string) error {
	if strings.ContainsAny(p, "\x00\r\n") {
		return &config.FieldError{Field: "binaryPath", Msg: "binaryPath contains invalid control characters"}
	}
	if !filepath.IsAbs(p) {
		return &config.FieldError{Field: "binaryPath", Msg: "binaryPath must be an absolute path"}
	}
	if filepath.Clean(p) != p {
		return &config.FieldError{Field: "binaryPath", Msg: "binaryPath must be a clean canonical path"}
	}
	base := strings.ToLower(filepath.Base(p))
	if base != "gost" && base != "gost.exe" {
		return &config.FieldError{Field: "binaryPath", Msg: "binaryPath executable name must be gost or gost.exe"}
	}
	return nil
}

func validListenHost(h string) bool {
	if h == "" {
		return false
	}
	_, err := netip.ParseAddr(h)
	return err == nil
}

func validHostOrIP(h string) bool {
	if h == "" || len(h) > 253 || strings.ContainsAny(h, " \t\r\n/\\:@") {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	return validDomainSuffix(h)
}

func normalizeDomainSuffix(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "*.")
	s = strings.TrimPrefix(s, ".")
	s = strings.TrimSuffix(s, ".")
	return strings.ToLower(s)
}

func validDomainSuffix(d string) bool {
	if d == "" || len(d) > 253 || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") {
		return false
	}
	if strings.ContainsAny(d, "*?:/\\ \t\r\n") {
		return false
	}
	if net.ParseIP(d) != nil {
		return false
	}
	labels := strings.Split(d, ".")
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 {
			return false
		}
		if l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
			if !ok {
				return false
			}
		}
	}
	return true
}

func parseCIDROrIP(raw string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(raw); err == nil {
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()), nil
	}
	if a, err := netip.ParseAddr(raw); err == nil {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	return netip.Prefix{}, fmt.Errorf("invalid cidr %q", raw)
}

// isWithinAny reports whether prefix p is completely contained inside any
// allowed supernet in list.
func isWithinAny(p netip.Prefix, list []netip.Prefix) bool {
	p = p.Masked()
	for _, sup := range list {
		if p.Addr().Is4() != sup.Addr().Is4() {
			continue
		}
		if p.Bits() >= sup.Bits() && sup.Contains(p.Addr()) {
			return true
		}
	}
	return false
}
