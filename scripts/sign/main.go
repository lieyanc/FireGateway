package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const maxManifestSize = 64 << 10

func main() {
	generateKey := flag.Bool("genkey", false, "generate an Ed25519 signing seed and public key")
	printPublicKey := flag.Bool("pubkey", false, "derive the public key from UPDATE_SIGNING_KEY")
	verifyPublicKey := flag.String("verify-public-key", "", "verify FILE.sig for every FILE using this hex public key")
	verifyAsset := flag.String("verify-asset", "", "require manifest and SHA256SUMS/checksum FILE arguments to bind this asset")
	expectedTag := flag.String("expected-tag", "", "require the manifest to match this release tag")
	expectedCommit := flag.String("expected-commit", "", "require a dev manifest to match this repository commit")
	allowUnsigned := flag.Bool("allow-unsigned", false, "allow missing signature files while still checking manifest and checksum bindings")
	flag.Parse()

	if *verifyAsset != "" && strings.TrimSpace(*expectedTag) == "" {
		fatalf("-verify-asset requires -expected-tag")
	}
	if *expectedCommit != "" && *verifyAsset == "" {
		fatalf("-expected-commit requires -verify-asset")
	}

	verifyMode := *verifyPublicKey != "" || (*allowUnsigned && *verifyAsset != "")

	modes := 0
	if *generateKey {
		modes++
	}
	if *printPublicKey {
		modes++
	}
	if verifyMode {
		modes++
	}
	if modes > 1 {
		fatalf("choose only one of -genkey, -pubkey, or verification flags")
	}

	switch {
	case *generateKey:
		if flag.NArg() != 0 {
			fatalf("-genkey does not accept file arguments")
		}
		generate()
	case *printPublicKey:
		if flag.NArg() != 0 {
			fatalf("-pubkey does not accept file arguments")
		}
		privateKey := privateKeyFromEnvironment()
		fmt.Println(hex.EncodeToString(privateKey.Public().(ed25519.PublicKey)))
	case verifyMode:
		if flag.NArg() == 0 {
			fatalf("verification requires at least one FILE argument")
		}
		if *verifyAsset != "" && flag.NArg() != 2 {
			fatalf("-verify-asset requires VERSION_MANIFEST and CHECKSUM_FILE arguments")
		}
		if *verifyPublicKey != "" {
			publicKey := decodePublicKey(*verifyPublicKey)
			for _, path := range flag.Args() {
				if err := verifyFile(publicKey, path, *allowUnsigned); err != nil {
					fatalf("%v", err)
				}
			}
		} else {
			for _, path := range flag.Args() {
				if _, err := os.Stat(path); err != nil {
					fatalf("stat %s: %v", path, err)
				}
			}
		}
		if *verifyAsset != "" {
			manifest, err := os.ReadFile(flag.Arg(0))
			if err != nil {
				fatalf("read %s: %v", flag.Arg(0), err)
			}
			checksum, err := os.ReadFile(flag.Arg(1))
			if err != nil {
				fatalf("read %s: %v", flag.Arg(1), err)
			}
			if err := validateReleaseBinding(manifest, *expectedTag, *expectedCommit); err != nil {
				fatalf("verify release metadata binding: %v", err)
			}
			if err := validateAssetBinding(*verifyAsset, manifest, checksum); err != nil {
				fatalf("verify release asset binding: %v", err)
			}
			fmt.Printf("verified manifest binding for %s\n", *verifyAsset)
		}
	default:
		if flag.NArg() == 0 {
			fatalf("signing requires at least one FILE argument")
		}
		privateKey := privateKeyFromEnvironment()
		for _, path := range flag.Args() {
			signFile(privateKey, path)
		}
	}
}

func validateReleaseBinding(manifestBody []byte, expectedTag, expectedCommit string) error {
	if len(manifestBody) > maxManifestSize {
		return fmt.Errorf("manifest size %d exceeds %d byte limit", len(manifestBody), maxManifestSize)
	}
	var manifest struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
		Tag     string `json:"tag"`
	}
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		return fmt.Errorf("decode manifest: %w", err)
	}
	expectedTag = strings.TrimSpace(expectedTag)
	if manifest.Tag != expectedTag {
		return fmt.Errorf("manifest tag %q does not match selected release %q", manifest.Tag, expectedTag)
	}

	if expectedTag != "dev" {
		if !isCanonicalStableTag(expectedTag) || manifest.Version != expectedTag {
			return fmt.Errorf("stable manifest version %q does not match canonical release tag %q", manifest.Version, expectedTag)
		}
		if fullCommit(manifest.Commit) == "" {
			return fmt.Errorf("stable manifest commit must be a full hexadecimal Git commit")
		}
		return nil
	}

	_, versionCommit, ok := parseDevVersion(manifest.Version)
	if !ok {
		return fmt.Errorf("development manifest has invalid version %q", manifest.Version)
	}
	manifestCommit := fullCommit(manifest.Commit)
	if manifestCommit == "" || manifestCommit[:7] != versionCommit {
		return fmt.Errorf("development manifest commit %q does not match version %q", manifest.Commit, manifest.Version)
	}
	expectedCommit = strings.ToLower(strings.TrimSpace(expectedCommit))
	if fullCommit(expectedCommit) == "" {
		return fmt.Errorf("expected development commit must be a full hexadecimal Git commit")
	}
	if manifestCommit != expectedCommit {
		return fmt.Errorf("development manifest commit %q does not match selected branch commit", manifest.Commit)
	}
	return nil
}

