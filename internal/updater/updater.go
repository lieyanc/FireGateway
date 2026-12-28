// Package updater implements OTA self-update from GitHub releases.
//
// Releases are discovered through version.json (GitHub direct CDN links or a
// user-configured FireRepoDownloader-compatible proxy mirror). When an Ed25519
// signing public key is configured and .sig assets are published, signatures
// are verified strictly (invalid signatures are always rejected; HTTP 404 falls
// back to mandatory SHA-256 verification). The platform binary is verified
// against the single SHA256SUMS manifest (with a transitional 404 fallback to
// per-asset .sha256), re-verified right before install to prevent TOCTOU,
// staged atomically in the executable directory with a hard-linked .bak
// snapshot, and protected by startup health probing with automatic rollback.
package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lieyanc/FireGateway/internal/version"
)

type Config struct {
	Enabled       bool   `json:"enabled"`
	Channel       string `json:"channel"`       // stable | dev
	CheckInterval int    `json:"checkInterval"` // seconds
	Source        string `json:"source"`        // github | proxy
	ProxyBaseURL  string `json:"proxyBaseUrl"`
	Repo          string `json:"repo"` // owner/name
}

type Status struct {
	State            string  `json:"state"`
	CurrentVersion   string  `json:"currentVersion"`
	LatestVersion    string  `json:"latestVersion,omitempty"`
	IsPrerelease     bool    `json:"isPrerelease"`
	Progress         float64 `json:"progress,omitempty"`
	DownloadProgress float64 `json:"downloadProgress,omitempty"`
	Error            string  `json:"error,omitempty"`
	LastCheck        string  `json:"lastCheck,omitempty"`
	ReleaseNotes     string  `json:"releaseNotes,omitempty"`
}

type CheckResult struct {
	HasUpdate      bool   `json:"hasUpdate"`
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion,omitempty"`
	IsPrerelease   bool   `json:"isPrerelease"`
	ReleaseNotes   string `json:"releaseNotes,omitempty"`
	Channel        string `json:"channel"`
}

type RestartHooks struct {
	// BeforeExec runs right before the process is replaced (close listeners,
	// flush state). Returning an error aborts the apply.
	BeforeExec func(tag string) error
	// OnExecFailure is called when applying or exec'ing the new binary fails.
	OnExecFailure func(error)
	// IsBusy reports whether the application is processing work that should
	// not be interrupted by a restart. When set, the updater waits for it to
	// return false (bounded by idleWaitTimeout) before applying an update.
	IsBusy func() bool
}

type Updater struct {
	cfg     func() Config
	dataDir func() string
	logger  *slog.Logger
	hooks   RestartHooks

	mu     sync.RWMutex
	status Status

	bgCtx context.Context

	pendingBinaryPath string
	pendingTag        string
	pendingHash       string
	forceApply        chan struct{} // closed to interrupt the current idle wait; guarded by mu
}

const (
	appName = "firegateway"

	// SHA256SUMSName is the single checksum manifest published with every
	// release, in native sha256sum format: "<hash>  <bare file name>".
	SHA256SUMSName = "SHA256SUMS"

	defaultChannel       = "stable"
	defaultCheckInterval = 3600
	defaultRepo          = "lieyanc/FireGateway"

	startupDelay     = 30 * time.Second
	minCheckInterval = time.Minute
	checkTimeout     = 30 * time.Second
	idleWaitTimeout  = 10 * time.Minute
	idlePollInterval = 5 * time.Second
	downloadTimeout  = 30 * time.Minute

	maxProxyReleaseSize       = 2 << 20
	maxManifestSize           = 64 << 10
	maxSumsSize               = 64 << 10
	maxSignatureSize          = 4 << 10
	maxBinarySize       int64 = 512 << 20

	// SourceGitHub downloads release assets straight from
	// github.com/<repo>/releases/download/... links, which are CDN
	// redirects and not subject to GitHub REST API rate limits.
	SourceGitHub = "github"
	// SourceProxy routes release lookups and downloads through the
	// user-configured ProxyBaseURL mirror (FireRepoDownloader API).
	SourceProxy = "proxy"

	progressChecking      = 5
	progressReleaseFound  = 10
	progressDownloadStart = 10
	progressDownloadDone  = 90
	progressVerifyStart   = 92
	progressVerifyDone    = 95
	progressApplying      = 98
	progressComplete      = 100
)

var (
	// githubBaseURL is a var so tests can point direct-source checks at a local server.
	githubBaseURL = "https://github.com"
	// signingPublicKeyHex holds the optional 32-byte hex-encoded Ed25519 release
	// signing public key. When non-empty, .sig files for version.json and
	// SHA256SUMS are verified strictly (404 degrades to SHA-256; invalid
	// signatures and transport errors are hard-rejected).
	signingPublicKeyHex = ""
)

// New creates an updater. cfg and dataDir are called on every use, so config
// changes at runtime are picked up without recreating the updater.
func New(cfg func() Config, dataDir func() string, logger *slog.Logger, hooks RestartHooks) *Updater {
	if logger == nil {
		logger = slog.Default()
	}
	return &Updater{
		cfg:     cfg,
		dataDir: dataDir,
		logger:  logger,
		hooks:   hooks,
		status: Status{
			State:          "idle",
			CurrentVersion: version.Version,
		},
	}
}

// ConfirmHealthy marks the freshly updated process as healthy and cleans up
// the rollback backup / readiness marker. Call only after the service has
// passed startup probes and stayed alive cleanly.
func (u *Updater) ConfirmHealthy() {
	cleanupSuccessfulBackup(u.logger)
}

