package gost

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CertInfo describes the active TLS leaf certificate, including the SHA-256
// fingerprint in Mihomo's 64-character lowercase hex format.
type CertInfo struct {
	Available     bool      `json:"available"`
	Mode          string    `json:"mode"`
	CertFile      string    `json:"certFile,omitempty"`
	KeyFile       string    `json:"keyFile,omitempty"`
	Subject       string    `json:"subject,omitempty"`
	Issuer        string    `json:"issuer,omitempty"`
	DNSNames      []string  `json:"dnsNames,omitempty"`
	IPAddresses   []string  `json:"ipAddresses,omitempty"`
	NotBefore     time.Time `json:"notBefore,omitempty"`
	NotAfter      time.Time `json:"notAfter,omitempty"`
	DaysRemaining int       `json:"daysRemaining"`
	Expired       bool      `json:"expired"`
	SelfSigned    bool      `json:"selfSigned"`
	Fingerprint   string    `json:"fingerprint,omitempty"` // 64-char lowercase SHA-256 hex of leaf DER
	Error         string    `json:"error,omitempty"`
}

// SelfSignedOptions controls self-signed certificate generation.
type SelfSignedOptions struct {
	CommonName   string   `json:"commonName,omitempty"`
	Hosts        []string `json:"hosts,omitempty"`
	ValidityDays int      `json:"validityDays,omitempty"`
}

// ManagedCertPaths returns the managed cert and key file paths inside dir.
func ManagedCertPaths(dir string) (certPath, keyPath string) {
	certsDir := filepath.Join(dir, "certs")
	return filepath.Join(certsDir, "server.crt"), filepath.Join(certsDir, "server.key")
}

// ResolveCertPaths returns the active cert and key file paths for s.
func ResolveCertPaths(dir string, s *State) (certPath, keyPath string) {
	if s.TLS.Mode == TLSModeExternal {
		return s.TLS.CertFile, s.TLS.KeyFile
	}
	return ManagedCertPaths(dir)
}

// GenerateSelfSignedCert creates an ECDSA P-256 self-signed server certificate
// and atomically writes cert (0644) and key (0600) to the managed certs dir.
func GenerateSelfSignedCert(dir string, opts SelfSignedOptions) (CertInfo, error) {
	days := opts.ValidityDays
	if days <= 0 {
		days = 3650
	}
	if days > 36500 {
		days = 36500
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CertInfo{}, fmt.Errorf("generate ecdsa key: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return CertInfo{}, fmt.Errorf("generate serial: %w", err)
	}

	var dnsNames []string
	var ips []net.IP
	seenDNS := map[string]bool{}
	seenIP := map[string]bool{}
	addHost := func(raw string) {
		h := strings.TrimSpace(raw)
		if h == "" {
			return
		}
		if addr, err := netip.ParseAddr(h); err == nil {
			s := addr.Unmap().String()
			if !seenIP[s] {
				seenIP[s] = true
				ips = append(ips, net.ParseIP(s))
			}
			return
		}
		lower := strings.ToLower(h)
		if !seenDNS[lower] {
			seenDNS[lower] = true
			dnsNames = append(dnsNames, lower)
		}
	}

	cn := strings.TrimSpace(opts.CommonName)
	if cn != "" {
		addHost(cn)
	}
	for _, h := range opts.Hosts {
		addHost(h)
	}
	if len(dnsNames) == 0 && len(ips) == 0 {
		cn = "firegateway.local"
		addHost(cn)
	} else if cn == "" {
		if len(dnsNames) > 0 {
			cn = dnsNames[0]
		} else {
			cn = ips[0].String()
		}
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   cn,
			Organization: []string{"FireGateway GOST Ingress"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(time.Duration(days) * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return CertInfo{}, fmt.Errorf("create certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return CertInfo{}, fmt.Errorf("marshal private key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	certPath, keyPath := ManagedCertPaths(dir)
	if err := writePairAtomic(certPath, keyPath, certPEM, keyPEM); err != nil {
		return CertInfo{}, err
	}
	return InspectCertPair(TLSModeSelfSigned, certPath, keyPath), nil
}

// ImportCertPair validates a PEM certificate chain and private key, then
// writes them atomically to the managed certs dir (key mode 0600).
func ImportCertPair(dir string, certPEM, keyPEM []byte) (CertInfo, error) {
	certPEM = []byte(strings.TrimSpace(string(certPEM)) + "\n")
	keyPEM = []byte(strings.TrimSpace(string(keyPEM)) + "\n")
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return CertInfo{}, fmt.Errorf("invalid certificate/key pair: %w", err)
	}
	certPath, keyPath := ManagedCertPaths(dir)
	if err := writePairAtomic(certPath, keyPath, certPEM, keyPEM); err != nil {
		return CertInfo{}, err
	}
	return InspectCertPair(TLSModeImported, certPath, keyPath), nil
}

func writePairAtomic(certPath, keyPath string, certPEM, keyPEM []byte) error {
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		return err
	}
	oldKey, hadOldKey := readBackup(keyPath)
	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return fmt.Errorf("write key: %w", err)
	}
	if err := writeFileAtomic(certPath, certPEM, 0o644); err != nil {
		if hadOldKey {
			_ = writeFileAtomic(keyPath, oldKey, 0o600)
		} else {
			_ = os.Remove(keyPath)
		}
		return fmt.Errorf("write cert: %w", err)
	}
	return nil
}

// InspectCertPair loads and validates a cert/key pair from disk and returns
// its metadata and SHA-256 fingerprint.
func InspectCertPair(mode, certPath, keyPath string) CertInfo {
	info := CertInfo{
		Mode:     mode,
		CertFile: certPath,
		KeyFile:  keyPath,
	}
	if certPath == "" || keyPath == "" {
		info.Error = "certificate or key path is not configured"
		return info
	}
	certBytes, err := os.ReadFile(certPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			info.Error = "certificate file not found"
		} else {
			info.Error = err.Error()
		}
		return info
	}
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			info.Error = "private key file not found"
		} else {
			info.Error = err.Error()
		}
		return info
	}
	pair, err := tls.X509KeyPair(certBytes, keyBytes)
	if err != nil {
		info.Error = "invalid certificate/key pair: " + err.Error()
		return info
	}
	if len(pair.Certificate) == 0 {
		info.Error = "certificate chain is empty"
		return info
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		info.Error = "parse certificate: " + err.Error()
		return info
	}

	sum := sha256.Sum256(leaf.Raw)
	ips := make([]string, 0, len(leaf.IPAddresses))
	for _, ip := range leaf.IPAddresses {
		ips = append(ips, ip.String())
	}
	now := time.Now().UTC()
	days := int(math.Floor(leaf.NotAfter.Sub(now).Hours() / 24))
	selfSigned := bytes.Equal(leaf.RawIssuer, leaf.RawSubject) &&
		leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil

	info.Available = true
	info.Subject = leaf.Subject.String()
	info.Issuer = leaf.Issuer.String()
	info.DNSNames = append([]string{}, leaf.DNSNames...)
	info.IPAddresses = ips
	info.NotBefore = leaf.NotBefore.UTC()
	info.NotAfter = leaf.NotAfter.UTC()
	info.DaysRemaining = days
	info.Expired = now.After(leaf.NotAfter)
	info.SelfSigned = selfSigned
	info.Fingerprint = hex.EncodeToString(sum[:])
	return info
}
