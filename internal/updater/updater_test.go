package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lieyanc/FireGateway/internal/version"
)

// TestCheckOnlyAcrossSourcesAndChannels covers release selection over both
// download sources (proxy mirror, GitHub direct) and both channels
// (stable, dev), including the dev-channel same-commit skip.
func TestCheckOnlyAcrossSourcesAndChannels(t *testing.T) {
	dummyAssets := map[string]string{targetName(): strings.Repeat("a", 64)}
	cases := []struct {
		name         string
		cfg          Config
		localVersion string
		localCommit  string
		remote       releaseVersionInfo
		direct       bool // serve the GitHub-direct layout
		wantUpdate   bool
		wantLatest   string
	}{
		{
			name:         "proxy stable selects newest stable release",
			cfg:          Config{Channel: "stable", Source: "proxy", Repo: "owner/repo"},
			localVersion: "v1.0.0",
			remote:       releaseVersionInfo{Version: "v1.4.0", Tag: "v1.4.0", Assets: dummyAssets},
			wantUpdate:   true,
			wantLatest:   "v1.4.0",
		},
		{
			name:         "proxy stable skips older release",
			cfg:          Config{Channel: "stable", Source: "proxy", Repo: "owner/repo"},
			localVersion: "v1.5.0",
			remote:       releaseVersionInfo{Version: "v1.4.0", Tag: "v1.4.0", Assets: dummyAssets},
			wantUpdate:   false,
			wantLatest:   "v1.4.0",
		},
		{
			name:         "proxy dev selects newest prerelease",
			cfg:          Config{Channel: "dev", Source: "proxy", Repo: "owner/repo"},
			localVersion: "dev-0007-20260401-aaaaaaa",
			localCommit:  "aaaaaaa",
			remote:       releaseVersionInfo{Version: "dev-0042-20260425-bbbbbbb", Commit: "bbbbbbb", BuildTime: "2026-04-25T00:00:00Z", Tag: "dev", Assets: dummyAssets},
			wantUpdate:   true,
			wantLatest:   "dev-0042-20260425-bbbbbbb",
		},
		{
			name:         "proxy dev skips release for same commit",
			cfg:          Config{Channel: "dev", Source: "proxy", Repo: "owner/repo"},
			localVersion: "dev-0042-20260425-bbbbbbb",
			localCommit:  "bbbbbbb",
			remote:       releaseVersionInfo{Version: "dev-0042-20260425-bbbbbbb", Commit: "bbbbbbb", BuildTime: "2026-04-25T00:00:00Z", Tag: "dev", Assets: dummyAssets},
			wantUpdate:   false,
			wantLatest:   "dev-0042-20260425-bbbbbbb",
		},
		{
			name:         "github direct dev reads pinned dev metadata",
			cfg:          Config{Channel: "dev", Repo: "owner/repo"},
			localVersion: "dev-0007-20260401-aaaaaaa",
			localCommit:  "aaaaaaa",
			remote:       releaseVersionInfo{Version: "dev-0042-20260425-bbbbbbb", Commit: "bbbbbbb", BuildTime: "2026-04-25T00:00:00Z", Tag: "dev", Assets: dummyAssets},
			direct:       true,
			wantUpdate:   true,
			wantLatest:   "dev-0042-20260425-bbbbbbb",
		},
		{
			name:         "github direct dev skips same commit",
			cfg:          Config{Channel: "dev", Repo: "owner/repo"},
			localVersion: "dev-0042-20260425-bbbbbbb",
			localCommit:  "bbbbbbb",
			remote:       releaseVersionInfo{Version: "dev-0042-20260425-bbbbbbb", Commit: "bbbbbbb", BuildTime: "2026-04-25T00:00:00Z", Tag: "dev", Assets: dummyAssets},
			direct:       true,
			wantUpdate:   false,
			wantLatest:   "dev-0042-20260425-bbbbbbb",
		},
		{
			name:         "github direct stable reads latest metadata",
			cfg:          Config{Channel: "stable", Repo: "owner/repo"},
			localVersion: "v1.0.0",
			remote:       releaseVersionInfo{Version: "v1.4.0", Commit: "bbbbbbb", BuildTime: "2026-04-25T00:00:00Z", Tag: "v1.4.0", Assets: dummyAssets},
			direct:       true,
			wantUpdate:   true,
			wantLatest:   "v1.4.0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestVersion(t, tc.localVersion, tc.localCommit)
			cfg := tc.cfg
			if tc.direct {
				metadata, err := json.Marshal(tc.remote)
				if err != nil {
					t.Fatal(err)
				}
				wantPath := "/owner/repo/releases/latest/download/version.json"
				if tc.cfg.Channel == "dev" {
					wantPath = "/owner/repo/releases/download/dev/version.json"
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case wantPath:
						_, _ = w.Write(metadata)
					default:
						t.Errorf("unexpected path: %s", r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				setTestGitHubBaseURL(t, server.URL)
			} else {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/releases/owner/repo/latest":
						_ = json.NewEncoder(w).Encode(releaseInfo{
							TagName: tc.remote.Tag,
							Assets: []assetInfo{{
								Name:               "version.json",
								BrowserDownloadURL: "https://github.com/owner/repo/releases/download/" + tc.remote.Tag + "/version.json",
							}},
						})
					case "/api/releases/owner/repo/dev":
						_ = json.NewEncoder(w).Encode(releaseInfo{
							TagName:         "dev",
							TargetCommitish: tc.remote.Commit,
							Prerelease:      true,
							Assets: []assetInfo{{
								Name:               "version.json",
								BrowserDownloadURL: "https://github.com/owner/repo/releases/download/dev/version.json",
							}},
						})
					case "/download/owner/repo/" + tc.remote.Tag + "/version.json":
						_ = json.NewEncoder(w).Encode(tc.remote)
					default:
						t.Errorf("unexpected path: %s", r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				cfg.ProxyBaseURL = server.URL
			}

			result, err := testUpdater(cfg, "").CheckOnly(context.Background())
			if err != nil {
				t.Fatalf("CheckOnly returned error: %v", err)
			}
			if result.HasUpdate != tc.wantUpdate || result.LatestVersion != tc.wantLatest {
				t.Fatalf("CheckOnly = %+v, want update=%v latest=%q", result, tc.wantUpdate, tc.wantLatest)
			}
		})
	}
}

func TestCheckOnlyGitHubDirectNoRelease(t *testing.T) {
	setTestVersion(t, "v1.0.0", "")
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	setTestGitHubBaseURL(t, server.URL)

	result, err := testUpdater(Config{Channel: "stable", Repo: "owner/repo"}, "").CheckOnly(context.Background())
	if err != nil {
		t.Fatalf("CheckOnly returned error: %v", err)
	}
	if result.HasUpdate || result.LatestVersion != "" {
		t.Fatalf("expected no update, got %+v", result)
	}
}

// proxyRelease serves a proxy-mode release whose assets are the given names;
// files maps asset name to body. Any path outside that set fails the test,
// which also catches unexpected requests for optional .sig or obsolete files.
func proxyRelease(t *testing.T, channel, tag string, commit string, files map[string][]byte) *httptest.Server {
	t.Helper()
	apiTag := "latest"
	if channel == "dev" {
		apiTag = "dev"
	}
	assets := make([]assetInfo, 0, len(files))
	for name, body := range files {
		assets = append(assets, assetInfo{
			Name:               name,
			BrowserDownloadURL: "https://github.com/owner/repo/releases/download/" + tag + "/" + name,
			Size:               int64(len(body)),
		})
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/releases/owner/repo/"+apiTag {
			_ = json.NewEncoder(w).Encode(releaseInfo{
				TagName:         tag,
				TargetCommitish: commit,
				Prerelease:      channel == "dev",
				Assets:          assets,
			})
			return
		}
		if name, ok := strings.CutPrefix(r.URL.Path, "/download/owner/repo/"+tag+"/"); ok {
			if body, found := files[name]; found {
				_, _ = w.Write(body)
				return
			}
		}
		t.Errorf("unexpected path: %s", r.URL.Path)
		http.NotFound(w, r)
	}))
}