func (u *Updater) Status() Status {
	u.mu.RLock()
	defer u.mu.RUnlock()
	s := u.status
	s.CurrentVersion = version.Version
	return s
}

// CheckOnly looks up the latest release for the configured channel without
// downloading anything.
func (u *Updater) CheckOnly(ctx context.Context) (CheckResult, error) {
	cfg := normalizeConfig(u.cfg())
	result := CheckResult{
		CurrentVersion: version.Version,
		Channel:        cfg.Channel,
	}

	release, hasUpdate, err := u.checkForUpdate(ctx, cfg)
	if err != nil {
		return result, err
	}

	u.mu.Lock()
	u.status.LastCheck = time.Now().UTC().Format(time.RFC3339)
	u.mu.Unlock()

	if release == nil {
		return result, nil
	}

	result.HasUpdate = hasUpdate
	result.LatestVersion = release.displayVersion()
	result.IsPrerelease = release.Prerelease
	result.ReleaseNotes = release.Body

	u.mu.Lock()
	u.status.LatestVersion = release.displayVersion()
	u.status.IsPrerelease = release.Prerelease
	u.status.ReleaseNotes = release.Body
	u.mu.Unlock()

	return result, nil
}

// StartUpdate runs check → download (→ apply on stable) in the background.
// The passed context is ignored on purpose: a request context would be
// canceled as soon as the HTTP response is written, so the long-lived
// context from StartBackground is used instead.
func (u *Updater) StartUpdate(_ context.Context) {
	go u.performUpdate(u.bgContext())
}

// ApplyPending installs a downloaded dev-channel update that is waiting in
// the "ready" state and restarts the process. Force skips the idle wait and
// can also interrupt an update already waiting for active connections.
func (u *Updater) ApplyPending(_ context.Context, force bool) error {
	u.mu.Lock()
	state := u.status.State
	if state == "waiting" && force && u.forceApply != nil {
		select {
		case <-u.forceApply:
		default:
			close(u.forceApply)
		}
		u.mu.Unlock()
		return nil
	}
	path := u.pendingBinaryPath
	tag := u.pendingTag
	expectedHash := u.pendingHash

	if state != "ready" || path == "" {
		u.mu.Unlock()
		return fmt.Errorf("no pending update to apply")
	}

	forceSignal := u.prepareApplyLocked(force)
	u.pendingBinaryPath = ""
	u.pendingTag = ""
	u.pendingHash = ""
	u.mu.Unlock()

	go u.applyWhenIdle(u.bgContext(), path, tag, expectedHash, forceSignal)
	return nil
}

// prepareApplyLocked reserves a single apply worker for both update channels.
func (u *Updater) prepareApplyLocked(force bool) <-chan struct{} {
	u.status.State = "waiting"
	u.status.Progress = progressVerifyDone
	u.status.DownloadProgress = 0
	u.forceApply = make(chan struct{})
	if force {
		close(u.forceApply)
	}
	return u.forceApply
}

func (u *Updater) applyWhenIdle(ctx context.Context, path, tag, expectedHash string, force <-chan struct{}) {
	if err := u.waitForIdle(ctx, force); err != nil {
		u.setError("apply canceled while waiting for idle: " + err.Error())
		return
	}
	u.mu.Lock()
	u.status.State = "applying"
	u.status.Progress = progressApplying
	u.forceApply = nil
	u.mu.Unlock()

	// Let the apply (including force-while-waiting) HTTP response go out.
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		u.setError("apply canceled before restart: " + err.Error())
		return
	}
	if err := u.applyUpdate(path, tag, expectedHash); err != nil {
		u.notifyExecFailure(err)
		u.setError("apply failed: " + err.Error())
	}
}

// DismissPending discards a downloaded update waiting in the "ready" state.
func (u *Updater) DismissPending() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.status.State == "ready" {
		if u.pendingBinaryPath != "" {
			_ = os.Remove(u.pendingBinaryPath)
		}
		u.pendingBinaryPath = ""
		u.pendingTag = ""
		u.pendingHash = ""
		u.status.State = "idle"
		u.status.LatestVersion = ""
		u.status.Progress = 0
		u.status.DownloadProgress = 0
		u.status.Error = ""
	}
}

// StartBackground stores ctx as the long-lived context for manual updates
// and starts the periodic check loop. The loop always runs and re-reads
// Enabled on every tick, so enabling updates at runtime takes effect without
// a restart.
func (u *Updater) StartBackground(ctx context.Context) {
	u.mu.Lock()
	u.bgCtx = ctx
	u.mu.Unlock()

	cfg := normalizeConfig(u.cfg())
	if cfg.Enabled {
		u.logger.Info("update: automatic checks enabled", "channel", cfg.Channel, "source", cfg.Source, "interval", cfg.CheckInterval)
	} else {
		u.logger.Info("update: automatic checks disabled")
	}
	go u.loop(ctx)
}

func (u *Updater) bgContext() context.Context {
	u.mu.RLock()
	defer u.mu.RUnlock()
	if u.bgCtx != nil {
		return u.bgCtx
	}
	return context.Background()
}

func (u *Updater) loop(ctx context.Context) {
	select {
	case <-time.After(startupDelay):
	case <-ctx.Done():
		return
	}

	u.checkAndUpdate(ctx)

	for {
		cfg := normalizeConfig(u.cfg())
		interval := time.Duration(cfg.CheckInterval) * time.Second
		if interval < minCheckInterval {
			interval = minCheckInterval
		}
		select {
		case <-time.After(interval):
			u.checkAndUpdate(ctx)
		case <-ctx.Done():
			return
		}
	}
}

