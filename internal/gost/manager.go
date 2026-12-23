package gost

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lieyanc/FireGateway/internal/config"
)

var (
	ErrNotFound      = errors.New("gost credential not found")
	ErrConflict      = errors.New("gost resource conflict")
	ErrBinaryMissing = errors.New("gost v3 binary is not installed")
)

const (
	RunStateStopped  = "stopped"
	RunStateStarting = "starting"
	RunStateRunning  = "running"
	RunStateError    = "error"
)

// ConflictProvider returns current FireGateway forwarding rules and API port
// so GOST port changes never silently collide with existing TCP listeners.
type ConflictProvider interface {
	Rules() []config.Rule
	APIPort() int
}

// UpdateSourceProvider provides FireGateway's configured GitHub / mirror settings
// for optional one-click GOST v3 binary installation.
type UpdateSourceProvider func() (source, proxyBaseURL string)

// Status is the complete runtime status returned by GET /api/gost/status.
type Status struct {
	Enabled        bool                  `json:"enabled"`
	State          string                `json:"state"`
	PID            int                   `json:"pid,omitempty"`
	StartedAt      *time.Time            `json:"startedAt,omitempty"`
	UptimeSeconds  int64                 `json:"uptimeSeconds,omitempty"`
	Mode           string                `json:"mode"`
	ListenAddr     string                `json:"listenAddr"`
	HTTPEnabled    bool                  `json:"httpEnabled"`
	HTTPListenAddr string                `json:"httpListenAddr,omitempty"`
	Binary         BinaryInfo            `json:"binary"`
	Certificate    CertInfo              `json:"certificate"`
	Stats          *ServiceStatsSnapshot `json:"stats,omitempty"`
	Credentials    CredentialSummary     `json:"credentials"`
	LastError      string                `json:"lastError,omitempty"`
	ConfigFile     string                `json:"configFile"`
	Installing     bool                  `json:"installing"`
}

type CredentialSummary struct {
	Total   int `json:"total"`
	Enabled int `json:"enabled"`
}

// CredentialInput is used when creating a new GOST credential.
type CredentialInput struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Enabled  *bool  `json:"enabled,omitempty"`
	Remark   string `json:"remark,omitempty"`
}

// CredentialPatch updates an existing credential's metadata or enabled flag.
type CredentialPatch struct {
	Enabled *bool   `json:"enabled,omitempty"`
	Remark  *string `json:"remark,omitempty"`
}

// TLSPatch updates individual TLS fields without clobbering omitted ones.
type TLSPatch struct {
	Mode       *string `json:"mode,omitempty"`
	CertFile   *string `json:"certFile,omitempty"`
	KeyFile    *string `json:"keyFile,omitempty"`
	SNI        *string `json:"sni,omitempty"`
	MinVersion *string `json:"minVersion,omitempty"`
}

// ACLPatch updates individual ACL fields without silently flipping omitted
// security booleans (blockLoopback, bypassResolved) to false.
type ACLPatch struct {
	CIDRs          *[]string `json:"cidrs,omitempty"`
	Domains        *[]string `json:"domains,omitempty"`
	BlockLoopback  *bool     `json:"blockLoopback,omitempty"`
	BypassResolved *bool     `json:"bypassResolved,omitempty"`
}

// ConfigPatch represents the editable fields from PUT /api/gost/config.
type ConfigPatch struct {
	Enabled        *bool     `json:"enabled,omitempty"`
	BinaryPath     *string   `json:"binaryPath,omitempty"`
	Mode           *string   `json:"mode,omitempty"`
	ListenHost     *string   `json:"listenHost,omitempty"`
	ListenPort     *int      `json:"listenPort,omitempty"`
	NoDelay        *bool     `json:"nodelay,omitempty"`
	UDPBufferSize  *int      `json:"udpBufferSize,omitempty"`
	HTTPEnabled    *bool     `json:"httpEnabled,omitempty"`
	HTTPListenPort *int      `json:"httpListenPort,omitempty"`
	PublicHost     *string   `json:"publicHost,omitempty"`
	PublicPort     *int      `json:"publicPort,omitempty"`
	HTTPPublicPort *int      `json:"httpPublicPort,omitempty"`
	TLS            *TLSPatch `json:"tls,omitempty"`
	ACL            *ACLPatch `json:"acl,omitempty"`
}