func sha256SumsBody(entries map[string]string) []byte {
	var b strings.Builder
	for name, sum := range entries {
		fmt.Fprintf(&b, "%s  %s\n", sum, name)
	}
	return []byte(b.String())
}

func hexSum(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func TestPerformUpdateDownloadsAndVerifiesPrerelease(t *testing.T) {
	setTestVersion(t, "dev-0007-20260401-aaaaaaa", "aaaaaaa")

	target := targetName()
	binary := []byte("new binary")
	remoteVersion := "dev-0042-20260425-bbbbbbb"
	versionJSON, _ := json.Marshal(releaseVersionInfo{
		Version: remoteVersion, Commit: "bbbbbbb", BuildTime: "2026-04-25T00:00:00Z", Tag: "dev",
		Assets: map[string]string{target: hexSum(binary)},
	})
	// Multi-platform manifest with look-alike names around the real target,
	// so the test exercises line selection rather than a one-line file.
	sums := sha256SumsBody(map[string]string{
		"firegateway-windows-amd64.exe": hexSum([]byte("windows")),
		"firegateway-darwin-arm64":      hexSum([]byte("darwin")),
		target + "64":                   hexSum([]byte("longer name")),
		target + ".exe.bak":             hexSum([]byte("suffix")),
		target:                          hexSum(binary),
	})

	server := proxyRelease(t, "dev", "dev", "bbbbbbb", map[string][]byte{
		target:         binary,
		SHA256SUMSName: sums,
		"version.json": versionJSON,
	})
	defer server.Close()

	dataDir := t.TempDir()
	u := testUpdater(Config{Channel: "dev", Source: "proxy", Repo: "owner/repo", ProxyBaseURL: server.URL}, dataDir)
	u.performUpdate(context.Background())

	status := u.Status()
	if status.State != "ready" {
		t.Fatalf("expected update to be ready, got %q: %s", status.State, status.Error)
	}
	if status.LatestVersion != remoteVersion || u.pendingTag != "dev" {
		t.Fatalf("expected latest %q pending tag dev, got status=%q pending=%q", remoteVersion, status.LatestVersion, u.pendingTag)
	}
	if status.Progress != progressVerifyDone {
		t.Fatalf("expected overall progress %d, got %.0f", progressVerifyDone, status.Progress)
	}
	if want := filepath.Join(dataDir, "updates", "firegateway-dev"); !strings.HasPrefix(u.pendingBinaryPath, want) {
		t.Fatalf("pending path = %q, want prefix %q", u.pendingBinaryPath, want)
	}
	got, err := os.ReadFile(u.pendingBinaryPath)
	if err != nil {
		t.Fatalf("read pending binary: %v", err)
	}
	if string(got) != string(binary) {
		t.Fatalf("pending binary content mismatch")
	}

	// A second run must not re-download while an update is pending.
	u.performUpdate(context.Background())
	if u.Status().State != "ready" {
		t.Fatalf("expected state to stay ready")
	}

	pendingPath := u.pendingBinaryPath
	u.DismissPending()
	if u.Status().State != "idle" {
		t.Fatalf("expected idle after dismiss, got %q", u.Status().State)
	}
	if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
		t.Fatalf("expected pending binary to be removed on dismiss, stat err = %v", err)
	}
}

