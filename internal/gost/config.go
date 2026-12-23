// Package gost manages a supervised GOST v3 ingress service for secure,
// TLS-only, LAN-whitelisted remote home access with FireX/Mihomo export.
package gost

import (
	"crypto/rand"
	"encoding/hex"
	"math/big"
	"time"
)

const (
	ModeMTLS = "mtls" // relay+mtls (smux multiplexed TLS, recommended default)
	ModeTLS  = "tls"  // relay+tls

	TLSModeSelfSigned = "self-signed"
	TLSModeImported   = "imported"
	TLSModeExternal   = "external"

	TLSVersion12 = "VersionTLS12"
	TLSVersion13 = "VersionTLS13"

	DefaultListenHost    = "0.0.0.0"
	DefaultListenPort    = 8443
	DefaultHTTPPort      = 8444
	DefaultUDPBufferSize = 4096
)

// State is the full on-disk persisted configuration for the GOST ingress,
// stored atomically with mode 0600 at <dataDir>/gost/state.json.
type State struct {
	Enabled        bool         `json:"enabled"`
	BinaryPath     string       `json:"binaryPath,omitempty"`
	Mode           string       `json:"mode"` // mtls | tls
	ListenHost     string       `json:"listenHost"`
	ListenPort     int          `json:"listenPort"`
	NoDelay        bool         `json:"nodelay"`
	UDPBufferSize  int          `json:"udpBufferSize"`
	HTTPEnabled    bool         `json:"httpEnabled"`
	HTTPListenPort int          `json:"httpListenPort"`
	PublicHost     string       `json:"publicHost,omitempty"`
	PublicPort     int          `json:"publicPort,omitempty"`
	HTTPPublicPort int          `json:"httpPublicPort,omitempty"`
	TLS            TLSConfig    `json:"tls"`
	ACL            ACLConfig    `json:"acl"`
	Credentials    []Credential `json:"credentials"`
}

// TLSConfig configures the mandatory TLS layer for the GOST listeners.
type TLSConfig struct {
	Mode       string `json:"mode"` // self-signed | imported | external
	CertFile   string `json:"certFile,omitempty"`
	KeyFile    string `json:"keyFile,omitempty"`
	SNI        string `json:"sni,omitempty"`
	MinVersion string `json:"minVersion"` // VersionTLS12 | VersionTLS13
}

// ACLConfig defines the mandatory fail-closed LAN egress whitelist.
type ACLConfig struct {
	CIDRs          []string `json:"cidrs"`
	Domains        []string `json:"domains,omitempty"`
	BlockLoopback  bool     `json:"blockLoopback"`
	BypassResolved bool     `json:"bypassResolved"`
}

// Credential is a GOST v3 auther account. Multiple devices (e.g. PC + phone
// sharing one FireX subscription) can use the same credential concurrently.
type Credential struct {
	ID        string     `json:"id"`
	Username  string     `json:"username"`
	Password  string     `json:"password"`
	Enabled   bool       `json:"enabled"`
	Remark    string     `json:"remark,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	RotatedAt *time.Time `json:"rotatedAt,omitempty"`
}

// CredentialView is the API-safe redacted view of a Credential.
type CredentialView struct {
	ID          string     `json:"id"`
	Username    string     `json:"username"`
	PasswordSet bool       `json:"passwordSet"`
	Enabled     bool       `json:"enabled"`
	Remark      string     `json:"remark,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	RotatedAt   *time.Time `json:"rotatedAt,omitempty"`
}

func (c Credential) View() CredentialView {
	return CredentialView{
		ID:          c.ID,
		Username:    c.Username,
		PasswordSet: c.Password != "",
		Enabled:     c.Enabled,
		Remark:      c.Remark,
		CreatedAt:   c.CreatedAt,
		UpdatedAt:   c.UpdatedAt,
		RotatedAt:   c.RotatedAt,
	}
}

// ConfigView is the API-safe view of State without credential secrets.
type ConfigView struct {
	Enabled        bool      `json:"enabled"`
	BinaryPath     string    `json:"binaryPath,omitempty"`
	Mode           string    `json:"mode"`
	ListenHost     string    `json:"listenHost"`
	ListenPort     int       `json:"listenPort"`
	NoDelay        bool      `json:"nodelay"`
	UDPBufferSize  int       `json:"udpBufferSize"`
	HTTPEnabled    bool      `json:"httpEnabled"`
	HTTPListenPort int       `json:"httpListenPort"`
	PublicHost     string    `json:"publicHost,omitempty"`
	PublicPort     int       `json:"publicPort,omitempty"`
	HTTPPublicPort int       `json:"httpPublicPort,omitempty"`
	TLS            TLSConfig `json:"tls"`
	ACL            ACLConfig `json:"acl"`
}