// Manager supervises the GOST v3 child process, its configuration files,
// credentials, TLS certificates, and observability.
type Manager struct {
	store        *Store
	conflicts    ConflictProvider
	updateSource UpdateSourceProvider
	logs         *LogRing

	opMu sync.Mutex // serializes config/lifecycle mutations

	rtMu           sync.RWMutex
	runState       string
	desiredRunning bool
	shuttingDown   bool
	cmd            *exec.Cmd
	procDone       chan struct{}
	procGen        uint64
	stopGen        uint64
	startedAt      time.Time
	lastError      string
	apiCfg         *InternalAPIConfig
	installing     bool
	backoff        time.Duration

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

// NewManager opens <dataDir>/gost and prepares the GOST ingress manager.
func NewManager(dataDir string, conflicts ConflictProvider, updateSource UpdateSourceProvider) (*Manager, error) {
	dir := filepath.Join(dataDir, "gost")
	store, err := OpenStore(dir)
	if err != nil {
		return nil, err
	}
	return &Manager{
		store:        store,
		conflicts:    conflicts,
		updateSource: updateSource,
		logs:         NewLogRing(1000),
		runState:     RunStateStopped,
	}, nil
}

func (m *Manager) Store() *Store { return m.store }

func (m *Manager) ConfigFilePath() string {
	return filepath.Join(m.store.Dir(), "gost.yaml")
}

// StartBackground launches the external certificate renewal watcher and
// asynchronously auto-starts GOST if persisted state has enabled=true.
func (m *Manager) StartBackground(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	m.rtMu.Lock()
	m.shuttingDown = false
	m.bgCtx = ctx
	m.bgCancel = cancel
	autoStart := m.store.Get().Enabled
	m.bgWG.Add(1)
	if autoStart {
		m.bgWG.Add(1)
	}
	m.rtMu.Unlock()

	go func() {
		defer m.bgWG.Done()
		m.watchExternalCert(ctx)
	}()

	if autoStart {
		go func() {
			defer m.bgWG.Done()
			startCtx, startCancel := context.WithTimeout(ctx, 20*time.Second)
			defer startCancel()
			if err := m.StartService(startCtx); err != nil {
				slog.Warn("gost auto-start failed", "err", err)
			}
		}()
	}
}

// Shutdown cleanly stops the supervised GOST process and background workers.
func (m *Manager) Shutdown() {
	m.rtMu.Lock()
	m.shuttingDown = true
	m.stopGen++
	cancel := m.bgCancel
	m.rtMu.Unlock()
	if cancel != nil {
		cancel()
	}

	m.opMu.Lock()
	m.stopProcessLocked()
	m.opMu.Unlock()

	m.bgWG.Wait()
}

// DetectNetworkHints returns live auto-detected host LAN CIDRs, DNS, and domains.
func (m *Manager) DetectNetworkHints() NetworkHints {
	return DetectNetwork()
}

// Config returns the redacted GOST config view.
func (m *Manager) Config() ConfigView {
	return m.store.Get().ConfigView()
}

// Logs returns up to limit recent sanitized GOST log lines.
func (m *Manager) Logs(limit int) []LogLine {
	return m.logs.Recent(limit)
}

// Status returns the current GOST process, binary, certificate, and live stats.
func (m *Manager) Status(ctx context.Context) Status {
	st := m.store.Get()
	bin := DetectBinary(m.store.Dir(), st.BinaryPath)
	certPath, keyPath := ResolveCertPaths(m.store.Dir(), st)
	cert := InspectCertPair(st.TLS.Mode, certPath, keyPath)

	enabledCreds := 0
	for _, c := range st.Credentials {
		if c.Enabled {
			enabledCreds++
		}
	}

	m.rtMu.RLock()
	runState := m.runState
	startedAt := m.startedAt
	lastErr := m.lastError
	installing := m.installing
	var pid int
	if m.cmd != nil && m.cmd.Process != nil && runState == RunStateRunning {
		pid = m.cmd.Process.Pid
	}
	var apiCfg *InternalAPIConfig
	if m.apiCfg != nil && runState == RunStateRunning {
		cp := *m.apiCfg
		apiCfg = &cp
	}
	m.rtMu.RUnlock()

	var stats *ServiceStatsSnapshot
	if apiCfg != nil {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		if s, err := newAPIClient(*apiCfg).Stats(cctx); err == nil {
			stats = s
		}
		cancel()
	}

	out := Status{
		Enabled:     st.Enabled,
		State:       runState,
		PID:         pid,
		Mode:        st.Mode,
		ListenAddr:  net.JoinHostPort(st.ListenHost, strconv.Itoa(st.ListenPort)),
		HTTPEnabled: st.HTTPEnabled,
		Binary:      bin,
		Certificate: cert,
		Stats:       stats,
		Credentials: CredentialSummary{
			Total:   len(st.Credentials),
			Enabled: enabledCreds,
		},
		LastError:  lastErr,
		ConfigFile: m.ConfigFilePath(),
		Installing: installing,
	}
	if st.HTTPEnabled {
		out.HTTPListenAddr = net.JoinHostPort(st.ListenHost, strconv.Itoa(st.HTTPListenPort))
	}
	if !startedAt.IsZero() && runState == RunStateRunning {
		t := startedAt.UTC()
		out.StartedAt = &t
		out.UptimeSeconds = int64(time.Since(startedAt).Seconds())
	}
	return out
}

// InstallBinary downloads and verifies the latest GOST v3 release binary.
func (m *Manager) InstallBinary(ctx context.Context) (BinaryInfo, error) {
	m.rtMu.Lock()
	if m.installing {
		m.rtMu.Unlock()
		return BinaryInfo{}, fmt.Errorf("%w: GOST installation is already in progress", ErrConflict)
	}
	m.installing = true
	m.rtMu.Unlock()
	defer func() {
		m.rtMu.Lock()
		m.installing = false
		m.rtMu.Unlock()
	}()

	var source, proxyBase string
	if m.updateSource != nil {
		source, proxyBase = m.updateSource()
	}
	m.logs.Append("system", "downloading latest GOST v3 release binary")
	info, err := InstallBinary(ctx, m.store.Dir(), source, proxyBase)
	if err != nil {
		m.logs.Append("system", "GOST binary install failed: "+err.Error())
		return info, err
	}
	m.logs.Append("system", fmt.Sprintf("installed GOST %s at %s", info.Version, info.Path))
	return info, nil
}

// UpdateConfig updates GOST settings, persists them, and applies changes
// (starting, stopping, or smoothly reloading with rollback on failure).
func (m *Manager) UpdateConfig(ctx context.Context, patch ConfigPatch) (ConfigView, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	prev := m.store.Get()
	next := prev.Clone()
	applyPatch(next, patch)
	next.Normalize()
	if err := next.Validate(); err != nil {
		return prev.ConfigView(), err
	}
	if err := m.checkConflicts(next); err != nil {
		return prev.ConfigView(), err
	}
	if next.TLS.Mode == TLSModeExternal {
		info := InspectCertPair(TLSModeExternal, next.TLS.CertFile, next.TLS.KeyFile)
		if !info.Available {
			return prev.ConfigView(), &config.FieldError{Field: "tls.certFile", Msg: "external TLS certificate invalid: " + info.Error}
		}
	}

	saved, err := m.store.Update(func(st *State) error {
		*st = *next
		return nil
	})
	if err != nil {
		return prev.ConfigView(), err
	}

	if err := m.applyStateLocked(ctx, prev, saved); err != nil {
		// Roll back state.json so persisted config stays consistent with runtime.
		_, _ = m.store.Update(func(st *State) error {
			*st = *prev
			return nil
		})
		return prev.ConfigView(), err
	}

	return saved.ConfigView(), nil
}

func applyPatch(dst *State, p ConfigPatch) {
	if p.Enabled != nil {
		dst.Enabled = *p.Enabled
	}
	if p.BinaryPath != nil {
		dst.BinaryPath = *p.BinaryPath
	}
	if p.Mode != nil {
		dst.Mode = *p.Mode
	}
	if p.ListenHost != nil {
		dst.ListenHost = *p.ListenHost
	}
	if p.ListenPort != nil {
		dst.ListenPort = *p.ListenPort
	}
	if p.NoDelay != nil {
		dst.NoDelay = *p.NoDelay
	}
	if p.UDPBufferSize != nil {
		dst.UDPBufferSize = *p.UDPBufferSize
	}
	if p.HTTPEnabled != nil {
		dst.HTTPEnabled = *p.HTTPEnabled
	}
	if p.HTTPListenPort != nil {
		dst.HTTPListenPort = *p.HTTPListenPort
	}
	if p.PublicHost != nil {
		dst.PublicHost = *p.PublicHost
	}
	if p.PublicPort != nil {
		dst.PublicPort = *p.PublicPort
	}
	if p.HTTPPublicPort != nil {
		dst.HTTPPublicPort = *p.HTTPPublicPort
	}
	if p.TLS != nil {
		if p.TLS.Mode != nil {
			dst.TLS.Mode = *p.TLS.Mode
		}
		if p.TLS.CertFile != nil {
			dst.TLS.CertFile = *p.TLS.CertFile
		}
		if p.TLS.KeyFile != nil {
			dst.TLS.KeyFile = *p.TLS.KeyFile
		}
		if p.TLS.SNI != nil {
			dst.TLS.SNI = *p.TLS.SNI
		}
		if p.TLS.MinVersion != nil {
			dst.TLS.MinVersion = *p.TLS.MinVersion
		}
	}
	if p.ACL != nil {
		if p.ACL.CIDRs != nil {
			dst.ACL.CIDRs = append([]string{}, (*p.ACL.CIDRs)...)
		}
		if p.ACL.Domains != nil {
			dst.ACL.Domains = append([]string{}, (*p.ACL.Domains)...)
		}
		if p.ACL.BlockLoopback != nil {
			dst.ACL.BlockLoopback = *p.ACL.BlockLoopback
		}
		if p.ACL.BypassResolved != nil {
			dst.ACL.BypassResolved = *p.ACL.BypassResolved
		}
	}
}

func (m *Manager) checkConflicts(st *State) error {
	if m.conflicts == nil {
		return nil
	}
	return st.CheckPortConflicts(m.conflicts.Rules(), m.conflicts.APIPort())
}

// StartService enables and starts the supervised GOST process.
func (m *Manager) StartService(ctx context.Context) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	st := m.store.Get()
	if err := m.checkConflicts(st); err != nil {
		return err
	}
	prevEnabled := st.Enabled
	if !prevEnabled {
		var err error
		st, err = m.store.Update(func(s *State) error {
			s.Enabled = true
			return nil
		})
		if err != nil {
			return err
		}
	}
	if err := m.startProcessLocked(ctx, st); err != nil {
		if !prevEnabled {
			_, _ = m.store.Update(func(s *State) error {
				s.Enabled = false
				return nil
			})
		}
		return err
	}
	return nil
}