// TestPerformUpdateGitHubDirectStable walks the direct-source stable path end
// to end: version.json from the latest redirect, binary and SHA256SUMS from
// the pinned tag, then auto-apply, which is stopped by BeforeExec.
func TestPerformUpdateGitHubDirectStable(t *testing.T) {
	setTestVersion(t, "v1.0.0", "")

	target := targetName()
	binary := []byte("stable binary")
	metadata, _ := json.Marshal(releaseVersionInfo{
		Version: "v1.4.0", Commit: "bbbbbbb", Tag: "v1.4.0",
		Assets: map[string]string{target: hexSum(binary)},
	})
	sums := sha256SumsBody(map[string]string{target: hexSum(binary), "firegateway-linux-riscv64": hexSum([]byte("x"))})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/owner/repo/releases/latest/download/version.json":
			_, _ = w.Write(metadata)
		case "/owner/repo/releases/download/v1.4.0/" + target:
			_, _ = w.Write(binary)
		case "/owner/repo/releases/download/v1.4.0/" + SHA256SUMSName:
			_, _ = w.Write(sums)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	setTestGitHubBaseURL(t, server.URL)

	var gotTag string
	var execErr error
	u := testUpdater(Config{Channel: "stable", Repo: "owner/repo"}, t.TempDir())
	u.hooks.BeforeExec = func(tag string) error {
		gotTag = tag
		return fmt.Errorf("test stops before exec")
	}
	u.hooks.OnExecFailure = func(err error) { execErr = err }

	u.performUpdate(context.Background())

	status := u.Status()
	if gotTag != "v1.4.0" {
		t.Fatalf("BeforeExec tag = %q, want v1.4.0 (status %+v)", gotTag, status)
	}
	if status.State != "failed" || !strings.Contains(status.Error, "prepare restart") {
		t.Fatalf("expected apply to stop at BeforeExec, got %+v", status)
	}
	if execErr == nil {
		t.Fatalf("expected OnExecFailure to be called")
	}
}