func (u *Updater) checkAndUpdate(ctx context.Context) {
	cfg := normalizeConfig(u.cfg())
	if !cfg.Enabled {
		return
	}
	u.performUpdate(ctx)
}

func (u *Updater) performUpdate(ctx context.Context) {
	cfg := normalizeConfig(u.cfg())

	u.mu.Lock()
	switch u.status.State {
	case "checking", "ready", "downloading", "waiting", "applying":
		u.mu.Unlock()
		return
	}
	u.status.State = "checking"
	u.status.Progress = progressChecking
	u.status.Error = ""
	u.status.DownloadProgress = 0
	u.mu.Unlock()

	release, hasUpdate, err := u.checkForUpdate(ctx, cfg)
	if err != nil {
		u.setError("check failed: " + err.Error())
		return
	}
	if release == nil || !hasUpdate {
		u.mu.Lock()
		u.status.State = "idle"
		u.status.Progress = 0
		u.status.DownloadProgress = 0
		u.status.LastCheck = time.Now().UTC().Format(time.RFC3339)
		u.mu.Unlock()
		return
	}

	u.mu.Lock()
	u.status.LatestVersion = release.displayVersion()
	u.status.IsPrerelease = release.Prerelease
	u.status.ReleaseNotes = release.Body
	u.status.LastCheck = time.Now().UTC().Format(time.RFC3339)
	u.status.Progress = progressReleaseFound
	u.mu.Unlock()

	binaryPath, expectedHash, err := u.download(ctx, cfg, release)
	if err != nil {
		u.setError("download failed: " + err.Error())
		return
	}

	// Stable means the user opted into automatic updates to releases; dev
	// builds wait in "ready" for explicit confirmation.
	if cfg.Channel == "stable" {
		u.mu.Lock()
		forceSignal := u.prepareApplyLocked(false)
		u.mu.Unlock()
		u.applyWhenIdle(ctx, binaryPath, release.TagName, expectedHash, forceSignal)
		return
	}

	u.mu.Lock()
	u.status.State = "ready"
	u.status.Progress = progressVerifyDone
	u.status.DownloadProgress = 0
	u.pendingBinaryPath = binaryPath
	u.pendingTag = release.TagName
	u.pendingHash = expectedHash
	u.mu.Unlock()
	u.logger.Info("update: pre-release ready, waiting for confirmation", "tag", release.TagName, "version", release.displayVersion())
}

func (u *Updater) setError(msg string) {
	u.logger.Warn("update: " + msg)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status.State = "failed"
	u.forceApply = nil
	u.status.Error = msg
	u.status.LastCheck = time.Now().UTC().Format(time.RFC3339)
}

func clampProgress(progress float64) float64 {
	if progress < 0 {
		return 0
	}
	if progress > 100 {
		return 100
	}
	return progress
}

func overallDownloadProgress(downloadProgress float64) float64 {
	downloadProgress = clampProgress(downloadProgress)
	span := progressDownloadDone - progressDownloadStart
	return progressDownloadStart + downloadProgress*float64(span)/100
}

func (u *Updater) notifyExecFailure(err error) {
	if err == nil || u.hooks.OnExecFailure == nil {
		return
	}
	u.hooks.OnExecFailure(err)
}

// waitForIdle blocks until the application reports no in-flight work. A
// canceled application context aborts the update; a timeout or an explicit
// force request permits applying while work is still reported as active.
func (u *Updater) waitForIdle(ctx context.Context, force <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-force:
		u.logger.Warn("update: forced apply requested, skipping idle wait")
		return ctx.Err()
	default:
	}
	if u.hooks.IsBusy == nil || !u.hooks.IsBusy() {
		return nil
	}
	u.logger.Info("update: waiting for in-flight work before applying", "maxWait", idleWaitTimeout.String())
	deadline := time.After(idleWaitTimeout)
	ticker := time.NewTicker(idlePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-force:
			u.logger.Warn("update: forced apply requested, interrupting idle wait")
			return ctx.Err()
		case <-deadline:
			u.logger.Warn("update: idle wait timed out, applying anyway")
			return ctx.Err()
		case <-ticker.C:
			if !u.hooks.IsBusy() {
				return ctx.Err()
			}
		}
	}
}

// releaseInfo mirrors the GitHub release JSON served by the proxy mirror,
// so its tags follow GitHub's snake_case.
type releaseInfo struct {
	TagName         string      `json:"tag_name"`
	TargetCommitish string      `json:"target_commitish"`
	Prerelease      bool        `json:"prerelease"`
	Body            string      `json:"body"`
	Assets          []assetInfo `json:"assets"`
	Version         string      `json:"-"`
	Commit          string      `json:"-"`
	BuildTime       string      `json:"-"`
	ExpectedHash    string      `json:"-"`
}

type assetInfo struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// releaseVersionInfo is the version.json release asset written by CI
// (.github/workflows/release.yml). Its field names are part of the release
// protocol; change both sides together.
type releaseVersionInfo struct {
	Version      string            `json:"version"`
	Commit       string            `json:"commit"`
	BuildTime    string            `json:"build_time"`
	Tag          string            `json:"tag"`
	Assets       map[string]string `json:"assets,omitempty"`
	ReleaseNotes string            `json:"release_notes,omitempty"`
}

func (r releaseInfo) displayVersion() string {
	if strings.TrimSpace(r.Version) != "" {
		return strings.TrimSpace(r.Version)
	}
	return r.TagName
}

