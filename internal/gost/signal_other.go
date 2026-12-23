//go:build windows

package gost

import (
	"errors"
	"os"
)

func sendReloadSignal(_ *os.Process) error {
	return errors.New("SIGHUP is not supported on Windows")
}

func sendStopSignal(p *os.Process) error {
	return p.Kill()
}