func TestPerformUpdateRejectsUnverifiableReleases(t *testing.T) {
	target := targetName()
	binary := []byte("new binary")
	wrongHash := hexSum([]byte("something else"))
	validManifest, _ := json.Marshal(releaseVersionInfo{
		Version: "v1.4.0",
		Commit:  strings.Repeat("b", 40),
		Tag:     "v1.4.0",
		Assets:  map[string]string{target: hexSum(binary)},
	})
	wrongHashManifest, _ := json.Marshal(releaseVersionInfo{
		Version: "v1.4.0",
		Commit:  strings.Repeat("b", 40),
		Tag:     "v1.4.0",
		Assets:  map[string]string{target: wrongHash},
	})

	cases := []struct {
		name      string
		files     map[string][]byte
		wantError string
	}{
		{
			name:      "missing version.json",
			files:     map[string][]byte{target: binary, SHA256SUMSName: sha256SumsBody(map[string]string{target: hexSum(binary)})},
			wantError: "version.json",
		},
		{
			name:      "missing SHA256SUMS",
			files:     map[string][]byte{target: binary, "version.json": validManifest},
			wantError: "sha256",
		},
		{
			name: "SHA256SUMS without platform entry",
			files: map[string][]byte{
				target:         binary,
				"version.json": validManifest,
				SHA256SUMSName: sha256SumsBody(map[string]string{
					"firegateway-other-os": hexSum(binary),
					target + "64":          hexSum(binary),
				}),
			},
			wantError: "no sha256 entry",
		},
		{
			name: "hash mismatch",
			files: map[string][]byte{
				target:         binary,
				"version.json": wrongHashManifest,
				SHA256SUMSName: sha256SumsBody(map[string]string{target: wrongHash}),
			},
			wantError: "sha256 mismatch",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestVersion(t, "v1.0.0", "")
			server := proxyRelease(t, "stable", "v1.4.0", "", tc.files)
			defer server.Close()

			dataDir := t.TempDir()
			u := testUpdater(Config{Channel: "stable", Source: "proxy", Repo: "owner/repo", ProxyBaseURL: server.URL}, dataDir)
			u.hooks.BeforeExec = func(string) error {
				t.Fatalf("unverified update must never reach apply")
				return nil
			}
			u.performUpdate(context.Background())

			status := u.Status()
			if status.State != "failed" {
				t.Fatalf("expected failed, got %q", status.State)
			}
			if !strings.Contains(status.Error, tc.wantError) {
				t.Fatalf("expected error containing %q, got %q", tc.wantError, status.Error)
			}
			entries, _ := os.ReadDir(filepath.Join(dataDir, "updates"))
			if len(entries) != 0 {
				t.Fatalf("expected updates dir to be empty after rejection, found %d entries", len(entries))
			}
		})
	}
}

// TestSHA256ForTargetExactMatch is the prefix-confusion regression: arm must
// not pick up the arm64 line and vice versa.
func TestSHA256ForTargetExactMatch(t *testing.T) {
	sums := []byte(strings.Join([]string{
		"",
		"# comment line",
		"1111111111111111111111111111111111111111111111111111111111111111  firegateway-linux-arm64",
		"2222222222222222222222222222222222222222222222222222222222222222  firegateway-linux-arm",
		"3333333333333333333333333333333333333333333333333333333333333333 *firegateway-windows-amd64.exe",
		"",
	}, "\n"))

	cases := map[string]string{
		"firegateway-linux-arm64":       strings.Repeat("1", 64),
		"firegateway-linux-arm":         strings.Repeat("2", 64),
		"firegateway-windows-amd64.exe": strings.Repeat("3", 64),
	}
	for target, want := range cases {
		got, err := sha256ForTarget(sums, target)
		if err != nil || got != want {
			t.Fatalf("sha256ForTarget(%q) = %q, %v; want %q", target, got, err, want)
		}
	}
	for _, target := range []string{"firegateway-linux-ar", "firegateway-linux", "firegateway-windows-amd64", "firegateway-linux-arm64.exe"} {
		if got, err := sha256ForTarget(sums, target); err == nil {
			t.Fatalf("sha256ForTarget(%q) = %q, want no entry", target, got)
		}
	}
}

func TestApplyPendingMovesToWaitingBeforeAsyncRestart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	u := testUpdater(Config{}, "")
	u.bgCtx = ctx
	u.hooks.IsBusy = func() bool { return true }
	u.hooks.BeforeExec = func(tag string) error {
		return context.Canceled
	}
	u.status.State = "ready"
	u.pendingBinaryPath = filepath.Join(t.TempDir(), "firegateway-new")
	u.pendingTag = "v1.2.0"

	if err := u.ApplyPending(context.Background(), false); err != nil {
		t.Fatalf("ApplyPending returned error: %v", err)
	}

	status := u.Status()
	if status.State != "waiting" {
		t.Fatalf("expected state waiting immediately, got %q", status.State)
	}
	if status.Progress != progressVerifyDone {
		t.Fatalf("expected verified progress %d, got %.0f", progressVerifyDone, status.Progress)
	}
	u.mu.RLock()
	consumed := u.pendingBinaryPath == "" && u.pendingTag == ""
	u.mu.RUnlock()
	if !consumed {
		t.Fatalf("expected pending update to be consumed")
	}

	err := u.ApplyPending(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "no pending update") {
		t.Fatalf("expected duplicate apply to be rejected, got %v", err)
	}

	cancel()
	if s := waitForUpdateState(t, u, "failed"); !strings.Contains(s.Error, "canceled") {
		t.Fatalf("expected apply to stop on cancellation, got %+v", s)
	}
}

func TestApplyPendingWithoutPendingUpdate(t *testing.T) {
	u := testUpdater(Config{}, "")
	for _, force := range []bool{false, true} {
		if err := u.ApplyPending(context.Background(), force); err == nil || !strings.Contains(err.Error(), "no pending update") {
			t.Fatalf("expected no pending update error (force=%v), got %v", force, err)
		}
	}
}