func (u *Updater) checkForUpdate(ctx context.Context, cfg Config) (*releaseInfo, bool, error) {
	if _, _, err := splitRepo(cfg.Repo); err != nil {
		return nil, false, err
	}
	if cfg.Source == SourceProxy && cfg.ProxyBaseURL == "" {
		return nil, false, fmt.Errorf("proxy update source requires update.proxyBaseUrl")
	}

	checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	var (
		release *releaseInfo
		err     error
	)
	if cfg.Source == SourceProxy {
		release, err = u.fetchReleaseViaProxy(checkCtx, cfg)
	} else {
		release, err = u.fetchReleaseFromGitHub(checkCtx, cfg)
	}
	if err != nil || release == nil {
		return nil, false, err
	}
	if !u.isNewer(*release, cfg.Channel) {
		u.logger.Info("update: already up to date", "latest", release.displayVersion(), "current", version.Version)
		return release, false, nil
	}
	return release, true, nil
}

// fetchReleaseFromGitHub resolves the latest release without touching the
// GitHub REST API: it fetches version.json straight from the release
// download URL (fixed "dev" tag, or the "latest" redirect for stable) and
// synthesizes the asset list from the tag it names.
func (u *Updater) fetchReleaseFromGitHub(ctx context.Context, cfg Config) (*releaseInfo, error) {
	base := strings.TrimRight(githubBaseURL, "/") + "/" + cfg.Repo + "/releases"
	versionURL := base + "/latest/download/version.json"
	if cfg.Channel != "stable" {
		versionURL = base + "/download/dev/version.json"
	}
	u.logger.Info("update check", "url", versionURL)

	body, status, err := u.httpGetBounded(ctx, versionURL, maxManifestSize)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		u.logger.Info("update: no release found", "channel", cfg.Channel)
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d", status)
	}

	var info releaseVersionInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("decode version metadata: %w", err)
	}
	tag := strings.TrimSpace(info.Tag)
	if cfg.Channel != "stable" {
		tag = "dev"
	} else if tag == "" {
		return nil, fmt.Errorf("version metadata missing release tag")
	}
	if err := validatePathSegment(tag); err != nil {
		return nil, fmt.Errorf("invalid release tag %q: %w", tag, err)
	}

	sigURL := base + "/download/" + url.PathEscape(tag) + "/version.json.sig"
	if err := u.verifyOptionalSignature(ctx, body, sigURL); err != nil {
		return nil, fmt.Errorf("verify version metadata: %w", err)
	}

	expectedHash, err := expectedHashFromManifest(info, targetName())
	if err != nil {
		return nil, err
	}

	target := targetName()
	assetNames := []string{target, SHA256SUMSName, target + ".sha256", "version.json"}
	assets := make([]assetInfo, 0, len(assetNames))
	for _, name := range assetNames {
		assets = append(assets, assetInfo{
			Name:               name,
			BrowserDownloadURL: base + "/download/" + url.PathEscape(tag) + "/" + url.PathEscape(name),
		})
	}
	return &releaseInfo{
		TagName:      tag,
		Prerelease:   cfg.Channel != "stable",
		Body:         strings.TrimSpace(info.ReleaseNotes),
		Assets:       assets,
		Version:      strings.TrimSpace(info.Version),
		Commit:       strings.TrimSpace(info.Commit),
		BuildTime:    strings.TrimSpace(info.BuildTime),
		ExpectedHash: expectedHash,
	}, nil
}

func (u *Updater) fetchReleaseViaProxy(ctx context.Context, cfg Config) (*releaseInfo, error) {
	owner, repo, err := splitRepo(cfg.Repo)
	if err != nil {
		return nil, err
	}
	tag := "latest"
	if cfg.Channel != "stable" {
		tag = "dev"
	}

	apiURL := fmt.Sprintf("%s/api/releases/%s/%s/%s", cfg.ProxyBaseURL, url.PathEscape(owner), url.PathEscape(repo), tag)
	u.logger.Info("update check", "url", apiURL)

	body, status, err := u.httpGetBounded(ctx, apiURL, maxProxyReleaseSize)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		u.logger.Info("update: no release found", "channel", cfg.Channel)
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d", status)
	}

	var release releaseInfo
	if err := json.Unmarshal(body, &release); err != nil {
		return nil, fmt.Errorf("decode release: %w", err)
	}
	if err := validatePathSegment(strings.TrimSpace(release.TagName)); err != nil {
		return nil, fmt.Errorf("invalid proxy release tag %q: %w", release.TagName, err)
	}

	// Load version.json when published on the release (both stable and dev) so
	// optional Ed25519 signatures, asset bindings, and manifest release_notes
	// are verified consistently across direct and proxy sources.
	if versionAsset := findAsset(release.Assets, "version.json"); versionAsset != nil {
		if err := u.loadReleaseVersion(ctx, cfg, &release, versionAsset); err != nil {
			if cfg.Channel != "stable" {
				// Signature / integrity errors must never be downgraded to warnings.
				if errors.Is(err, errSignatureFailed) || errors.Is(err, errManifestInvalid) {
					return nil, err
				}
				u.logger.Warn("update: version metadata unavailable", "tag", release.TagName, "err", err)
			} else if errors.Is(err, errSignatureFailed) || errors.Is(err, errManifestInvalid) {
				return nil, err
			}
		}
	}
	return &release, nil
}

var (
	errSignatureFailed = errors.New("signature verification failed")
	errManifestInvalid = errors.New("invalid release manifest")
)

