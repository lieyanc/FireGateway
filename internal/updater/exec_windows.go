//go:build windows

package updater

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	updateReadyEnv    = "FIREGATEWAY_UPDATE_READY_FILE"
	updateReadySuffix = ".update-ready"
)

// HasPendingRollback reports whether this process was started by the Windows
// OTA helper and is awaiting startup health confirmation.
func HasPendingRollback() bool {
	marker := strings.TrimSpace(os.Getenv(updateReadyEnv))
	if marker == "" {
		return false
	}
	execPath, err := executablePath()
	if err != nil {
		return false
	}
	expected := filepath.Clean(execPath + updateReadySuffix)
	return strings.EqualFold(filepath.Clean(marker), expected)
}

func cleanupSuccessfulBackup(logger *slog.Logger) {
	marker := strings.TrimSpace(os.Getenv(updateReadyEnv))
	if marker == "" {
		return
	}
	_ = os.Unsetenv(updateReadyEnv)

	execPath, err := executablePath()
	if err != nil {
		logger.Warn("update: cannot resolve readiness marker", "err", err)
		return
	}
	expected := filepath.Clean(execPath + updateReadySuffix)
	if !strings.EqualFold(filepath.Clean(marker), expected) {
		logger.Warn("update: ignored unexpected readiness marker", "marker", marker)
		return
	}
	f, err := os.OpenFile(expected, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		logger.Warn("update: cannot create readiness marker", "err", err)
		return
	}
	if _, err := f.WriteString("ready\n"); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(expected)
		logger.Warn("update: cannot persist readiness marker", "err", err)
	}
}

// TryRollbackFailedStartup is a no-op on Windows because the detached
// PowerShell update helper monitors readiness and rolls back .bak on failure.
func TryRollbackFailedStartup() (bool, error) {
	return false, nil
}