func TestWaitForIdleStopsWhenApplicationContextIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	u := testUpdater(Config{}, "")
	u.hooks.IsBusy = func() bool { return true }

	if err := u.waitForIdle(ctx, nil); err != context.Canceled {
		t.Fatalf("waitForIdle error = %v, want context.Canceled", err)
	}
}

func waitForUpdateState(t *testing.T, u *Updater, state string) Status {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if status := u.Status(); status.State == state {
			return status
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s: %+v", state, u.Status())
	return Status{}
}

func TestForceApplySkipsOrInterruptsIdleWait(t *testing.T) {
	for _, forceImmediately := range []bool{false, true} {
		t.Run(fmt.Sprintf("forceImmediately=%v", forceImmediately), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			u := testUpdater(Config{}, t.TempDir())
			u.bgCtx = ctx
			u.status.State = "ready"
			pendingFile := filepath.Join(t.TempDir(), "new-binary")
			pendingData := []byte("verified-force-binary")
			if err := os.WriteFile(pendingFile, pendingData, 0o700); err != nil {
				t.Fatal(err)
			}
			u.pendingBinaryPath = pendingFile
			u.pendingTag = "dev"
			u.pendingHash = hexSum(pendingData)
			busyChecked := make(chan struct{}, 1)
			u.hooks.IsBusy = func() bool {
				select {
				case busyChecked <- struct{}{}:
				default:
				}
				return true
			}
			var restarts atomic.Int32
			u.hooks.BeforeExec = func(tag string) error {
				restarts.Add(1)
				if tag != "dev" {
					t.Errorf("restart tag = %q, want dev", tag)
				}
				return fmt.Errorf("test stops before exec")
			}
			requestCtx, cancelRequest := context.WithCancel(context.Background())
			cancelRequest() // HTTP request cancellation must not cancel the update.
			if err := u.ApplyPending(requestCtx, forceImmediately); err != nil {
				t.Fatal(err)
			}
			if !forceImmediately {
				select {
				case <-busyChecked:
				case <-time.After(3 * time.Second):
					t.Fatal("update never checked active connections")
				}
				if u.Status().State != "waiting" || restarts.Load() != 0 {
					t.Fatal("normal apply did not wait for active connections")
				}
				// A background tick must not overwrite the current wait/signal.
				u.performUpdate(ctx)
				var requests sync.WaitGroup
				for range 16 {
					requests.Add(1)
					go func() {
						defer requests.Done()
						if err := u.ApplyPending(requestCtx, true); err != nil && !strings.Contains(err.Error(), "no pending update") {
							t.Errorf("force apply: %v", err)
						}
					}()
				}
				requests.Wait()
			}
			status := waitForUpdateState(t, u, "failed")
			if !strings.Contains(status.Error, "prepare restart") || restarts.Load() != 1 {
				t.Fatalf("expected exactly one restart, got %d: %+v", restarts.Load(), status)
			}
			if forceImmediately && len(busyChecked) != 0 {
				t.Fatal("forced apply should skip the busy check")
			}
		})
	}
}

func TestForcedApplyStillHonorsApplicationCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	u := testUpdater(Config{}, t.TempDir())
	u.bgCtx = ctx
	u.status.State = "ready"
	u.pendingBinaryPath = "unused"
	u.hooks.BeforeExec = func(string) error {
		t.Error("canceled update reached restart")
		return fmt.Errorf("test stops before exec")
	}
	if err := u.ApplyPending(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if status := waitForUpdateState(t, u, "failed"); !strings.Contains(status.Error, "canceled") {
		t.Fatalf("expected canceled update, got %+v", status)
	}
}

func TestStartBackgroundStoresContextWhenDisabled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u := testUpdater(Config{Enabled: false}, "")
	u.StartBackground(ctx)
	if u.bgContext() != ctx {
		t.Fatalf("expected background context to be stored even when disabled")
	}
}

func TestNormalizeConfigDefaults(t *testing.T) {
	got := normalizeConfig(Config{Channel: " DEV ", Source: "Proxy", ProxyBaseURL: "https://mirror.example/ "})
	if got.Channel != "dev" || got.Source != SourceProxy || got.ProxyBaseURL != "https://mirror.example" {
		t.Fatalf("unexpected normalization: %+v", got)
	}
	got = normalizeConfig(Config{})
	want := Config{Channel: "stable", CheckInterval: 3600, Source: SourceGitHub, ProxyBaseURL: "", Repo: "lieyanc/FireGateway"}
	if got != want {
		t.Fatalf("normalizeConfig(Config{}) = %+v, want %+v", got, want)
	}
	if got := normalizeConfig(Config{Channel: "nightly"}).Channel; got != "dev" {
		t.Fatalf("unknown channel normalized to %q, want dev", got)
	}
	if _, err := testUpdater(Config{Source: SourceProxy, ProxyBaseURL: "", Repo: "owner/repo"}, "").CheckOnly(context.Background()); err == nil {
		t.Fatal("expected error when source=proxy with empty proxyBaseUrl")
	}
}