// StopService disables and stops the supervised GOST process.
func (m *Manager) StopService() error {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.rtMu.Lock()
	m.stopGen++
	m.rtMu.Unlock()

	m.stopProcessLocked()
	_, err := m.store.Update(func(s *State) error {
		s.Enabled = false
		return nil
	})
	return err
}

// RestartService restarts the supervised GOST process with current config.
func (m *Manager) RestartService(ctx context.Context) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	st := m.store.Get()
	if err := m.checkConflicts(st); err != nil {
		return err
	}
	prevEnabled := st.Enabled
	if !prevEnabled {
		var err error
		st, err = m.store.Update(func(s *State) error {
			s.Enabled = true
			return nil
		})
		if err != nil {
			return err
		}
	}
	m.stopProcessLocked()
	if err := m.startProcessLocked(ctx, st); err != nil {
		if !prevEnabled {
			_, _ = m.store.Update(func(s *State) error {
				s.Enabled = false
				return nil
			})
		}
		return err
	}
	return nil
}

// Reload validates, rewrites gost.yaml, and smoothly reloads the running GOST
// process, rolling back to the previous config file on failure.
func (m *Manager) Reload(ctx context.Context) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	st := m.store.Get()
	return m.reloadLocked(ctx, st, st)
}

// GenerateSelfSigned generates a new self-signed cert, switches TLS mode to
// self-signed, and reloads GOST if running (rolling back files & state on error).
func (m *Manager) GenerateSelfSigned(ctx context.Context, opts SelfSignedOptions) (CertInfo, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	prev := m.store.Get()
	if opts.CommonName == "" && len(opts.Hosts) == 0 && prev.PublicHost != "" {
		opts.CommonName = prev.PublicHost
		opts.Hosts = []string{prev.PublicHost}
	}
	certPath, keyPath := ManagedCertPaths(m.store.Dir())
	oldCert, hadOldCert := readBackup(certPath)
	oldKey, hadOldKey := readBackup(keyPath)
	restoreCertFiles := func() {
		if hadOldKey {
			_ = writeFileAtomic(keyPath, oldKey, 0o600)
		} else {
			_ = os.Remove(keyPath)
		}
		if hadOldCert {
			_ = writeFileAtomic(certPath, oldCert, 0o644)
		} else {
			_ = os.Remove(certPath)
		}
	}

	info, err := GenerateSelfSignedCert(m.store.Dir(), opts)
	if err != nil {
		return CertInfo{}, err
	}
	saved, err := m.store.Update(func(s *State) error {
		s.TLS.Mode = TLSModeSelfSigned
		return nil
	})
	if err != nil {
		restoreCertFiles()
		return CertInfo{}, err
	}
	if m.isRunning() {
		if err := m.reloadLocked(ctx, prev, saved); err != nil {
			restoreCertFiles()
			_, _ = m.store.Update(func(s *State) error { *s = *prev; return nil })
			if prev.Enabled {
				_ = m.startProcessLocked(ctx, prev)
			}
			return CertInfo{}, err
		}
	}
	return info, nil
}