func (u *Updater) loadReleaseVersion(ctx context.Context, cfg Config, release *releaseInfo, versionAsset *assetInfo) error {
	body, err := u.fetchAsset(ctx, cfg, versionAsset, maxManifestSize)
	if err != nil {
		return err
	}
	var info releaseVersionInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return fmt.Errorf("%w: decode version metadata: %w", errManifestInvalid, err)
	}
	sigURL := u.resolveDownloadURL(cfg, versionAsset.BrowserDownloadURL+".sig")
	if err := u.verifyOptionalSignature(ctx, body, sigURL); err != nil {
		return fmt.Errorf("%w: verify version metadata: %w", errSignatureFailed, err)
	}
	expectedHash, err := expectedHashFromManifest(info, targetName())
	if err != nil {
		return fmt.Errorf("%w: %w", errManifestInvalid, err)
	}
	release.Version = strings.TrimSpace(info.Version)
	release.Commit = strings.TrimSpace(info.Commit)
	release.BuildTime = strings.TrimSpace(info.BuildTime)
	release.ExpectedHash = expectedHash
	// Prefer release_notes bound to this exact build over the mutable release
	// body; keep the proxy body fallback for legacy manifests (TODO(ota-compat)).
	if notes := strings.TrimSpace(info.ReleaseNotes); notes != "" {
		release.Body = notes
	}
	return nil
}

// expectedHashFromManifest returns the lowercased hex digest for target when
// the manifest includes an assets map. Legacy manifests without an assets map
// return ("", nil) so verification still relies on SHA256SUMS (TODO(ota-compat)).
func expectedHashFromManifest(info releaseVersionInfo, target string) (string, error) {
	if len(info.Assets) == 0 {
		return "", nil
	}
	digest, ok := info.Assets[target]
	if !ok {
		return "", fmt.Errorf("version manifest does not contain asset %q", target)
	}
	if !isValidSHA256Hex(digest) {
		return "", fmt.Errorf("version manifest has invalid sha256 digest for %q", target)
	}
	return strings.ToLower(digest), nil
}

func findAsset(assets []assetInfo, name string) *assetInfo {
	for i := range assets {
		if assets[i].Name == name {
			return &assets[i]
		}
	}
	return nil
}

func (u *Updater) isNewer(release releaseInfo, channel string) bool {
	current := version.Version
	remoteTag := release.TagName
	if current == "dev" {
		// Local unversioned builds always see a valid update; on the stable
		// channel still require a valid SemVer release tag.
		if channel == "stable" {
			_, ok := parseSemver(remoteTag)
			return ok
		}
		return true
	}
	if channel == "stable" {
		return semverGreater(remoteTag, current)
	}

	// Dev channel: a different commit means an update, regardless of order,
	// because run numbers are unreliable after reruns and force-pushes.
	remoteCommit := normalizeCommit(release.Commit)
	if remoteCommit == "" {
		remoteCommit = normalizeCommit(release.TargetCommitish)
	}
	currentCommit := normalizeCommit(version.Commit)
	if remoteCommit != "" && currentCommit != "" {
		return remoteCommit != currentCommit
	}

	remoteVersion := release.displayVersion()
	if remoteTag == "dev" && remoteVersion == "dev" {
		u.logger.Warn("update: dev release missing comparable commit, skipping", "current", current, "remote", remoteTag)
		return false
	}

	remoteNum, remoteSHA := parseDevTag(remoteVersion)
	localNum, localSHA := parseDevTag(current)
	if remoteSHA != "" && localSHA != "" && remoteSHA == localSHA {
		return false
	}
	if remoteNum > 0 && localNum > 0 {
		return remoteNum > localNum
	}
	// Never guess: a wrong "newer" answer would loop self-updates forever.
	u.logger.Warn("update: cannot compare versions, skipping", "current", current, "remote", remoteVersion)
	return false
}

func normalizeCommit(commit string) string {
	commit = strings.TrimSpace(commit)
	if commit == "" || strings.EqualFold(commit, "unknown") {
		return ""
	}
	if len(commit) > 7 {
		return strings.ToLower(commit[:7])
	}
	return strings.ToLower(commit)
}

type semver struct {
	major      uint64
	minor      uint64
	patch      uint64
	prerelease []string
}

func semverGreater(a, b string) bool {
	av, okA := parseSemver(a)
	bv, okB := parseSemver(b)
	if !okA || !okB {
		return false
	}
	return compareSemver(av, bv) > 0
}

// parseSemver strictly validates a SemVer 2.0.0 version string (with optional
// leading "v"). Any malformed segment, non-numeric core component, leading
// zero on numeric identifiers, or empty prerelease/build identifier is
// rejected so invalid versions can never trigger an update.
func parseSemver(raw string) (semver, bool) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if s == "" {
		return semver{}, false
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		build := s[idx+1:]
		if !validSemverMeta(build, false) {
			return semver{}, false
		}
		s = s[:idx]
	}
	var prerelease []string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre := s[idx+1:]
		if !validSemverMeta(pre, true) {
			return semver{}, false
		}
		prerelease = strings.Split(pre, ".")
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	major, ok := parseUintStrict(parts[0])
	if !ok {
		return semver{}, false
	}
	minor, ok := parseUintStrict(parts[1])
	if !ok {
		return semver{}, false
	}
	patch, ok := parseUintStrict(parts[2])
	if !ok {
		return semver{}, false
	}
	return semver{
		major:      major,
		minor:      minor,
		patch:      patch,
		prerelease: prerelease,
	}, true
}