func TestOptionalEd25519Signatures(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	target := targetName()
	binary := []byte("signed release binary")
	sums := sha256SumsBody(map[string]string{target: hexSum(binary)})
	metadata, _ := json.Marshal(releaseVersionInfo{
		Version:      "v1.5.0",
		Commit:       strings.Repeat("a", 40),
		Tag:          "v1.5.0",
		Assets:       map[string]string{target: hexSum(binary)},
		ReleaseNotes: "## Release v1.5.0\n\n- feat: signed",
	})
	signBytes := func(data []byte) []byte {
		return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, data)) + "\n")
	}

	cases := []struct {
		name      string
		verSig    []byte
		verStatus int
		sumSig    []byte
		sumStatus int
		wantErr   string
	}{
		{
			name:      "valid signatures pass",
			verSig:    signBytes(metadata),
			verStatus: http.StatusOK,
			sumSig:    signBytes(sums),
			sumStatus: http.StatusOK,
		},
		{
			name:      "missing signatures (404) degrade to mandatory SHA-256",
			verStatus: http.StatusNotFound,
			sumStatus: http.StatusNotFound,
		},
		{
			name:      "bad version.json.sig hard rejected",
			verSig:    []byte(base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))),
			verStatus: http.StatusOK,
			sumStatus: http.StatusNotFound,
			wantErr:   "signature verification failed",
		},
		{
			name:      "bad SHA256SUMS.sig hard rejected",
			verSig:    signBytes(metadata),
			verStatus: http.StatusOK,
			sumSig:    []byte(base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))),
			sumStatus: http.StatusOK,
			wantErr:   "signature verification failed",
		},
		{
			name:      "500 on version.json.sig hard rejected",
			verStatus: http.StatusInternalServerError,
			sumStatus: http.StatusNotFound,
			wantErr:   "status 500",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setTestVersion(t, "v1.0.0", "")
			setTestSigningPublicKey(t, pubHex)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/owner/repo/releases/latest/download/version.json":
					_, _ = w.Write(metadata)
				case "/owner/repo/releases/download/v1.5.0/version.json.sig":
					w.WriteHeader(tc.verStatus)
					_, _ = w.Write(tc.verSig)
				case "/owner/repo/releases/download/v1.5.0/" + target:
					_, _ = w.Write(binary)
				case "/owner/repo/releases/download/v1.5.0/" + SHA256SUMSName:
					_, _ = w.Write(sums)
				case "/owner/repo/releases/download/v1.5.0/" + SHA256SUMSName + ".sig":
					w.WriteHeader(tc.sumStatus)
					_, _ = w.Write(tc.sumSig)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			setTestGitHubBaseURL(t, server.URL)

			var reachedBeforeExec bool
			u := testUpdater(Config{Channel: "stable", Repo: "owner/repo"}, t.TempDir())
			u.hooks.BeforeExec = func(string) error {
				reachedBeforeExec = true
				return fmt.Errorf("test stops before exec")
			}
			u.performUpdate(context.Background())

			status := u.Status()
			if tc.wantErr != "" {
				if reachedBeforeExec {
					t.Fatal("invalid signature reached BeforeExec")
				}
				if status.State != "failed" || !strings.Contains(status.Error, tc.wantErr) {
					t.Fatalf("status = %+v, want error containing %q", status, tc.wantErr)
				}
				return
			}
			if !reachedBeforeExec {
				t.Fatalf("expected verified update to reach BeforeExec, got %+v", status)
			}
			if status.ReleaseNotes != "## Release v1.5.0\n\n- feat: signed" {
				t.Fatalf("release notes = %q", status.ReleaseNotes)
			}
		})
	}
}

func TestAntiTOCTOURejectsTamperedPendingBinaryBeforeExec(t *testing.T) {
	dir := t.TempDir()
	pending := filepath.Join(dir, "firegateway-new")
	original := []byte("original verified binary")
	if err := os.WriteFile(pending, original, 0o700); err != nil {
		t.Fatal(err)
	}
	expectedHash := hexSum(original)

	// Simulate post-download tampering before apply.
	if err := os.WriteFile(pending, []byte("tampered binary"), 0o700); err != nil {
		t.Fatal(err)
	}

	var beforeExecCalled bool
	u := testUpdater(Config{}, dir)
	u.hooks.BeforeExec = func(string) error {
		beforeExecCalled = true
		return nil
	}

	err := u.applyUpdate(pending, "v1.5.0", expectedHash)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
	if beforeExecCalled {
		t.Fatal("BeforeExec must not run when staged binary fails TOCTOU check")
	}
}