// ImportCertificate imports a user-supplied PEM cert & key pair, switches TLS
// mode to imported, and reloads GOST if running (rolling back files & state on error).
func (m *Manager) ImportCertificate(ctx context.Context, certPEM, keyPEM string) (CertInfo, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	if strings.TrimSpace(certPEM) == "" {
		return CertInfo{}, &config.FieldError{Field: "certPem", Msg: "certificate PEM is required"}
	}
	if strings.TrimSpace(keyPEM) == "" {
		return CertInfo{}, &config.FieldError{Field: "keyPem", Msg: "private key PEM is required"}
	}

	prev := m.store.Get()
	certPath, keyPath := ManagedCertPaths(m.store.Dir())
	oldCert, hadOldCert := readBackup(certPath)
	oldKey, hadOldKey := readBackup(keyPath)
	restoreCertFiles := func() {
		if hadOldKey {
			_ = writeFileAtomic(keyPath, oldKey, 0o600)
		} else {
			_ = os.Remove(keyPath)
		}
		if hadOldCert {
			_ = writeFileAtomic(certPath, oldCert, 0o644)
		} else {
			_ = os.Remove(certPath)
		}
	}

	info, err := ImportCertPair(m.store.Dir(), []byte(certPEM), []byte(keyPEM))
	if err != nil {
		return CertInfo{}, &config.FieldError{Field: "certPem", Msg: err.Error()}
	}
	saved, err := m.store.Update(func(s *State) error {
		s.TLS.Mode = TLSModeImported
		return nil
	})
	if err != nil {
		restoreCertFiles()
		return CertInfo{}, err
	}
	if m.isRunning() {
		if err := m.reloadLocked(ctx, prev, saved); err != nil {
			restoreCertFiles()
			_, _ = m.store.Update(func(s *State) error { *s = *prev; return nil })
			if prev.Enabled {
				_ = m.startProcessLocked(ctx, prev)
			}
			return CertInfo{}, err
		}
	}
	return info, nil
}