func (s *State) ConfigView() ConfigView {
	cidrs := s.ACL.CIDRs
	if cidrs == nil {
		cidrs = []string{}
	}
	domains := s.ACL.Domains
	if domains == nil {
		domains = []string{}
	}
	return ConfigView{
		Enabled:        s.Enabled,
		BinaryPath:     s.BinaryPath,
		Mode:           s.Mode,
		ListenHost:     s.ListenHost,
		ListenPort:     s.ListenPort,
		NoDelay:        s.NoDelay,
		UDPBufferSize:  s.UDPBufferSize,
		HTTPEnabled:    s.HTTPEnabled,
		HTTPListenPort: s.HTTPListenPort,
		PublicHost:     s.PublicHost,
		PublicPort:     s.PublicPort,
		HTTPPublicPort: s.HTTPPublicPort,
		TLS:            s.TLS,
		ACL: ACLConfig{
			CIDRs:          append([]string{}, cidrs...),
			Domains:        append([]string{}, domains...),
			BlockLoopback:  s.ACL.BlockLoopback,
			BypassResolved: s.ACL.BypassResolved,
		},
	}
}

// DefaultState returns safe, fail-closed defaults pre-populated with
// auto-detected local LAN CIDRs if available.
func DefaultState(detected NetworkHints) *State {
	cidrs := append([]string{}, detected.CIDRs...)
	if len(cidrs) == 0 {
		cidrs = []string{"192.168.0.0/16"}
	}
	return &State{
		Enabled:        false,
		Mode:           ModeMTLS,
		ListenHost:     DefaultListenHost,
		ListenPort:     DefaultListenPort,
		NoDelay:        true,
		UDPBufferSize:  DefaultUDPBufferSize,
		HTTPEnabled:    false,
		HTTPListenPort: DefaultHTTPPort,
		TLS: TLSConfig{
			Mode:       TLSModeSelfSigned,
			MinVersion: TLSVersion12,
		},
		ACL: ACLConfig{
			CIDRs:          cidrs,
			Domains:        append([]string{}, detected.Domains...),
			BlockLoopback:  true,
			BypassResolved: true,
		},
		Credentials: []Credential{},
	}
}

func (s *State) Clone() *State {
	if s == nil {
		return nil
	}
	out := *s
	if s.ACL.CIDRs != nil {
		out.ACL.CIDRs = append([]string{}, s.ACL.CIDRs...)
	} else {
		out.ACL.CIDRs = []string{}
	}
	if s.ACL.Domains != nil {
		out.ACL.Domains = append([]string{}, s.ACL.Domains...)
	} else {
		out.ACL.Domains = []string{}
	}
	if s.Credentials != nil {
		out.Credentials = make([]Credential, len(s.Credentials))
		for i, c := range s.Credentials {
			cp := c
			if c.RotatedAt != nil {
				t := *c.RotatedAt
				cp.RotatedAt = &t
			}
			out.Credentials[i] = cp
		}
	} else {
		out.Credentials = []Credential{}
	}
	return &out
}

func (s *State) EffectivePublicPort() int {
	if s.PublicPort > 0 {
		return s.PublicPort
	}
	return s.ListenPort
}

func (s *State) EffectiveHTTPPublicPort() int {
	if s.HTTPPublicPort > 0 {
		return s.HTTPPublicPort
	}
	return s.HTTPListenPort
}

func randomID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "cred_" + hex.EncodeToString(b[:])
}

const (
	userAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	passAlphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789-_@!#%"
)

// GenerateUsername creates a readable high-entropy random username.
func GenerateUsername() string {
	return "fg_" + randomString(userAlphabet, 10)
}

// GeneratePassword creates a high-entropy random password safe for YAML/HTTP Basic.
func GeneratePassword() string {
	return randomString(passAlphabet, 24)
}

func randomString(alphabet string, n int) string {
	max := big.NewInt(int64(len(alphabet)))
	out := make([]byte, n)
	for i := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err)
		}
		out[i] = alphabet[v.Int64()]
	}
	return string(out)
}
