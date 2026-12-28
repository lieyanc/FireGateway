//go:build !windows

package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidRollbackMarkerRequiresExactBackupPath(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "firegateway")
	t.Setenv(updateRollbackEnv, "")
	if validRollbackMarker(executable) {
		t.Fatal("missing update marker authorized rollback")
	}
	t.Setenv(updateRollbackEnv, executable+".bak.other")
	if validRollbackMarker(executable) {
		t.Fatal("mismatched update marker authorized rollback")
	}
	t.Setenv(updateRollbackEnv, executable+".bak")
	if !validRollbackMarker(executable) {
		t.Fatal("exact update backup marker did not authorize rollback")
	}
}

func TestSnapshotFilePreservesSourceAndCreatesBackup(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "firegateway")
	dst := src + ".bak"
	if err := os.WriteFile(src, []byte("original-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := snapshotFile(src, dst); err != nil {
		t.Fatalf("snapshotFile: %v", err)
	}
	gotSrc, err := os.ReadFile(src)
	if err != nil || string(gotSrc) != "original-binary" {
		t.Fatalf("source altered: %q %v", gotSrc, err)
	}
	gotDst, err := os.ReadFile(dst)
	if err != nil || string(gotDst) != "original-binary" {
		t.Fatalf("backup mismatch: %q %v", gotDst, err)
	}
}