func (u *Updater) applyUpdatePlatform(newBinaryPath, tag, expectedHash string) error {
	if strings.TrimSpace(expectedHash) == "" {
		return fmt.Errorf("missing expected sha256 digest for downloaded binary")
	}
	execPath, err := executablePath()
	if err != nil {
		return err
	}
	// Anti-TOCTOU: re-verify the downloaded file before tearing down the service.
	if err := verifyFileDigest(newBinaryPath, expectedHash); err != nil {
		return fmt.Errorf("verify downloaded binary: %w", err)
	}
	powershell, err := exec.LookPath("powershell.exe")
	if err != nil {
		return fmt.Errorf("find powershell.exe: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}

	script, err := os.CreateTemp(filepath.Dir(newBinaryPath), ".firegateway-update-*.ps1")
	if err != nil {
		return fmt.Errorf("create update helper: %w", err)
	}
	scriptPath := script.Name()
	content := "\ufeff" + windowsUpdateScript(execPath, newBinaryPath, scriptPath, cwd, os.Args[1:], os.Getpid())
	if _, err := script.WriteString(content); err != nil {
		_ = script.Close()
		_ = os.Remove(scriptPath)
		return fmt.Errorf("write update helper: %w", err)
	}
	if err := script.Close(); err != nil {
		_ = os.Remove(scriptPath)
		return fmt.Errorf("close update helper: %w", err)
	}

	if u.hooks.BeforeExec != nil {
		if err := u.hooks.BeforeExec(tag); err != nil {
			_ = os.Remove(scriptPath)
			return fmt.Errorf("prepare restart: %w", err)
		}
	}

	proc, err := os.StartProcess(powershell, []string{
		powershell,
		"-NoProfile",
		"-NonInteractive",
		"-ExecutionPolicy", "Bypass",
		"-File", scriptPath,
	}, &os.ProcAttr{
		Dir:   cwd,
		Env:   os.Environ(),
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
	})
	if err != nil {
		_ = os.Remove(scriptPath)
		return fmt.Errorf("start update helper: %w", err)
	}
	_ = proc.Release()

	u.logger.Info("update: handed restart to Windows update helper", "tag", tag)
	u.mu.Lock()
	u.status.Progress = progressComplete
	u.mu.Unlock()
	os.Exit(0)
	return nil
}

// replaceProcess starts a fresh copy of the binary and exits, since Windows
// has no exec(2) equivalent.
func replaceProcess(path string, args, env []string) error {
	proc, err := os.StartProcess(path, args, &os.ProcAttr{
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Env:   env,
	})
	if err != nil {
		return err
	}
	_ = proc.Release()
	os.Exit(0)
	return nil
}

func windowsUpdateScript(executable, newBinary, scriptPath, workingDirectory string, args []string, pid int) string {
	backup := executable + ".bak"
	ready := executable + updateReadySuffix
	return strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"$oldPath = " + psQuote(executable),
		"$newPath = " + psQuote(newBinary),
		"$backupPath = " + psQuote(backup),
		"$readyPath = " + psQuote(ready),
		"$scriptPath = " + psQuote(scriptPath),
		"$workingDirectory = " + psQuote(workingDirectory),
		"$arguments = " + psArray(args),
		"$processId = " + strconv.Itoa(pid),
		"Wait-Process -Id $processId -ErrorAction SilentlyContinue",
		"if (Test-Path -LiteralPath $backupPath) { Remove-Item -LiteralPath $backupPath -Force }",
		"if (Test-Path -LiteralPath $readyPath) { Remove-Item -LiteralPath $readyPath -Force }",
		"Move-Item -LiteralPath $oldPath -Destination $backupPath -Force",
		"$newProcess = $null",
		"try {",
		"  Move-Item -LiteralPath $newPath -Destination $oldPath -Force",
		"  $env:" + updateReadyEnv + " = $readyPath",
		"  $newProcess = Start-Process -FilePath $oldPath -ArgumentList $arguments -WorkingDirectory $workingDirectory -PassThru",
		"  $deadline = (Get-Date).AddSeconds(60)",
		"  while (-not (Test-Path -LiteralPath $readyPath)) {",
		"    Start-Sleep -Milliseconds 250",
		"    $newProcess.Refresh()",
		"    if ($newProcess.HasExited) { throw 'updated process exited before confirming health' }",
		"    if ((Get-Date) -ge $deadline) { throw 'updated process did not confirm health within 60 seconds' }",
		"  }",
		"  Remove-Item -LiteralPath $readyPath -Force",
		"  Remove-Item -LiteralPath $backupPath -Force",
		"  Remove-Item -LiteralPath $scriptPath -Force -ErrorAction SilentlyContinue",
		"} catch {",
		"  if ($null -ne $newProcess) {",
		"    $newProcess.Refresh()",
		"    if (-not $newProcess.HasExited) {",
		"      Stop-Process -Id $newProcess.Id -Force -ErrorAction SilentlyContinue",
		"      Wait-Process -Id $newProcess.Id -ErrorAction SilentlyContinue",
		"    }",
		"  }",
		"  Remove-Item Env:" + updateReadyEnv + " -ErrorAction SilentlyContinue",
		"  if (Test-Path -LiteralPath $readyPath) { Remove-Item -LiteralPath $readyPath -Force -ErrorAction SilentlyContinue }",
		"  if (Test-Path -LiteralPath $oldPath) { Remove-Item -LiteralPath $oldPath -Force }",
		"  if (Test-Path -LiteralPath $backupPath) {",
		"    Move-Item -LiteralPath $backupPath -Destination $oldPath -Force",
		"    Start-Process -FilePath $oldPath -ArgumentList $arguments -WorkingDirectory $workingDirectory",
		"  }",
		"  Remove-Item -LiteralPath $scriptPath -Force -ErrorAction SilentlyContinue",
		"  throw",
		"}",
		"",
	}, "\r\n")
}

func psQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func psArray(values []string) string {
	if len(values) == 0 {
		return "@()"
	}
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = psQuote(syscall.EscapeArg(value))
	}
	return "@(" + strings.Join(quoted, ", ") + ")"
}