func compareSemver(a, b semver) int {
	for _, pair := range [3][2]uint64{{a.major, b.major}, {a.minor, b.minor}, {a.patch, b.patch}} {
		if pair[0] > pair[1] {
			return 1
		}
		if pair[0] < pair[1] {
			return -1
		}
	}
	if len(a.prerelease) == 0 && len(b.prerelease) == 0 {
		return 0
	}
	if len(a.prerelease) == 0 {
		return 1
	}
	if len(b.prerelease) == 0 {
		return -1
	}
	n := len(a.prerelease)
	if len(b.prerelease) < n {
		n = len(b.prerelease)
	}
	for i := 0; i < n; i++ {
		ai, bi := a.prerelease[i], b.prerelease[i]
		if ai == bi {
			continue
		}
		an, aNum := parseUintStrict(ai)
		bn, bNum := parseUintStrict(bi)
		switch {
		case aNum && bNum:
			if an > bn {
				return 1
			}
			return -1
		case aNum != bNum:
			if aNum {
				return -1
			}
			return 1
		default:
			if ai > bi {
				return 1
			}
			return -1
		}
	}
	if len(a.prerelease) > len(b.prerelease) {
		return 1
	}
	if len(a.prerelease) < len(b.prerelease) {
		return -1
	}
	return 0
}

func parseUintStrict(s string) (uint64, bool) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func validSemverMeta(s string, isPrerelease bool) bool {
	if s == "" {
		return false
	}
	for _, ident := range strings.Split(s, ".") {
		if ident == "" {
			return false
		}
		allDigits := true
		for i := 0; i < len(ident); i++ {
			c := ident[i]
			isDigit := c >= '0' && c <= '9'
			isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
			if !isDigit && !isAlpha && c != '-' {
				return false
			}
			if !isDigit {
				allDigits = false
			}
		}
		if isPrerelease && allDigits && len(ident) > 1 && ident[0] == '0' {
			return false
		}
	}
	return true
}

// parseDevTag splits the CI dev version format dev-{run:%04d}-{yyyymmdd}-{sha}.
func parseDevTag(tag string) (runNumber int, sha string) {
	parts := strings.SplitN(tag, "-", 4)
	if len(parts) >= 4 && parts[0] == "dev" {
		n, _ := strconv.Atoi(parts[1])
		return n, strings.ToLower(parts[3])
	}
	return 0, ""
}

// targetName is the release asset name for this platform. It must match the
// CI build matrix target names exactly: firegateway-{goos}-{goarch}{.exe}.
func targetName() string {
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	return appName + "-" + runtime.GOOS + "-" + runtime.GOARCH + ext
}

func (u *Updater) download(ctx context.Context, cfg Config, release *releaseInfo) (string, string, error) {
	u.mu.Lock()
	u.status.State = "downloading"
	u.status.Progress = progressDownloadStart
	u.status.DownloadProgress = 0
	u.mu.Unlock()

	target := targetName()
	binaryAsset := findAsset(release.Assets, target)
	sumsAsset := findAsset(release.Assets, SHA256SUMSName)
	legacySumAsset := findAsset(release.Assets, target+".sha256")
	if binaryAsset == nil {
		return "", "", fmt.Errorf("no asset found for %s in release %s", target, release.TagName)
	}
	if sumsAsset == nil && legacySumAsset == nil {
		return "", "", fmt.Errorf("release %s is missing %s, refusing unverified update (no sha256 manifest)", release.TagName, SHA256SUMSName)
	}

	updateDir := filepath.Join(u.dataDir(), "updates")
	if err := os.MkdirAll(updateDir, 0o700); err != nil {
		return "", "", fmt.Errorf("create update dir: %w", err)
	}

	finalName := appName + "-" + sanitizePathPart(release.TagName)
	if runtime.GOOS == "windows" {
		finalName += ".exe"
	}
	tmpPath := filepath.Join(updateDir, finalName+".tmp")
	finalPath := filepath.Join(updateDir, finalName)

	dlCtx, cancelDownload := context.WithTimeout(ctx, downloadTimeout)
	defer cancelDownload()

	downloadURL := u.resolveDownloadURL(cfg, binaryAsset.BrowserDownloadURL)
	u.logger.Info("update download", "tag", release.TagName, "url", downloadURL)
	if err := u.downloadFile(dlCtx, downloadURL, tmpPath, binaryAsset.Size); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("download binary: %w", err)
	}

	u.mu.Lock()
	u.status.Progress = progressVerifyStart
	u.mu.Unlock()

	sums, err := u.fetchChecksumManifest(dlCtx, cfg, sumsAsset, legacySumAsset)
	if err != nil {
		_ = os.Remove(tmpPath)
		return "", "", err
	}
	expectedHash, err := sha256ForTarget(sums, target)
	if err != nil {
		_ = os.Remove(tmpPath)
		return "", "", err
	}
	if release.ExpectedHash != "" && !strings.EqualFold(expectedHash, release.ExpectedHash) {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("sha256 manifest mismatch with version.json: manifest=%s checksum=%s", release.ExpectedHash, expectedHash)
	}
	if err := verifyFileDigest(tmpPath, expectedHash); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", err
	}
	u.logger.Info("update: sha256 verified", "tag", release.TagName, "sha256", expectedHash)

	u.mu.Lock()
	u.status.Progress = progressVerifyDone
	u.mu.Unlock()

	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", err
	}

	u.logger.Info("update: downloaded", "tag", release.TagName, "path", finalPath)
	return finalPath, strings.ToLower(expectedHash), nil
}

