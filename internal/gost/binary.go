package gost

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	gostRepo            = "go-gost/gost"
	gostReleaseAPI      = "https://api.github.com/repos/" + gostRepo + "/releases/latest"
	defaultProxyBaseURL = "https://dl.repo.chycloud.top"
	maxArchiveBytes     = 128 << 20
)

// BinaryInfo describes the detected GOST executable.
type BinaryInfo struct {
	Found   bool   `json:"found"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Major   int    `json:"major,omitempty"`
	ValidV3 bool   `json:"validV3"`
	Managed bool   `json:"managed"`
	Error   string `json:"error,omitempty"`
}

var reGostVersion = regexp.MustCompile(`(?i)\bgost\s+v?(\d+)\.(\d+)\.(\d+)(?:[-+][^\s)]+)?`)

// ManagedBinaryPath returns the managed binary path inside dir.
func ManagedBinaryPath(dir string) string {
	name := "gost"
	if runtime.GOOS == "windows" {
		name = "gost.exe"
	}
	return filepath.Join(dir, "bin", name)
}

// DetectBinary searches for a GOST v3 binary in priority order:
// configuredPath (if set), managed <dir>/bin/gost, then system PATH.
func DetectBinary(dir, configuredPath string) BinaryInfo {
	managed := ManagedBinaryPath(dir)
	configuredPath = strings.TrimSpace(configuredPath)
	if configuredPath != "" {
		return inspectBinary(configuredPath, configuredPath == managed)
	}
	if fi, err := os.Stat(managed); err == nil && !fi.IsDir() {
		return inspectBinary(managed, true)
	}
	if p, err := exec.LookPath("gost"); err == nil {
		return inspectBinary(p, false)
	}
	return BinaryInfo{
		Found: false,
		Error: "gost v3 binary not found in PATH or managed directory",
	}
}

type binaryCacheEntry struct {
	modTime time.Time
	size    int64
	info    BinaryInfo
}

var (
	binaryCacheMu sync.RWMutex
	binaryCache   = map[string]binaryCacheEntry{}
)

func inspectBinary(path string, managed bool) BinaryInfo {
	info := BinaryInfo{Path: path, Managed: managed}
	fi, err := os.Stat(path)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	if fi.IsDir() {
		info.Error = "path is a directory"
		return info
	}

	binaryCacheMu.RLock()
	cached, ok := binaryCache[path]
	binaryCacheMu.RUnlock()
	if ok && cached.size == fi.Size() && cached.modTime.Equal(fi.ModTime()) {
		out := cached.info
		out.Managed = managed
		return out
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-V").CombinedOutput()
	if err != nil {
		info.Found = true
		info.Error = fmt.Sprintf("failed to execute gost -V: %v", err)
		return info
	}
	text := strings.TrimSpace(string(out))
	info.Found = true
	m := reGostVersion.FindStringSubmatch(text)
	if len(m) < 4 {
		info.Version = text
		info.Error = "unable to parse GOST version from: " + text
		return info
	}
	major, _ := strconv.Atoi(m[1])
	info.Major = major
	info.Version = fmt.Sprintf("v%s.%s.%s", m[1], m[2], m[3])
	info.ValidV3 = major == 3
	if !info.ValidV3 {
		info.Error = fmt.Sprintf("GOST v3 is required, found %s", info.Version)
	}

	binaryCacheMu.Lock()
	binaryCache[path] = binaryCacheEntry{
		modTime: fi.ModTime(),
		size:    fi.Size(),
		info:    info,
	}
	binaryCacheMu.Unlock()
	return info
}

// ValidateConfigDryRun invokes `gost -C <tmp.yaml> -O json` to verify that the
// installed GOST v3 binary parses the generated YAML without syntax/schema errors.
// tmpDir should be the 0700 GOST state directory so secret-bearing YAML never
// touches a shared system temp directory.
func ValidateConfigDryRun(ctx context.Context, tmpDir, binPath, yamlContent string) error {
	if tmpDir != "" {
		if err := os.MkdirAll(tmpDir, 0o700); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(tmpDir, ".gost-validate-*.yaml")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteString(yamlContent); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, binPath, "-C", tmp, "-O", "json").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 400 {
			msg = msg[:400] + "..."
		}
		return fmt.Errorf("gost config validation failed: %v (%s)", err, msg)
	}
	return nil
}

type githubRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// InstallBinary downloads the latest official go-gost/gost v3 release for the
// current OS/arch, verifies its SHA-256 against checksums.txt, and installs it
// atomically to <dir>/bin/gost.
func InstallBinary(ctx context.Context, dir, source, proxyBaseURL string) (BinaryInfo, error) {
	client := &http.Client{Timeout: 3 * time.Minute}
	releaseURL := resolveReleaseURL(source, proxyBaseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseURL, nil)
	if err != nil {
		return BinaryInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "FireGateway")
	resp, err := client.Do(req)
	if err != nil {
		return BinaryInfo{}, fmt.Errorf("fetch gost release metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return BinaryInfo{}, fmt.Errorf("gost release metadata HTTP %d", resp.StatusCode)
	}
	var rel githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return BinaryInfo{}, fmt.Errorf("decode release metadata: %w", err)
	}
	ver := strings.TrimPrefix(rel.TagName, "v")
	if !strings.HasPrefix(ver, "3.") {
		return BinaryInfo{}, fmt.Errorf("unexpected latest gost release %q (expected v3.x)", rel.TagName)
	}

	wantAsset, err := releaseAssetName(ver, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return BinaryInfo{}, err
	}

	var assetURL, checksumURL string
	for _, a := range rel.Assets {
		if a.Name == wantAsset {
			assetURL = a.BrowserDownloadURL
		}
		if a.Name == "checksums.txt" {
			checksumURL = a.BrowserDownloadURL
		}
	}
	if assetURL == "" {
		return BinaryInfo{}, fmt.Errorf("release %s does not include asset %s", rel.TagName, wantAsset)
	}
	if checksumURL == "" {
		return BinaryInfo{}, fmt.Errorf("release %s does not include checksums.txt", rel.TagName)
	}
	assetURL = resolveAssetDownloadURL(source, proxyBaseURL, assetURL)
	checksumURL = resolveAssetDownloadURL(source, proxyBaseURL, checksumURL)

	checksumBytes, err := httpGetBytes(ctx, client, checksumURL, 1<<20)
	if err != nil {
		return BinaryInfo{}, fmt.Errorf("download checksums.txt: %w", err)
	}
	expectedHash, err := parseChecksumFor(checksumBytes, wantAsset)
	if err != nil {
		return BinaryInfo{}, err
	}

	archiveBytes, err := httpGetBytes(ctx, client, assetURL, maxArchiveBytes)
	if err != nil {
		return BinaryInfo{}, fmt.Errorf("download %s: %w", wantAsset, err)
	}
	actualSum := sha256.Sum256(archiveBytes)
	actualHash := hex.EncodeToString(actualSum[:])
	if !strings.EqualFold(actualHash, expectedHash) {
		return BinaryInfo{}, fmt.Errorf("checksum mismatch for %s: got %s, want %s", wantAsset, actualHash, expectedHash)
	}

	binName := "gost"
	if runtime.GOOS == "windows" {
		binName = "gost.exe"
	}
	var binBytes []byte
	if strings.HasSuffix(wantAsset, ".zip") {
		binBytes, err = extractFromZip(archiveBytes, binName)
	} else {
		binBytes, err = extractFromTarGz(archiveBytes, binName)
	}
	if err != nil {
		return BinaryInfo{}, fmt.Errorf("extract %s: %w", wantAsset, err)
	}

	dest := ManagedBinaryPath(dir)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return BinaryInfo{}, err
	}
	if err := writeFileAtomic(dest, binBytes, 0o755); err != nil {
		return BinaryInfo{}, fmt.Errorf("install binary: %w", err)
	}
	info := inspectBinary(dest, true)
	if !info.ValidV3 {
		return info, errors.New("installed binary failed GOST v3 verification: " + info.Error)
	}
	return info, nil
}

func releaseAssetName(ver, goos, goarch string) (string, error) {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	switch goarch {
	case "amd64", "arm64", "386", "riscv64", "loong64", "s390x":
		return fmt.Sprintf("gost_%s_%s_%s%s", ver, goos, goarch, ext), nil
	case "arm":
		return fmt.Sprintf("gost_%s_%s_armv7%s", ver, goos, ext), nil
	default:
		return "", fmt.Errorf("unsupported platform %s/%s for automatic GOST installation", goos, goarch)
	}
}

func normalizeProxyBase(proxyBase string) string {
	base := strings.TrimRight(strings.TrimSpace(proxyBase), "/")
	if base == "" {
		return defaultProxyBaseURL
	}
	return base
}

func useProxySource(source string) bool {
	return strings.EqualFold(strings.TrimSpace(source), "proxy")
}

// resolveReleaseURL returns the release metadata URL aligned with FireGateway's
// proxy mirror convention (<ProxyBaseURL>/api/releases/<owner>/<repo>/latest).
func resolveReleaseURL(source, proxyBase string) string {
	if !useProxySource(source) {
		return gostReleaseAPI
	}
	return normalizeProxyBase(proxyBase) + "/api/releases/" + gostRepo + "/latest"
}

// resolveAssetDownloadURL maps a GitHub browser_download_url onto FireGateway's
// proxy mirror convention (<ProxyBaseURL>/download/<owner>/<repo>/<tag>/<asset>).
func resolveAssetDownloadURL(source, proxyBase, browserURL string) string {
	if !useProxySource(source) {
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
	return normalizeProxyBase(proxyBase) + "/download/" + ownerRepo + "/" + tagAndAsset
}

func httpGetBytes(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "FireGateway")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("download exceeds maximum allowed size")
	}
	return data, nil
}

func parseChecksumFor(data []byte, filename string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 {
			name := strings.TrimPrefix(fields[1], "*")
			if name == filename && len(fields[0]) == 64 {
				return strings.ToLower(fields[0]), nil
			}
		}
	}
	return "", fmt.Errorf("checksum for %s not found in checksums.txt", filename)
}

func extractFromTarGz(archive []byte, wantName string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) == wantName {
			return readAllBounded(tr, maxArchiveBytes)
		}
	}
	return nil, fmt.Errorf("binary %q not found in archive", wantName)
}

func extractFromZip(archive []byte, wantName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if filepath.Base(f.Name) == wantName {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return readAllBounded(rc, maxArchiveBytes)
		}
	}
	return nil, fmt.Errorf("binary %q not found in zip archive", wantName)
}

func readAllBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("extracted binary exceeds maximum allowed size")
	}
	return data, nil
}
