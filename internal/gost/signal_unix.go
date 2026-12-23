//go:build !windows

package gost

import (
	"os"
	"syscall"
)

func sendReloadSignal(p *os.Process) error {
	return p.Signal(syscall.SIGHUP)
}

func sendStopSignal(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}