// fetchChecksumManifest fetches the primary SHA256SUMS manifest and verifies
// its optional Ed25519 signature. When SHA256SUMS returns 404 (or is absent
// from a legacy release), it falls back to per-file <target>.sha256.
// TODO(ota-compat): remove the per-file .sha256 fallback once all legacy
// releases and mirrors serve SHA256SUMS.
func (u *Updater) fetchChecksumManifest(ctx context.Context, cfg Config, sumsAsset, legacySumAsset *assetInfo) ([]byte, error) {
	if sumsAsset != nil {
		url := u.resolveDownloadURL(cfg, sumsAsset.BrowserDownloadURL)
		body, status, err := u.httpGetBounded(ctx, url, maxSumsSize)
		if err != nil {
			return nil, fmt.Errorf("fetch %s: %w", SHA256SUMSName, err)
		}
		if status == http.StatusOK {
			sigURL := u.resolveDownloadURL(cfg, sumsAsset.BrowserDownloadURL+".sig")
			if err := u.verifyOptionalSignature(ctx, body, sigURL); err != nil {
				return nil, fmt.Errorf("verify %s: %w", SHA256SUMSName, err)
			}
			return body, nil
		}
		if status != http.StatusNotFound || legacySumAsset == nil {
			return nil, fmt.Errorf("fetch %s: %s returned status %d", SHA256SUMSName, SHA256SUMSName, status)
		}
		u.logger.Warn("update: SHA256SUMS not found (404), falling back to legacy per-file sha256", "asset", legacySumAsset.Name)
	}
	if legacySumAsset == nil {
		return nil, fmt.Errorf("missing %s checksum manifest", SHA256SUMSName)
	}
	url := u.resolveDownloadURL(cfg, legacySumAsset.BrowserDownloadURL)
	body, status, err := u.httpGetBounded(ctx, url, maxSumsSize)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", legacySumAsset.Name, err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: returned status %d", legacySumAsset.Name, status)
	}
	sigURL := u.resolveDownloadURL(cfg, legacySumAsset.BrowserDownloadURL+".sig")
	if err := u.verifyOptionalSignature(ctx, body, sigURL); err != nil {
		return nil, fmt.Errorf("verify %s: %w", legacySumAsset.Name, err)
	}
	return body, nil
}

// verifyOptionalSignature checks an Ed25519 .sig sidecar when a signing public
// key is configured. Missing signatures (HTTP 404) degrade to mandatory
// SHA-256 verification; transport errors, non-200/404 statuses, and invalid
// signatures are always hard-rejected.
func (u *Updater) verifyOptionalSignature(ctx context.Context, message []byte, sigURL string) error {
	pubHex := strings.TrimSpace(signingPublicKeyHex)
	if pubHex == "" {
		return nil
	}
	encoded, status, err := u.httpGetBounded(ctx, sigURL, maxSignatureSize)
	if err != nil {
		return fmt.Errorf("fetch signature: %w", err)
	}
	if status == http.StatusNotFound {
		u.logger.Info("update: signature unavailable; using SHA-256 verification", "url", sigURL)
		return nil
	}
	if status != http.StatusOK {
		return fmt.Errorf("fetch signature returned status %d", status)
	}
	return verifyEd25519Signature(pubHex, message, encoded)
}

func verifyEd25519Signature(pubHex string, message, encodedSignature []byte) error {
	publicKey, err := hex.DecodeString(pubHex)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid embedded update signing public key")
	}
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encodedSignature)))
	if err != nil {
		return fmt.Errorf("decode signature: %w", err)
	}
	if len(signature) != ed25519.SignatureSize || !ed25519.Verify(ed25519.PublicKey(publicKey), message, signature) {
		return fmt.Errorf("signature verification failed")
	}
	return nil
}

