package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateAssetBinding(t *testing.T) {
	asset := "firegateway-linux-amd64"
	hash := strings.Repeat("a", 64)
	otherHash := strings.Repeat("c", 64)
	manifest := []byte(fmt.Sprintf("{\"assets\":{%q:%q,%q:%q}}", asset, hash, "firegateway-linux-arm64", otherHash))
	sums := []byte(otherHash + "  firegateway-linux-arm64\n" + hash + "  " + asset + "\n")
	if err := validateAssetBinding(asset, manifest, sums); err != nil {
		t.Fatalf("valid SHA256SUMS binding rejected: %v", err)
	}

	for name, body := range map[string][]byte{
		"different hash":  []byte(strings.Repeat("b", 64) + "  " + asset + "\n"),
		"different name":  []byte(hash + "  firegateway-linux-arm64\n"),
		"prefix only":     []byte(hash + "  " + asset + "64\n"),
		"path separator":  []byte(hash + "  ./" + asset + "\n"),
		"extra field":     []byte(hash + "  " + asset + " extra\n"),
		"duplicate entry": []byte(hash + "  " + asset + "\n" + hash + "  " + asset + "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateAssetBinding(asset, manifest, body); err == nil {
				t.Fatal("invalid binding was accepted")
			}
		})
	}
}

func TestValidateReleaseBinding(t *testing.T) {
	t.Parallel()

	stable := []byte(`{"version":"v1.2.3","commit":"abcdef0123456789abcdef0123456789abcdef01","tag":"v1.2.3"}`)
	if err := validateReleaseBinding(stable, "v1.2.3", ""); err != nil {
		t.Fatalf("valid stable manifest rejected: %v", err)
	}
	if err := validateReleaseBinding(stable, "v1.2.4", ""); err == nil {
		t.Fatal("replayed stable manifest was accepted for a different release")
	}

	dev := []byte(`{"version":"dev-0042-20260425-abcdef0","commit":"abcdef0123456789abcdef0123456789abcdef01","tag":"dev"}`)
	if err := validateReleaseBinding(dev, "dev", "abcdef0123456789abcdef0123456789abcdef01"); err != nil {
		t.Fatalf("valid development manifest rejected: %v", err)
	}
	if err := validateReleaseBinding(dev, "dev", "bbbbbbb123456789abcdef0123456789abcdef01"); err == nil {
		t.Fatal("replayed development manifest was accepted for a different branch commit")
	}

	oversized := []byte(`{"version":"v1.2.3","commit":"abcdef0123456789abcdef0123456789abcdef01","tag":"v1.2.3","release_notes":"` + strings.Repeat("x", maxManifestSize) + `"}`)
	if err := validateReleaseBinding(oversized, "v1.2.3", ""); err == nil {
		t.Fatal("oversized manifest was accepted")
	}

	for _, version := range []string{
		"dev-0042-20261340-abcdef0",
		"dev-42-20260425-abcdef0",
		"dev-0042-20260425-abcdef",
		"dev-0042-20260425-abcdef01",
		"dev-0042-20260425-zzzzzzz",
	} {
		body := []byte(fmt.Sprintf(`{"version":%q,"commit":"abcdef0123456789abcdef0123456789abcdef01","tag":"dev"}`, version))
		if err := validateReleaseBinding(body, "dev", "abcdef0123456789abcdef0123456789abcdef01"); err == nil {
			t.Fatalf("invalid development version %q was accepted", version)
		}
	}
}

func TestVerifyFileOptionalSignatures(t *testing.T) {
	privateKey := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	publicKey := privateKey.Public().(ed25519.PublicKey)
	message := []byte("release metadata")
	path := filepath.Join(t.TempDir(), "version.json")
	if err := os.WriteFile(path, message, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyFile(publicKey, path, false); err == nil {
		t.Fatal("strict verification accepted missing signature")
	}
	if err := verifyFile(publicKey, path, true); err != nil {
		t.Fatal(err)
	}
	signature := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, message)))
	if err := os.WriteFile(path+".sig", signature, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyFile(publicKey, path, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyFile(publicKey, path, true); err == nil {
		t.Fatal("optional verification ignored invalid signature")
	}
	if err := verifyFile(publicKey, path+".missing", true); err == nil {
		t.Fatal("optional verification accepted missing metadata")
	}
}