func TestSHA256SUMS404RejectedWithoutPerFileFallback(t *testing.T) {
	setTestVersion(t, "v1.0.0", "")
	target := targetName()
	binary := []byte("new binary")
	metadata, _ := json.Marshal(releaseVersionInfo{
		Version: "v1.4.0",
		Commit:  strings.Repeat("b", 40),
		Tag:     "v1.4.0",
		Assets:  map[string]string{target: hexSum(binary)},
	})

	var requestedPerFile atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/owner/repo/releases/latest/download/version.json":
			_, _ = w.Write(metadata)
		case "/owner/repo/releases/download/v1.4.0/" + target:
			_, _ = w.Write(binary)
		case "/owner/repo/releases/download/v1.4.0/" + SHA256SUMSName:
			http.NotFound(w, r)
		default:
			if strings.HasSuffix(r.URL.Path, ".sha256") {
				requestedPerFile.Store(true)
			}
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	setTestGitHubBaseURL(t, server.URL)

	u := testUpdater(Config{Channel: "stable", Repo: "owner/repo"}, t.TempDir())
	u.hooks.BeforeExec = func(string) error {
		t.Fatal("missing SHA256SUMS must never reach BeforeExec")
		return nil
	}
	u.performUpdate(context.Background())
	if requestedPerFile.Load() {
		t.Fatal("updater must not fall back to per-file checksum endpoints")
	}
	if s := u.Status(); s.State != "failed" || !strings.Contains(s.Error, SHA256SUMSName) {
		t.Fatalf("expected SHA256SUMS 404 failure, got %+v", s)
	}
}