// sha256ForTarget picks the hash for target out of a sha256sum-format
// manifest. Names are matched by exact bare-filename equality: prefix matching
// would let firegateway-linux-arm pick up firegateway-linux-arm64.
func sha256ForTarget(sums []byte, target string) (string, error) {
	var matched string
	count := 0
	for _, rawLine := range strings.Split(string(sums), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		digest := fields[0]
		name := strings.TrimPrefix(fields[1], "*") // binary-mode marker
		if strings.ContainsAny(name, `/\`) {
			continue
		}
		if name == target {
			if !isValidSHA256Hex(digest) {
				return "", fmt.Errorf("invalid sha256 digest for %s in %s", target, SHA256SUMSName)
			}
			matched = strings.ToLower(digest)
			count++
		}
	}
	if count == 0 {
		return "", fmt.Errorf("no sha256 entry for %s in %s", target, SHA256SUMSName)
	}
	if count > 1 {
		return "", fmt.Errorf("duplicate sha256 entries for %s in %s", target, SHA256SUMSName)
	}
	return matched, nil
}

func isValidSHA256Hex(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// resolveDownloadURL maps a GitHub browser_download_url onto the proxy
// mirror when the proxy source is selected; in direct mode the URL is used
// as-is.
func (u *Updater) resolveDownloadURL(cfg Config, browserURL string) string {
	if cfg.Source != SourceProxy || cfg.ProxyBaseURL == "" {
		return browserURL
	}
	const ghPrefix = "https://github.com/"
	if !strings.HasPrefix(browserURL, ghPrefix) {
		return browserURL
	}
	path := strings.TrimPrefix(browserURL, ghPrefix)
	const relSegment = "/releases/download/"
	idx := strings.Index(path, relSegment)
	if idx < 0 {
		return browserURL
	}
	ownerRepo := path[:idx]
	tagAndAsset := path[idx+len(relSegment):]
	return cfg.ProxyBaseURL + "/download/" + ownerRepo + "/" + tagAndAsset
}

func (u *Updater) downloadFile(ctx context.Context, url, destPath string, expectedSize int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "firegateway-updater/1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned status %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBinarySize {
		return fmt.Errorf("binary exceeds maximum allowed size (%d bytes)", maxBinarySize)
	}

	f, err := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	defer f.Close()

	totalSize := resp.ContentLength
	if totalSize <= 0 && expectedSize > 0 {
		totalSize = expectedSize
	}

	var written int64
	var lastProgress float64
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxBinarySize {
				return fmt.Errorf("binary exceeds maximum allowed size (%d bytes)", maxBinarySize)
			}
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				return wErr
			}
			if totalSize > 0 {
				progress := float64(written) / float64(totalSize) * 100
				if progress-lastProgress >= 1 || progress >= 100 {
					u.mu.Lock()
					u.status.DownloadProgress = clampProgress(progress)
					u.status.Progress = overallDownloadProgress(progress)
					u.mu.Unlock()
					lastProgress = progress
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return readErr
		}
	}

	if err := f.Sync(); err != nil {
		return err
	}
	u.mu.Lock()
	u.status.DownloadProgress = progressComplete
	u.status.Progress = overallDownloadProgress(progressComplete)
	u.mu.Unlock()
	return f.Close()
}

// httpGetBounded fetches url and enforces a strict upper byte bound.
// Network errors and oversized responses return an error; HTTP statuses are
// returned to callers so 404 can be handled explicitly.
func (u *Updater) httpGetBounded(ctx context.Context, rawURL string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "firegateway-updater/1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(body)) > limit {
		return nil, resp.StatusCode, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, resp.StatusCode, nil
}

func (u *Updater) fetchAsset(ctx context.Context, cfg Config, asset *assetInfo, limit int64) ([]byte, error) {
	body, status, err := u.httpGetBounded(ctx, u.resolveDownloadURL(cfg, asset.BrowserDownloadURL), limit)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%s returned status %d", asset.Name, status)
	}
	return body, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyFileDigest(path, expectedHash string) error {
	actualHash, err := fileSHA256(path)
	if err != nil {
		return fmt.Errorf("compute sha256: %w", err)
	}
	if !strings.EqualFold(actualHash, expectedHash) {
		return fmt.Errorf("sha256 mismatch: expected %s, got %s", expectedHash, actualHash)
	}
	return nil
}

func copyFileContents(src string, dst *os.File) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	_, err = io.Copy(dst, in)
	return err
}

func (u *Updater) applyUpdate(newBinaryPath, tag, expectedHash string) error {
	u.mu.Lock()
	u.status.State = "applying"
	u.status.Progress = progressApplying
	u.mu.Unlock()

	return u.applyUpdatePlatform(newBinaryPath, tag, expectedHash)
}

// Restart re-executes the current binary in place with the same arguments
// and environment: on Unix via exec(2) (the PID is kept), on Windows by
// starting a new process and exiting. beforeExec, if non-nil, runs first
// (close listeners, flush state); an error from it aborts the restart. On
// success Restart does not return.
func Restart(beforeExec func() error) error {
	execPath, err := executablePath()
	if err != nil {
		return err
	}
	if beforeExec != nil {
		if err := beforeExec(); err != nil {
			return fmt.Errorf("prepare restart: %w", err)
		}
	}
	return replaceProcess(execPath, os.Args, os.Environ())
}

func executablePath() (string, error) {
	execPath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	execPath, err = filepath.EvalSymlinks(execPath)
	if err != nil {
		return "", fmt.Errorf("resolve symlinks: %w", err)
	}
	return execPath, nil
}

func normalizeConfig(cfg Config) Config {
	cfg.Channel = strings.ToLower(strings.TrimSpace(cfg.Channel))
	if cfg.Channel == "" {
		cfg.Channel = defaultChannel
	}
	if cfg.Channel != "stable" {
		cfg.Channel = "dev"
	}
	if cfg.CheckInterval <= 0 {
		cfg.CheckInterval = defaultCheckInterval
	}
	cfg.Source = strings.ToLower(strings.TrimSpace(cfg.Source))
	if cfg.Source != SourceProxy {
		cfg.Source = SourceGitHub
	}
	// Preserve any user-configured proxyBaseUrl verbatim (trimmed), without
	// injecting a hardcoded private mirror domain when empty.
	cfg.ProxyBaseURL = strings.TrimRight(strings.TrimSpace(cfg.ProxyBaseURL), "/")
	cfg.Repo = strings.Trim(strings.TrimSpace(cfg.Repo), "/")
	if cfg.Repo == "" {
		cfg.Repo = defaultRepo
	}
	return cfg
}

func splitRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("invalid update repository %q", repo)
	}
	if err := validatePathSegment(owner); err != nil {
		return "", "", fmt.Errorf("invalid repository owner %q: %w", owner, err)
	}
	if err := validatePathSegment(name); err != nil {
		return "", "", fmt.Errorf("invalid repository name %q: %w", name, err)
	}
	return owner, name, nil
}

func validatePathSegment(value string) error {
	if value == "" || value == "." || value == ".." || strings.ContainsAny(value, `/\`) {
		return fmt.Errorf("unsafe path segment")
	}
	return nil
}

func sanitizePathPart(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "update"
	}
	return b.String()
}