func parseDevVersion(value string) (int, string, bool) {
	parts := strings.Split(value, "-")
	if len(parts) != 4 || parts[0] != "dev" || len(parts[1]) < 4 || !isDecimal(parts[1]) {
		return 0, "", false
	}
	run, err := strconv.Atoi(parts[1])
	if err != nil || run <= 0 || len(parts[2]) != 8 {
		return 0, "", false
	}
	if _, err := time.Parse("20060102", parts[2]); err != nil {
		return 0, "", false
	}
	commit := shortCommit(parts[3])
	if commit == "" {
		return 0, "", false
	}
	return run, commit, true
}

func isCanonicalStableTag(value string) bool {
	if !strings.HasPrefix(value, "v") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(value, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || !isDecimal(part) || (len(part) > 1 && part[0] == '0') {
			return false
		}
	}
	return true
}

func shortCommit(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 7 || !isHex(value) {
		return ""
	}
	return value
}

func fullCommit(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if (len(value) != 40 && len(value) != 64) || !isHex(value) {
		return ""
	}
	return value
}

func isDecimal(value string) bool {
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return value != ""
}

func isHex(value string) bool {
	for _, char := range value {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return value != ""
}

// validateAssetBinding verifies that asset appears in both the manifest's
// assets map and the SHA256SUMS (or single-line .sha256) file with matching
// exact bare filename and 64-hex SHA-256 digest.
func validateAssetBinding(asset string, manifestBody, checksumBody []byte) error {
	var manifest struct {
		Assets map[string]string `json:"assets"`
	}
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		return fmt.Errorf("decode manifest: %w", err)
	}
	expected, ok := manifest.Assets[asset]
	if !ok {
		return fmt.Errorf("manifest does not contain asset %q", asset)
	}
	if len(expected) != sha256.Size*2 {
		return fmt.Errorf("manifest digest for %q has invalid length", asset)
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return fmt.Errorf("manifest digest for %q is invalid: %w", asset, err)
	}

	var actual string
	matches := 0
	for _, rawLine := range strings.Split(string(checksumBody), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return fmt.Errorf("checksum file has invalid line: %q", line)
		}
		digest := fields[0]
		if len(digest) != sha256.Size*2 {
			return fmt.Errorf("checksum digest has invalid length")
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return fmt.Errorf("checksum digest is invalid: %w", err)
		}
		name := strings.TrimPrefix(fields[1], "*")
		if strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("checksum filename %q must be a bare file name", name)
		}
		if name == asset {
			actual = digest
			matches++
		}
	}
	if matches == 0 {
		return fmt.Errorf("checksum file does not contain entry for %q", asset)
	}
	if matches > 1 {
		return fmt.Errorf("checksum file contains duplicate entries for %q", asset)
	}
	if !strings.EqualFold(expected, actual) {
		return fmt.Errorf("checksum for %q does not match manifest", asset)
	}
	return nil
}

func generate() {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		fatalf("generate key: %v", err)
	}
	seed := privateKey.Seed()
	fmt.Printf("UPDATE_SIGNING_KEY=%s\n", hex.EncodeToString(seed))
	fmt.Printf("UPDATE_SIGNING_PUBLIC_KEY=%s\n", hex.EncodeToString(publicKey))
}

func privateKeyFromEnvironment() ed25519.PrivateKey {
	seedHex := strings.TrimSpace(os.Getenv("UPDATE_SIGNING_KEY"))
	if seedHex == "" {
		fatalf("UPDATE_SIGNING_KEY is not set")
	}
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		fatalf("decode UPDATE_SIGNING_KEY: %v", err)
	}
	if len(seed) != ed25519.SeedSize {
		fatalf("UPDATE_SIGNING_KEY must be exactly %d bytes encoded as hex", ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func decodePublicKey(value string) ed25519.PublicKey {
	raw, err := hex.DecodeString(strings.TrimSpace(value))
	if err != nil {
		fatalf("decode public key: %v", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		fatalf("public key must be exactly %d bytes encoded as hex", ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw)
}

func signFile(privateKey ed25519.PrivateKey, path string) {
	message, err := os.ReadFile(path)
	if err != nil {
		fatalf("read %s: %v", path, err)
	}
	signature := ed25519.Sign(privateKey, message)
	encoded := base64.StdEncoding.EncodeToString(signature) + "\n"
	if err := os.WriteFile(path+".sig", []byte(encoded), 0o644); err != nil {
		fatalf("write %s.sig: %v", path, err)
	}
	fmt.Printf("signed %s\n", path)
}

func verifyFile(publicKey ed25519.PublicKey, path string, allowUnsigned bool) error {
	message, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	encoded, err := os.ReadFile(path + ".sig")
	if allowUnsigned && os.IsNotExist(err) {
		fmt.Printf("unsigned %s; using manifest and SHA-256 verification\n", path)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s.sig: %w", path, err)
	}
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil {
		return fmt.Errorf("decode %s.sig: %w", path, err)
	}
	if len(signature) != ed25519.SignatureSize || !ed25519.Verify(publicKey, message, signature) {
		return fmt.Errorf("signature verification failed for %s", path)
	}
	fmt.Printf("verified %s\n", path)
	return nil
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "sign: "+format+"\n", args...)
	os.Exit(1)
}
