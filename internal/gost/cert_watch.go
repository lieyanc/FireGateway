package gost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"time"
)

const certWatchInterval = 60 * time.Second

func certPairDigest(certPath, keyPath string) (string, bool) {
	cb, err := os.ReadFile(certPath)
	if err != nil {
		return "", false
	}
	kb, err := os.ReadFile(keyPath)
	if err != nil {
		return "", false
	}
	h := sha256.New()
	h.Write(cb)
	h.Write([]byte{0})
	h.Write(kb)
	return hex.EncodeToString(h.Sum(nil)), true
}

func (m *Manager) watchExternalCert(ctx context.Context) {
	ticker := time.NewTicker(certWatchInterval)
	defer ticker.Stop()

	var lastPaths string
	var lastDigest string

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			st := m.store.Get()
			if !st.Enabled || st.TLS.Mode != TLSModeExternal {
				lastPaths, lastDigest = "", ""
				continue
			}
			paths := st.TLS.CertFile + "\x00" + st.TLS.KeyFile
			digest, ok := certPairDigest(st.TLS.CertFile, st.TLS.KeyFile)
			if !ok {
				continue
			}
			if paths != lastPaths {
				lastPaths = paths
				lastDigest = digest
				continue
			}
			if digest == lastDigest {
				continue
			}
			// Verify the renewed certificate pair is valid before reloading.
			info := InspectCertPair(TLSModeExternal, st.TLS.CertFile, st.TLS.KeyFile)
			if !info.Available {
				slog.Warn("external GOST TLS certificate changed but is not valid yet", "err", info.Error)
				continue
			}
			lastDigest = digest
			slog.Info("external GOST TLS certificate renewed; reloading GOST", "notAfter", info.NotAfter)
			if err := m.Reload(ctx); err != nil {
				slog.Error("failed to reload GOST after external certificate renewal", "err", err)
			}
		}
	}
}