func TestManifestMissingAssetsRejected(t *testing.T) {
	setTestVersion(t, "v1.0.0", "")
	metadata, _ := json.Marshal(releaseVersionInfo{
		Version: "v1.4.0",
		Commit:  strings.Repeat("b", 40),
		Tag:     "v1.4.0",
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/owner/repo/releases/latest/download/version.json" {
			_, _ = w.Write(metadata)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	setTestGitHubBaseURL(t, server.URL)

	_, err := testUpdater(Config{Channel: "stable", Repo: "owner/repo"}, t.TempDir()).CheckOnly(context.Background())
	if err == nil || !strings.Contains(err.Error(), "assets") {
		t.Fatalf("expected missing assets map error, got %v", err)
	}
}

func TestManifestAssetsMismatchRejected(t *testing.T) {
	setTestVersion(t, "v1.0.0", "")
	target := targetName()
	binary := []byte("real binary")
	metadata, _ := json.Marshal(releaseVersionInfo{
		Version: "v1.4.0",
		Commit:  strings.Repeat("b", 40),
		Tag:     "v1.4.0",
		Assets:  map[string]string{target: hexSum([]byte("different binary"))},
	})
	sums := sha256SumsBody(map[string]string{target: hexSum(binary)})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/owner/repo/releases/latest/download/version.json":
			_, _ = w.Write(metadata)
		case "/owner/repo/releases/download/v1.4.0/" + target:
			_, _ = w.Write(binary)
		case "/owner/repo/releases/download/v1.4.0/" + SHA256SUMSName:
			_, _ = w.Write(sums)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	setTestGitHubBaseURL(t, server.URL)

	u := testUpdater(Config{Channel: "stable", Repo: "owner/repo"}, t.TempDir())
	u.performUpdate(context.Background())
	if s := u.Status(); s.State != "failed" || !strings.Contains(s.Error, "version.json") {
		t.Fatalf("expected version.json/SHA256SUMS mismatch error, got %+v", s)
	}
}

func TestProxyPrefersManifestReleaseNotes(t *testing.T) {
	setTestVersion(t, "dev-0001-20260401-aaaaaaa", "aaaaaaa")
	versionJSON, _ := json.Marshal(releaseVersionInfo{
		Version:      "dev-0002-20260402-bbbbbbb",
		Commit:       strings.Repeat("b", 40),
		Tag:          "dev",
		Assets:       map[string]string{targetName(): strings.Repeat("b", 64)},
		ReleaseNotes: "## Development build\n\nManifest notes",
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/releases/owner/repo/dev":
			_ = json.NewEncoder(w).Encode(releaseInfo{
				TagName:    "dev",
				Prerelease: true,
				Body:       "Stale proxy body",
				Assets: []assetInfo{{
					Name:               "version.json",
					BrowserDownloadURL: "https://github.com/owner/repo/releases/download/dev/version.json",
				}},
			})
		case "/download/owner/repo/dev/version.json":
			_, _ = w.Write(versionJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	res, err := testUpdater(Config{Channel: "dev", Source: SourceProxy, ProxyBaseURL: server.URL, Repo: "owner/repo"}, "").CheckOnly(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.ReleaseNotes != "## Development build\n\nManifest notes" {
		t.Fatalf("expected manifest release notes to override proxy body, got %q", res.ReleaseNotes)
	}
}

func TestResolveDownloadURL(t *testing.T) {
	u := testUpdater(Config{}, "")
	src := "https://github.com/owner/repo/releases/download/v1.0.0/firegateway-linux-amd64"
	proxy := Config{Source: SourceProxy, ProxyBaseURL: "https://mirror.example"}
	if got := u.resolveDownloadURL(proxy, src); got != "https://mirror.example/download/owner/repo/v1.0.0/firegateway-linux-amd64" {
		t.Fatalf("proxy URL = %q", got)
	}
	if got := u.resolveDownloadURL(Config{Source: SourceGitHub}, src); got != src {
		t.Fatalf("direct URL = %q, want unchanged", got)
	}
}

func TestIsNewerVersionComparison(t *testing.T) {
	u := testUpdater(Config{}, "")
	cases := []struct {
		local, commit string
		release       releaseInfo
		channel       string
		want          bool
	}{
		{"dev", "", releaseInfo{TagName: "v0.0.1"}, "stable", true},
		{"dev", "", releaseInfo{TagName: "not-a-semver"}, "stable", false},
		{"v1.2.3", "", releaseInfo{TagName: "v1.10.0"}, "stable", true},
		{"v1.10.0", "", releaseInfo{TagName: "v1.9.9"}, "stable", false},
		{"v1.2.3", "", releaseInfo{TagName: "v1.2.3"}, "stable", false},
		// Strict SemVer prerelease and build metadata semantics.
		{"v1.2.3-rc.1", "", releaseInfo{TagName: "v1.2.3"}, "stable", true},
		{"v1.2.3", "", releaseInfo{TagName: "v1.2.3-rc.1"}, "stable", false},
		{"v1.2.3-rc.2", "", releaseInfo{TagName: "v1.2.3-rc.10"}, "stable", true},
		{"v1.2.3+build1", "", releaseInfo{TagName: "v1.2.3+build2"}, "stable", false},
		// Strict SemVer rejects malformed versions instead of coercing them to 0.
		{"v1.0.0", "", releaseInfo{TagName: "v2.bad.0"}, "stable", false},
		{"v1.0.0", "", releaseInfo{TagName: "v2.0"}, "stable", false},
		{"v1.0.0", "", releaseInfo{TagName: "v2.0.0.1"}, "stable", false},
		{"v1.0.0", "", releaseInfo{TagName: "v02.0.0"}, "stable", false},
		{"v1.0.0", "", releaseInfo{TagName: "v2.0.0-"}, "stable", false},
		{"v1.0.0", "", releaseInfo{TagName: "v2.0.0+"}, "stable", false},
		{"v1.0.0", "", releaseInfo{TagName: "v2.0.0-01"}, "stable", false},
		{"v1.0.0", "", releaseInfo{TagName: "garbage"}, "stable", false},
		{"garbage", "", releaseInfo{TagName: "v1.0.0"}, "stable", false},
		// Dev fallback on run numbers when commits are unknown.
		{"dev-0010-20260101-aaaaaaa", "unknown", releaseInfo{TagName: "dev", Version: "dev-0011-20260102-bbbbbbb"}, "dev", true},
		{"dev-0010-20260101-aaaaaaa", "unknown", releaseInfo{TagName: "dev", Version: "dev-0009-20260102-bbbbbbb"}, "dev", false},
		{"dev-0010-20260101-aaaaaaa", "unknown", releaseInfo{TagName: "dev"}, "dev", false},
	}
	for _, tc := range cases {
		setTestVersion(t, tc.local, tc.commit)
		if got := u.isNewer(tc.release, tc.channel); got != tc.want {
			t.Errorf("isNewer(local=%s, remote=%+v, %s) = %v, want %v", tc.local, tc.release, tc.channel, got, tc.want)
		}
	}
}

func setTestVersion(t *testing.T, ver, commit string) {
	t.Helper()
	originalVersion, originalCommit := version.Version, version.Commit
	version.Version = ver
	if commit != "" {
		version.Commit = commit
	}
	t.Cleanup(func() { version.Version, version.Commit = originalVersion, originalCommit })
}

func setTestGitHubBaseURL(t *testing.T, url string) {
	t.Helper()
	original := githubBaseURL
	githubBaseURL = url
	t.Cleanup(func() { githubBaseURL = original })
}

func setTestSigningPublicKey(t *testing.T, pubHex string) {
	t.Helper()
	original := signingPublicKeyHex
	signingPublicKeyHex = pubHex
	t.Cleanup(func() { signingPublicKeyHex = original })
}

func testUpdater(cfg Config, dataDir string) *Updater {
	return New(
		func() Config { return cfg },
		func() string { return dataDir },
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		RestartHooks{},
	)
}
