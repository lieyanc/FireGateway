//go:build !windows

package updater

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const updateRollbackEnv = "FIREGATEWAY_UPDATE_ROLLBACK_FILE"

// HasPendingRollback reports whether this process was started by an OTA update
// whose rollback backup has not yet been confirmed healthy.
func HasPendingRollback() bool {
	execPath, err := executablePath()
	if err != nil {
		return false
	}
	return validRollbackMarker(execPath)
}

func cleanupSuccessfulBackup(logger *slog.Logger) {
	execPath, err := executablePath()
	if err != nil {
		return
	}
	if !validRollbackMarker(execPath) {
		return
	}
	_ = os.Unsetenv(updateRollbackEnv)
	for _, path := range []string{execPath + ".bak", execPath + ".failed"} {
		if err := os.Remove(path); err == nil {
			logger.Info("update: removed confirmed rollback file", "path", path)
		}
	}
}

// TryRollbackFailedStartup restores the previous binary from <executable>.bak
// and re-execs it when the current process failed startup immediately after an
// OTA update. Returns (false, nil) if this startup was not initiated by OTA.
func TryRollbackFailedStartup() (bool, error) {
	execPath, err := executablePath()
	if err != nil {
		return false, err
	}
	if !validRollbackMarker(execPath) {
		return false, nil
	}
	backupPath := execPath + ".bak"
	if _, err := os.Stat(backupPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("inspect update backup: %w", err)
	}

	failedPath := execPath + ".failed"
	if err := os.Remove(failedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("remove stale failed update: %w", err)
	}
	// Snapshot rather than move so the executable path never briefly ceases to exist.
	if err := snapshotFile(execPath, failedPath); err != nil {
		return true, fmt.Errorf("preserve failed update: %w", err)
	}
	if err := os.Rename(backupPath, execPath); err != nil {
		removeErr := os.Remove(failedPath)
		return true, errors.Join(fmt.Errorf("restore update backup: %w", err), wrapRollbackError(removeErr))
	}
	_ = syncDirectory(filepath.Dir(execPath))
	_ = os.Unsetenv(updateRollbackEnv)
	if err := syscall.Exec(execPath, os.Args, os.Environ()); err != nil {
		removeErr := os.Remove(execPath)
		restoreErr := os.Rename(failedPath, execPath)
		_ = syncDirectory(filepath.Dir(execPath))
		return true, errors.Join(fmt.Errorf("exec rollback binary: %w", err), wrapRollbackError(removeErr), wrapRollbackError(restoreErr))
	}
	return true, nil
}

func (u *Updater) applyUpdatePlatform(newBinaryPath, tag, expectedHash string) error {
	if strings.TrimSpace(expectedHash) == "" {
		return fmt.Errorf("missing expected sha256 digest for staged binary")
	}
	execPath, err := executablePath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(execPath)
	stage, err := os.CreateTemp(dir, ".firegateway-update-*")
	if err != nil {
		return fmt.Errorf("create install staging file: %w", err)
	}
	stagePath := stage.Name()
	defer os.Remove(stagePath)

	if err := copyFileContents(newBinaryPath, stage); err != nil {
		_ = stage.Close()
		return fmt.Errorf("stage new binary: %w", err)
	}
	if err := stage.Chmod(0o755); err != nil {
		_ = stage.Close()
		return fmt.Errorf("chmod staged binary: %w", err)
	}
	if err := stage.Sync(); err != nil {
		_ = stage.Close()
		return fmt.Errorf("sync staged binary: %w", err)
	}
	if err := stage.Close(); err != nil {
		return fmt.Errorf("close staged binary: %w", err)
	}

	// Anti-TOCTOU: re-verify the exact staged bytes that Rename will install
	// before calling BeforeExec or touching the running executable.
	if err := verifyFileDigest(stagePath, expectedHash); err != nil {
		return fmt.Errorf("verify staged binary: %w", err)
	}

	backupPath := execPath + ".bak"
	if err := os.Remove(backupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale backup: %w", err)
	}

	if u.hooks.BeforeExec != nil {
		if err := u.hooks.BeforeExec(tag); err != nil {
			return fmt.Errorf("prepare restart: %w", err)
		}
	}

	// Hard-link snapshot preserves the old inode without unlinking execPath.
	if err := snapshotFile(execPath, backupPath); err != nil {
		return fmt.Errorf("back up current binary: %w", err)
	}
	if err := os.Rename(stagePath, execPath); err != nil {
		removeErr := os.Remove(backupPath)
		return errors.Join(fmt.Errorf("install staged binary: %w", err), wrapRollbackError(removeErr))
	}
	if err := syncDirectory(dir); err != nil {
		u.logger.Warn("update: sync install directory failed", "err", err)
	}
	_ = os.Remove(newBinaryPath)

	u.logger.Info("update: restarting with new binary", "tag", tag)
	u.mu.Lock()
	u.status.Progress = progressComplete
	u.mu.Unlock()

	if err := os.Setenv(updateRollbackEnv, backupPath); err != nil {
		removeErr := os.Remove(execPath)
		rollbackErr := os.Rename(backupPath, execPath)
		_ = syncDirectory(dir)
		return errors.Join(fmt.Errorf("set update rollback marker: %w", err), wrapRollbackError(removeErr), wrapRollbackError(rollbackErr))
	}
	if err := syscall.Exec(execPath, os.Args, os.Environ()); err != nil {
		_ = os.Unsetenv(updateRollbackEnv)
		removeErr := os.Remove(execPath)
		rollbackErr := os.Rename(backupPath, execPath)
		_ = syncDirectory(dir)
		return errors.Join(fmt.Errorf("exec new binary: %w", err), wrapRollbackError(removeErr), wrapRollbackError(rollbackErr))
	}
	return nil
}

// replaceProcess swaps the current process image in place; the PID is kept,
// so supervisors such as systemd do not notice the restart.
func replaceProcess(path string, args, env []string) error {
	return syscall.Exec(path, args, env)
}

func validRollbackMarker(execPath string) bool {
	marker := strings.TrimSpace(os.Getenv(updateRollbackEnv))
	if marker == "" {
		return false
	}
	return filepath.Clean(marker) == filepath.Clean(execPath+".bak")
}

// snapshotFile creates a second directory entry for source without unlinking
// source. A hard link is atomic and free; filesystems that refuse links fall
// back to an exclusive synced copy.
func snapshotFile(source, destination string) error {
	if err := os.Link(source, destination); err == nil {
		return nil
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(destination)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(destination)
		return err
	}
	return out.Close()
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func wrapRollbackError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("rollback failed: %w", err)
}