// ListCredentials returns redacted views of all credentials.
func (m *Manager) ListCredentials() []CredentialView {
	st := m.store.Get()
	out := make([]CredentialView, len(st.Credentials))
	for i, c := range st.Credentials {
		out[i] = c.View()
	}
	return out
}

// CreateCredential adds a credential (auto-generating strong random username/password
// when blank), persists it, and reloads GOST if running.
func (m *Manager) CreateCredential(ctx context.Context, in CredentialInput) (Credential, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	username := strings.TrimSpace(in.Username)
	if username == "" {
		username = GenerateUsername()
	}
	password := in.Password
	if password == "" {
		password = GeneratePassword()
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	now := time.Now().UTC()
	cred := Credential{
		ID:        randomID(),
		Username:  username,
		Password:  password,
		Enabled:   enabled,
		Remark:    strings.TrimSpace(in.Remark),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := ValidateCredential(cred); err != nil {
		return Credential{}, err
	}

	prev := m.store.Get()
	for _, existing := range prev.Credentials {
		if strings.EqualFold(existing.Username, cred.Username) {
			return Credential{}, fmt.Errorf("%w: username %q already exists", ErrConflict, cred.Username)
		}
	}
	saved, err := m.store.Update(func(st *State) error {
		st.Credentials = append(st.Credentials, cred)
		return nil
	})
	if err != nil {
		return Credential{}, err
	}
	if m.isRunning() {
		if err := m.reloadLocked(ctx, prev, saved); err != nil {
			_, _ = m.store.Update(func(st *State) error { *st = *prev; return nil })
			return Credential{}, err
		}
	}
	return cred, nil
}

// UpdateCredential modifies a credential's enabled state or remark and reloads GOST.
func (m *Manager) UpdateCredential(ctx context.Context, id string, patch CredentialPatch) (CredentialView, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	prev := m.store.Get()
	var updated Credential
	saved, err := m.store.Update(func(st *State) error {
		idx := findCred(st.Credentials, id)
		if idx < 0 {
			return ErrNotFound
		}
		c := &st.Credentials[idx]
		if patch.Enabled != nil {
			c.Enabled = *patch.Enabled
		}
		if patch.Remark != nil {
			c.Remark = strings.TrimSpace(*patch.Remark)
		}
		c.UpdatedAt = time.Now().UTC()
		updated = *c
		return nil
	})
	if err != nil {
		return CredentialView{}, err
	}
	if m.isRunning() {
		if err := m.reloadLocked(ctx, prev, saved); err != nil {
			_, _ = m.store.Update(func(st *State) error { *st = *prev; return nil })
			return CredentialView{}, err
		}
	}
	return updated.View(), nil
}

// RotateCredential replaces a credential's password with a new strong random
// secret (or the caller-supplied password) and reloads GOST.
func (m *Manager) RotateCredential(ctx context.Context, id, newPassword string) (Credential, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	if newPassword == "" {
		newPassword = GeneratePassword()
	}
	prev := m.store.Get()
	idx := findCred(prev.Credentials, id)
	if idx < 0 {
		return Credential{}, ErrNotFound
	}
	candidate := prev.Credentials[idx]
	candidate.Password = newPassword
	if err := ValidateCredential(candidate); err != nil {
		return Credential{}, err
	}

	var rotated Credential
	saved, err := m.store.Update(func(st *State) error {
		idx := findCred(st.Credentials, id)
		if idx < 0 {
			return ErrNotFound
		}
		now := time.Now().UTC()
		c := &st.Credentials[idx]
		c.Password = newPassword
		c.UpdatedAt = now
		c.RotatedAt = &now
		rotated = *c
		return nil
	})
	if err != nil {
		return Credential{}, err
	}
	if m.isRunning() {
		if err := m.reloadLocked(ctx, prev, saved); err != nil {
			_, _ = m.store.Update(func(st *State) error { *st = *prev; return nil })
			return Credential{}, err
		}
	}
	return rotated, nil
}

// DeleteCredential revokes and removes a credential and reloads GOST.
func (m *Manager) DeleteCredential(ctx context.Context, id string) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	prev := m.store.Get()
	saved, err := m.store.Update(func(st *State) error {
		idx := findCred(st.Credentials, id)
		if idx < 0 {
			return ErrNotFound
		}
		st.Credentials = slices.Delete(st.Credentials, idx, idx+1)
		return nil
	})
	if err != nil {
		return err
	}
	if m.isRunning() {
		if err := m.reloadLocked(ctx, prev, saved); err != nil {
			_, _ = m.store.Update(func(st *State) error { *st = *prev; return nil })
			return err
		}
	}
	return nil
}

// ExportCredential builds the FireX/Mihomo YAML and routing guidance for id.
func (m *Manager) ExportCredential(id string, opts ExportOptions) (FireXExport, error) {
	if err := opts.Validate(); err != nil {
		return FireXExport{}, err
	}
	st := m.store.Get()
	idx := findCred(st.Credentials, id)
	if idx < 0 {
		return FireXExport{}, ErrNotFound
	}
	certPath, keyPath := ResolveCertPaths(m.store.Dir(), st)
	cert := InspectCertPair(st.TLS.Mode, certPath, keyPath)
	return BuildFireXExport(st, st.Credentials[idx], cert, DetectNetwork(), opts), nil
}

func findCred(list []Credential, id string) int {
	for i := range list {
		if list[i].ID == id {
			return i
		}
	}
	return -1
}

func (m *Manager) isRunning() bool {
	m.rtMu.RLock()
	defer m.rtMu.RUnlock()
	return m.runState == RunStateRunning && m.cmd != nil && m.cmd.Process != nil
}

func (m *Manager) applyStateLocked(ctx context.Context, prev, next *State) error {
	if !next.Enabled {
		m.stopProcessLocked()
		return nil
	}
	if !m.isRunning() {
		return m.startProcessLocked(ctx, next)
	}
	if prev.BinaryPath != next.BinaryPath {
		m.stopProcessLocked()
		if err := m.startProcessLocked(ctx, next); err != nil {
			_ = m.startProcessLocked(ctx, prev)
			return err
		}
		return nil
	}
	return m.reloadLocked(ctx, prev, next)
}

func (m *Manager) ensureCertLocked(st *State) (certPath, keyPath string, err error) {
	certPath, keyPath = ResolveCertPaths(m.store.Dir(), st)
	info := InspectCertPair(st.TLS.Mode, certPath, keyPath)
	if info.Available {
		return certPath, keyPath, nil
	}
	if st.TLS.Mode == TLSModeSelfSigned {
		var hosts []string
		if st.PublicHost != "" {
			hosts = append(hosts, st.PublicHost)
		}
		if _, err := GenerateSelfSignedCert(m.store.Dir(), SelfSignedOptions{
			CommonName: st.PublicHost,
			Hosts:      hosts,
		}); err != nil {
			return "", "", fmt.Errorf("auto-generate self-signed certificate: %w", err)
		}
		return certPath, keyPath, nil
	}
	return "", "", fmt.Errorf("TLS certificate is not ready: %s", info.Error)
}

func (m *Manager) startProcessLocked(ctx context.Context, st *State) error {
	bin := DetectBinary(m.store.Dir(), st.BinaryPath)
	if !bin.Found || !bin.ValidV3 {
		err := fmt.Errorf("%w: %s", ErrBinaryMissing, bin.Error)
		m.setErrorLocked(err.Error())
		return err
	}
	certPath, keyPath, err := m.ensureCertLocked(st)
	if err != nil {
		m.setErrorLocked(err.Error())
		return err
	}
	apiCfg, err := allocateLoopbackAPI()
	if err != nil {
		m.setErrorLocked(err.Error())
		return err
	}
	yamlStr, err := GenerateYAML(st, certPath, keyPath, apiCfg)
	if err != nil {
		m.setErrorLocked(err.Error())
		return err
	}
	if err := ValidateConfigDryRun(ctx, m.store.Dir(), bin.Path, yamlStr); err != nil {
		m.setErrorLocked(err.Error())
		return err
	}
	cfgPath := m.ConfigFilePath()
	if err := writeFileAtomic(cfgPath, []byte(yamlStr), 0o600); err != nil {
		m.setErrorLocked(err.Error())
		return err
	}

	m.stopProcessLocked()

	cmd := exec.Command(bin.Path, "-C", cfgPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.setErrorLocked(err.Error())
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		m.setErrorLocked(err.Error())
		return err
	}

	m.rtMu.Lock()
	m.runState = RunStateStarting
	m.desiredRunning = true
	m.lastError = ""
	m.apiCfg = apiCfg
	m.procGen++
	gen := m.procGen
	m.rtMu.Unlock()

	if err := cmd.Start(); err != nil {
		m.setErrorLocked("start gost failed: " + err.Error())
		return err
	}

	done := make(chan struct{})
	m.rtMu.Lock()
	m.cmd = cmd
	m.procDone = done
	m.startedAt = time.Now().UTC()
	m.rtMu.Unlock()

	m.logs.Append("system", fmt.Sprintf("started gost %s (pid %d) on %s:%d (%s)", bin.Version, cmd.Process.Pid, st.ListenHost, st.ListenPort, st.Mode))
	slog.Info("gost process started", "pid", cmd.Process.Pid, "version", bin.Version, "mode", st.Mode, "port", st.ListenPort)

	go m.pipeLogs("stdout", stdout)
	go m.pipeLogs("stderr", stderr)
	go m.waitProcess(cmd, done, gen)

	if err := m.waitReady(ctx, st, apiCfg, done, 5*time.Second); err != nil {
		m.stopProcessLocked()
		m.setErrorLocked(err.Error())
		return err
	}

	m.rtMu.Lock()
	if m.procGen == gen {
		m.runState = RunStateRunning
		m.lastError = ""
		m.backoff = 0
	}
	m.rtMu.Unlock()
	return nil
}

func (m *Manager) reloadLocked(ctx context.Context, prev, next *State) error {
	bin := DetectBinary(m.store.Dir(), next.BinaryPath)
	if !bin.Found || !bin.ValidV3 {
		return fmt.Errorf("%w: %s", ErrBinaryMissing, bin.Error)
	}
	certPath, keyPath, err := m.ensureCertLocked(next)
	if err != nil {
		return err
	}

	m.rtMu.RLock()
	running := m.runState == RunStateRunning && m.cmd != nil && m.cmd.Process != nil
	var apiCfg *InternalAPIConfig
	if m.apiCfg != nil {
		cp := *m.apiCfg
		apiCfg = &cp
	}
	proc := m.cmd
	done := m.procDone
	m.rtMu.RUnlock()

	if !running {
		if next.Enabled {
			return m.startProcessLocked(ctx, next)
		}
		yamlStr, err := GenerateYAML(next, certPath, keyPath, nil)
		if err != nil {
			return err
		}
		if err := ValidateConfigDryRun(ctx, m.store.Dir(), bin.Path, yamlStr); err != nil {
			return err
		}
		return writeFileAtomic(m.ConfigFilePath(), []byte(yamlStr), 0o600)
	}

	yamlStr, err := GenerateYAML(next, certPath, keyPath, apiCfg)
	if err != nil {
		return err
	}
	if err := ValidateConfigDryRun(ctx, m.store.Dir(), bin.Path, yamlStr); err != nil {
		return err
	}

	cfgPath := m.ConfigFilePath()
	backup, hadBackup := readBackup(cfgPath)
	if err := writeFileAtomic(cfgPath, []byte(yamlStr), 0o600); err != nil {
		return err
	}

	// Trigger live reload via loopback API first, falling back to SIGHUP.
	var reloadErr error
	if apiCfg != nil {
		reloadErr = newAPIClient(*apiCfg).Reload(ctx)
	}
	if reloadErr != nil && proc != nil && proc.Process != nil {
		reloadErr = sendReloadSignal(proc.Process)
	}
	if reloadErr == nil {
		reloadErr = m.waitReady(ctx, next, apiCfg, done, 4*time.Second)
	}
	if reloadErr == nil {
		m.logs.Append("system", "gost configuration reloaded smoothly")
		slog.Info("gost configuration reloaded", "mode", next.Mode, "port", next.ListenPort)
		return nil
	}

	// Listener/port changes can sometimes require a clean process restart; try
	// restart before rolling back to the previous known-good configuration.
	m.logs.Append("system", "in-place reload failed ("+reloadErr.Error()+"), attempting clean restart")
	m.stopProcessLocked()
	if err := m.startProcessLocked(ctx, next); err == nil {
		return nil
	} else {
		reloadErr = err
	}

	// Roll back to previous known-good gost.yaml and restore service.
	m.logs.Append("system", "rolling back GOST configuration after failed apply: "+reloadErr.Error())
	if hadBackup {
		_ = writeFileAtomic(cfgPath, backup, 0o600)
	}
	if prev != nil && prev.Enabled {
		_ = m.startProcessLocked(ctx, prev)
	}
	return fmt.Errorf("reload failed (rolled back to previous configuration): %w", reloadErr)
}

func (m *Manager) stopProcessLocked() {
	m.rtMu.Lock()
	m.desiredRunning = false
	cmd := m.cmd
	done := m.procDone
	m.cmd = nil
	m.procDone = nil
	m.apiCfg = nil
	m.runState = RunStateStopped
	m.rtMu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = sendStopSignal(cmd.Process)
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	m.logs.Append("system", "gost process stopped")
	slog.Info("gost process stopped")
}

func (m *Manager) waitProcess(cmd *exec.Cmd, done chan struct{}, gen uint64) {
	err := cmd.Wait()
	close(done)

	m.rtMu.Lock()
	if m.procGen != gen {
		m.rtMu.Unlock()
		return
	}
	shouldRestart := m.desiredRunning && !m.shuttingDown
	m.cmd = nil
	m.procDone = nil
	if shouldRestart {
		m.runState = RunStateError
		if err != nil {
			m.lastError = "gost exited unexpectedly: " + err.Error()
		} else {
			m.lastError = "gost exited unexpectedly"
		}
		if m.backoff == 0 {
			m.backoff = time.Second
		} else {
			m.backoff = min(m.backoff*2, 30*time.Second)
		}
		delay := m.backoff
		errMsg := m.lastError
		stopGen := m.stopGen
		m.bgWG.Add(1)
		m.rtMu.Unlock()

		m.logs.Append("system", fmt.Sprintf("%s; restarting in %s", errMsg, delay))
		slog.Warn("gost process exited unexpectedly; scheduling restart", "delay", delay, "err", err)
		go m.scheduleRestart(delay, gen, stopGen)
		return
	}
	m.runState = RunStateStopped
	m.rtMu.Unlock()
}

func (m *Manager) scheduleRestart(delay time.Duration, gen, stopGen uint64) {
	defer m.bgWG.Done()

	m.rtMu.RLock()
	bgCtx := m.bgCtx
	m.rtMu.RUnlock()
	if bgCtx == nil {
		bgCtx = context.Background()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-bgCtx.Done():
		return
	case <-timer.C:
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.rtMu.RLock()
	stillWanted := !m.shuttingDown && m.stopGen == stopGen && m.desiredRunning && m.procGen == gen
	m.rtMu.RUnlock()
	if !stillWanted {
		return
	}
	st := m.store.Get()
	if !st.Enabled {
		return
	}
	ctx, cancel := context.WithTimeout(bgCtx, 15*time.Second)
	defer cancel()
	if err := m.startProcessLocked(ctx, st); err != nil {
		slog.Error("gost auto-restart failed", "err", err)
		// Keep the crash-recovery backoff loop alive unless an explicit stop or
		// shutdown occurred while we were retrying.
		enabled := m.store.Get().Enabled
		m.rtMu.Lock()
		if !m.shuttingDown && m.stopGen == stopGen && enabled {
			m.desiredRunning = true
			if m.backoff == 0 {
				m.backoff = time.Second
			} else {
				m.backoff = min(m.backoff*2, 30*time.Second)
			}
			nextDelay := m.backoff
			nextGen := m.procGen
			m.bgWG.Add(1)
			m.rtMu.Unlock()

			m.logs.Append("system", fmt.Sprintf("gost auto-restart failed (%s); retrying in %s", err.Error(), nextDelay))
			go m.scheduleRestart(nextDelay, nextGen, stopGen)
			return
		}
		m.rtMu.Unlock()
	}
}

func (m *Manager) waitReady(ctx context.Context, st *State, apiCfg *InternalAPIConfig, done chan struct{}, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	probeTargets := []string{probeAddress(st.ListenHost, st.ListenPort)}
	if st.HTTPEnabled {
		probeTargets = append(probeTargets, probeAddress(st.ListenHost, st.HTTPListenPort))
	}

	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			return errors.New("gost process exited before becoming ready (check logs)")
		default:
		}

		allUp := true
		for _, target := range probeTargets {
			conn, err := net.DialTimeout("tcp", target, 250*time.Millisecond)
			if err != nil {
				allUp = false
				lastErr = fmt.Errorf("listener %s not ready: %w", target, err)
				break
			}
			_ = conn.Close()
		}
		if allUp && apiCfg != nil {
			cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			stats, err := newAPIClient(*apiCfg).Stats(cctx)
			cancel()
			if err != nil {
				allUp = false
				lastErr = fmt.Errorf("gost loopback API not ready: %w", err)
			} else if _, ok := stats.Services["fg-relay"]; !ok {
				allUp = false
				lastErr = errors.New("service fg-relay not active after load")
			} else if st.HTTPEnabled {
				if _, ok := stats.Services["fg-https"]; !ok {
					allUp = false
					lastErr = errors.New("service fg-https not active after load")
				}
			}
		}
		if allUp {
			return nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	if lastErr == nil {
		lastErr = errors.New("timed out waiting for gost to become ready")
	}
	return lastErr
}

func (m *Manager) pipeLogs(stream string, r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for sc.Scan() {
		line := SanitizeLogLine(sc.Text(), m.activeSecrets())
		m.logs.Append(stream, line)
	}
}

func (m *Manager) activeSecrets() []string {
	secrets := m.store.CredentialSecrets()
	m.rtMu.RLock()
	if m.apiCfg != nil && m.apiCfg.Password != "" {
		secrets = append(secrets, m.apiCfg.Password)
	}
	m.rtMu.RUnlock()
	return secrets
}

func (m *Manager) setErrorLocked(msg string) {
	m.rtMu.Lock()
	m.runState = RunStateError
	m.lastError = msg
	m.rtMu.Unlock()
}

func probeAddress(host string, port int) string {
	switch host {
	case "", "0.0.0.0":
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	case "::":
		return net.JoinHostPort("::1", strconv.Itoa(port))
	default:
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
}

func allocateLoopbackAPI() (*InternalAPIConfig, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("allocate loopback port for GOST API: %w", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return &InternalAPIConfig{
		Addr:     addr,
		Username: "fgapi_" + hex.EncodeToString(b[:8]),
		Password: hex.EncodeToString(b[8:]),
	}, nil
}

func readBackup(path string) ([]byte, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return b, true
}
