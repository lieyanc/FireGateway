package gost

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func resolveTestGostBinary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("GOST_BIN"); p != "" {
		if info := inspectBinary(p, false); info.ValidV3 {
			return p
		}
	}
	cacheDir := filepath.Join(os.TempDir(), "opencode", "gost-e2e-bin")
	if info := DetectBinary(cacheDir, ""); info.ValidV3 {
		return info.Path
	}
	if os.Getenv("GOST_E2E") != "1" {
		t.Skip("set GOST_E2E=1 or GOST_BIN=/path/to/gost to run real GOST v3 E2E tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	info, err := InstallBinary(ctx, cacheDir, "github", "")
	if err != nil {
		t.Fatalf("InstallBinary for E2E failed: %v", err)
	}
	t.Logf("installed GOST %s at %s", info.Version, info.Path)
	return info.Path
}

// findLocalPrivateIP returns an RFC1918 IPv4 address bound on an up non-loopback
// interface so we can test real LAN ACLs while keeping blockLoopback=true.
func findLocalPrivateIP() (ip string, cidr string, ok bool) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", "", false
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipNet.IP)
			if !ok || !addr.Unmap().Is4() {
				continue
			}
			addr = addr.Unmap()
			ones, _ := ipNet.Mask.Size()
			pref := netip.PrefixFrom(addr, ones).Masked()
			if isWithinAny(pref, privateRanges) {
				return addr.String(), pref.String(), true
			}
		}
	}
	return "", "", false
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func startTCPEchoServer(t *testing.T, bindIP string) string {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(bindIP, "0"))
	if err != nil {
		t.Fatalf("listen tcp echo on %s: %v", bindIP, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	return ln.Addr().String()
}

func startUDPMockDNS(t *testing.T, bindIP string) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", net.JoinHostPort(bindIP, "0"))
	if err != nil {
		t.Fatalf("listen udp mock dns on %s: %v", bindIP, err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, raddr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			reply := append([]byte("DNS-OK:"), buf[:n]...)
			_, _ = pc.WriteTo(reply, raddr)
		}
	}()
	return pc.LocalAddr().String()
}

// Minimal GOST Relay v1 wire client matching MetaCubeX/mihomo/transport/gost/relay.go.
const (
	relayV1            = 0x01
	relayCmdConnect    = 0x01
	relayFlagUDP       = 0x80
	relayStatusOK      = 0x00
	relayStatusUnauth  = 0x02
	relayStatusForbid  = 0x03
	relayFeatUserAuth  = 0x01
	relayFeatAddr      = 0x02
	relayFeatNetwork   = 0x04
	relayAddrIPv4      = 0x01
	relayAddrDomain    = 0x03
	relayAddrIPv6      = 0x04
	relayNetworkTCPVal = 0x0000
	relayNetworkUDPVal = 0x0001
)

func dialGostRelayTLS(addr, expectedFP, username, password, network, target string) (net.Conn, byte, error) {
	tlsConn, err := tls.DialWithDialer(&net.Dialer{Timeout: 4 * time.Second}, "tcp", addr, &tls.Config{
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if expectedFP == "" {
				return nil
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			got := hex.EncodeToString(sum[:])
			if got != expectedFP {
				return fmt.Errorf("cert fingerprint mismatch: got %s want %s", got, expectedFP)
			}
			return nil
		},
	})
	if err != nil {
		return nil, 0, err
	}
	_ = tlsConn.SetDeadline(time.Now().Add(5 * time.Second))

	var feats [][]byte
	if username != "" || password != "" {
		payload := make([]byte, 0, 2+len(username)+len(password))
		payload = append(payload, byte(len(username)))
		payload = append(payload, username...)
		payload = append(payload, byte(len(password)))
		payload = append(payload, password...)
		feats = append(feats, encodeFeat(relayFeatUserAuth, payload))
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		tlsConn.Close()
		return nil, 0, err
	}
	port, _ := strconv.Atoi(portStr)
	var addrBuf []byte
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			addrBuf = append(addrBuf, relayAddrIPv4)
			addrBuf = append(addrBuf, ip4...)
		} else {
			addrBuf = append(addrBuf, relayAddrIPv6)
			addrBuf = append(addrBuf, ip.To16()...)
		}
	} else {
		addrBuf = append(addrBuf, relayAddrDomain, byte(len(host)))
		addrBuf = append(addrBuf, host...)
	}
	addrBuf = append(addrBuf, byte(port>>8), byte(port))
	feats = append(feats, encodeFeat(relayFeatAddr, addrBuf))

	cmd := byte(relayCmdConnect)
	netVal := uint16(relayNetworkTCPVal)
	if network == "udp" {
		cmd |= relayFlagUDP
		netVal = relayNetworkUDPVal
	}
	feats = append(feats, encodeFeat(relayFeatNetwork, []byte{byte(netVal >> 8), byte(netVal)}))

	totalLen := 0
	for _, f := range feats {
		totalLen += len(f)
	}
	hdr := []byte{relayV1, cmd, byte(totalLen >> 8), byte(totalLen)}
	if _, err := tlsConn.Write(hdr); err != nil {
		tlsConn.Close()
		return nil, 0, err
	}
	for _, f := range feats {
		if _, err := tlsConn.Write(f); err != nil {
			tlsConn.Close()
			return nil, 0, err
		}
	}

	// Because nodelay=true is enabled, GOST immediately writes the 4-byte response header!
	var respHdr [4]byte
	if _, err := io.ReadFull(tlsConn, respHdr[:]); err != nil {
		tlsConn.Close()
		return nil, 0, err
	}
	if respHdr[0] != relayV1 {
		tlsConn.Close()
		return nil, 0, fmt.Errorf("unexpected relay response version %d", respHdr[0])
	}
	featLen := int(respHdr[2])<<8 | int(respHdr[3])
	if featLen > 0 {
		if _, err := io.CopyN(io.Discard, tlsConn, int64(featLen)); err != nil {
			tlsConn.Close()
			return nil, 0, err
		}
	}
	if respHdr[1] != relayStatusOK {
		tlsConn.Close()
		return nil, respHdr[1], nil
	}
	return tlsConn, relayStatusOK, nil
}

func encodeFeat(typ byte, payload []byte) []byte {
	out := make([]byte, 3+len(payload))
	out[0] = typ
	out[1] = byte(len(payload) >> 8)
	out[2] = byte(len(payload))
	copy(out[3:], payload)
	return out
}

func dialHTTPConnectTLS(proxyAddr, username, password, target string) (net.Conn, int, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 4 * time.Second}, "tcp", proxyAddr, &tls.Config{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return nil, 0, err
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	req := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	if username != "" || password != "" {
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password)) + "\r\n"
	}
	req += "\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		c.Close()
		return nil, 0, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		c.Close()
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		c.Close()
		return nil, resp.StatusCode, nil
	}
	return c, resp.StatusCode, nil
}

func TestRealGostE2E(t *testing.T) {
	binPath := resolveTestGostBinary(t)

	lanIP, lanCIDR, hasLAN := findLocalPrivateIP()
	blockLoopback := true
	if !hasLAN {
		// Fallback on loopback-only CI hosts.
		lanIP = "127.0.0.2"
		lanCIDR = "127.0.0.2/32"
		blockLoopback = false
		t.Log("no non-loopback RFC1918 interface found; falling back to 127.0.0.2/32 for LAN echo tests")
	}

	tcpEchoAddr := startTCPEchoServer(t, lanIP)
	udpDNSAddr := startUDPMockDNS(t, lanIP)
	loopbackTarget := startTCPEchoServer(t, "127.0.0.1")

	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mgr.StartBackground(ctx)
	t.Cleanup(mgr.Shutdown)

	relayPort := freeTCPPort(t)
	httpPort := freeTCPPort(t)
	enabled := true
	mode := ModeTLS // Use ModeTLS first so our direct Go Relay v1 client tests without external smux dep
	host := "127.0.0.1"
	httpEnabled := true
	nodelay := true

	lanCIDRs := []string{lanCIDR}
	lanDomains := []string{"home.arpa"}
	bypassResolved := true
	_, err = mgr.UpdateConfig(ctx, ConfigPatch{
		Enabled:        &enabled,
		BinaryPath:     &binPath,
		Mode:           &mode,
		ListenHost:     &host,
		ListenPort:     &relayPort,
		NoDelay:        &nodelay,
		HTTPEnabled:    &httpEnabled,
		HTTPListenPort: &httpPort,
		ACL: &ACLPatch{
			CIDRs:          &lanCIDRs,
			Domains:        &lanDomains,
			BlockLoopback:  &blockLoopback,
			BypassResolved: &bypassResolved,
		},
	})
	if err != nil {
		t.Fatalf("UpdateConfig/start GOST failed: %v", err)
	}

	cred, err := mgr.CreateCredential(ctx, CredentialInput{Remark: "E2E Multi-Device"})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}

	status := mgr.Status(ctx)
	if status.State != RunStateRunning || !status.Certificate.Available {
		t.Fatalf("expected running GOST with valid cert, got %+v", status)
	}
	fp := status.Certificate.Fingerprint
	relayAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(relayPort))
	httpAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(httpPort))

	// 1. Whitelisted LAN TCP -> MUST SUCCEED.
	t.Run("AllowWhitelistedLANTCP", func(t *testing.T) {
		conn, code, err := dialGostRelayTLS(relayAddr, fp, cred.Username, cred.Password, "tcp", tcpEchoAddr)
		if err != nil || code != relayStatusOK {
			t.Fatalf("LAN TCP relay failed: code=0x%02x err=%v", code, err)
		}
		defer conn.Close()
		msg := []byte("hello-firegateway-lan-tcp")
		if _, err := conn.Write(msg); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(conn, got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("echo mismatch: got %q want %q", got, msg)
		}
	})

	// 2. Whitelisted LAN UDP DNS -> MUST SUCCEED over encrypted TLS tunnel.
	t.Run("AllowWhitelistedLANUDPDNS", func(t *testing.T) {
		conn, code, err := dialGostRelayTLS(relayAddr, fp, cred.Username, cred.Password, "udp", udpDNSAddr)
		if err != nil || code != relayStatusOK {
			t.Fatalf("LAN UDP relay failed: code=0x%02x err=%v", code, err)
		}
		defer conn.Close()
		query := []byte("dns-query-home-arpa")
		pkt := make([]byte, 2+len(query))
		binary.BigEndian.PutUint16(pkt[:2], uint16(len(query)))
		copy(pkt[2:], query)
		if _, err := conn.Write(pkt); err != nil {
			t.Fatal(err)
		}
		var rlen [2]byte
		if _, err := io.ReadFull(conn, rlen[:]); err != nil {
			t.Fatalf("read UDP relay reply len: %v", err)
		}
		reply := make([]byte, binary.BigEndian.Uint16(rlen[:]))
		if _, err := io.ReadFull(conn, reply); err != nil {
			t.Fatalf("read UDP relay reply body: %v", err)
		}
		if string(reply) != "DNS-OK:dns-query-home-arpa" {
			t.Fatalf("unexpected UDP DNS reply: %q", reply)
		}
	})

	// 3. Public IP -> MUST BE DENIED (StatusForbidden).
	t.Run("DenyPublicIP", func(t *testing.T) {
		_, code, err := dialGostRelayTLS(relayAddr, fp, cred.Username, cred.Password, "tcp", "1.1.1.1:443")
		if err != nil {
			t.Fatalf("unexpected transport error: %v", err)
		}
		if code != relayStatusForbid {
			t.Fatalf("SECURITY REDLINE: expected public IP 1.1.1.1:443 to be Forbidden (0x03), got 0x%02x", code)
		}
	})

	// 4. Public Domain -> MUST BE DENIED (StatusForbidden).
	t.Run("DenyPublicDomain", func(t *testing.T) {
		_, code, err := dialGostRelayTLS(relayAddr, fp, cred.Username, cred.Password, "tcp", "example.com:443")
		if err != nil {
			t.Fatalf("unexpected transport error: %v", err)
		}
		if code != relayStatusForbid {
			t.Fatalf("SECURITY REDLINE: expected public domain example.com:443 to be Forbidden (0x03), got 0x%02x", code)
		}
	})

	// 5. Loopback protection -> MUST BE DENIED when blockLoopback=true.
	if blockLoopback {
		t.Run("DenyLoopbackSSRF", func(t *testing.T) {
			_, code, err := dialGostRelayTLS(relayAddr, fp, cred.Username, cred.Password, "tcp", loopbackTarget)
			if err != nil {
				t.Fatalf("unexpected transport error: %v", err)
			}
			if code != relayStatusForbid {
				t.Fatalf("SECURITY REDLINE: expected loopback %s to be Forbidden (0x03), got 0x%02x", loopbackTarget, code)
			}
		})
	}

	// 6. Wrong credentials / unauthenticated probe -> NO 407 proxy banner!
	t.Run("RejectBadAuthWithout407", func(t *testing.T) {
		_, code, err := dialGostRelayTLS(relayAddr, fp, cred.Username, "wrong-password-123", "tcp", tcpEchoAddr)
		if err != nil {
			t.Fatalf("unexpected error on bad auth: %v", err)
		}
		if code != relayStatusUnauth {
			t.Fatalf("expected StatusUnauthorized (0x02), got 0x%02x", code)
		}

		// HTTP+TLS with bad/missing credentials must return 404 (probeResist), NEVER 407!
		_, httpCode, err := dialHTTPConnectTLS(httpAddr, "", "", tcpEchoAddr)
		if err != nil {
			t.Fatalf("http+tls probe error: %v", err)
		}
		if httpCode == http.StatusProxyAuthRequired {
			t.Fatalf("SECURITY REDLINE: http+tls returned 407 Proxy Authentication Required!")
		}
		if httpCode != http.StatusNotFound {
			t.Fatalf("expected probeResist 404 on unauthenticated http+tls, got %d", httpCode)
		}

		// HTTP+TLS with valid credentials -> LAN allowed (200), public IP denied (403).
		hc, okCode, err := dialHTTPConnectTLS(httpAddr, cred.Username, cred.Password, tcpEchoAddr)
		if err != nil || okCode != http.StatusOK {
			t.Fatalf("expected 200 on valid http+tls LAN connect, got %d err=%v", okCode, err)
		}
		_ = hc.Close()

		_, forbidCode, err := dialHTTPConnectTLS(httpAddr, cred.Username, cred.Password, "1.1.1.1:443")
		if err != nil || forbidCode != http.StatusForbidden {
			t.Fatalf("expected 403 on http+tls public IP, got %d err=%v", forbidCode, err)
		}
	})

	// 7. Multi-device concurrent same-credential access (PC + mobile FlClash).
	t.Run("ConcurrentMultiDeviceSameCredential", func(t *testing.T) {
		const clients = 10
		var wg sync.WaitGroup
		errs := make(chan error, clients)
		for i := range clients {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				conn, code, err := dialGostRelayTLS(relayAddr, fp, cred.Username, cred.Password, "tcp", tcpEchoAddr)
				if err != nil {
					errs <- fmt.Errorf("client %d dial: %w", id, err)
					return
				}
				defer conn.Close()
				if code != relayStatusOK {
					errs <- fmt.Errorf("client %d status=0x%02x", id, code)
					return
				}
				payload := []byte(fmt.Sprintf("device-%d-concurrent-stream", id))
				for round := range 3 {
					if _, err := conn.Write(payload); err != nil {
						errs <- fmt.Errorf("client %d round %d write: %w", id, round, err)
						return
					}
					got := make([]byte, len(payload))
					if _, err := io.ReadFull(conn, got); err != nil {
						errs <- fmt.Errorf("client %d round %d read: %w", id, round, err)
						return
					}
					if !bytes.Equal(got, payload) {
						errs <- fmt.Errorf("client %d mismatch", id)
						return
					}
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	})

	// 8. Live reload via password rotation + loopback API stats + mtls switch + persistence across restart.
	t.Run("ReloadStatsAndRestartPersistence", func(t *testing.T) {
		stNow := mgr.Status(ctx)
		if stNow.Stats == nil || stNow.Stats.TotalConns == 0 {
			t.Fatalf("expected non-zero live stats from loopback GOST API, got %+v", stNow.Stats)
		}

		rotated, err := mgr.RotateCredential(ctx, cred.ID, "")
		if err != nil {
			t.Fatalf("RotateCredential: %v", err)
		}
		// Old password must fail immediately after reload.
		_, oldCode, err := dialGostRelayTLS(relayAddr, fp, cred.Username, cred.Password, "tcp", tcpEchoAddr)
		if err != nil || oldCode != relayStatusUnauth {
			t.Fatalf("expected old password to be rejected after reload, got code=0x%02x err=%v", oldCode, err)
		}
		// New password must succeed immediately.
		conn, newCode, err := dialGostRelayTLS(relayAddr, fp, rotated.Username, rotated.Password, "tcp", tcpEchoAddr)
		if err != nil || newCode != relayStatusOK {
			t.Fatalf("expected rotated password to succeed, got code=0x%02x err=%v", newCode, err)
		}
		_ = conn.Close()

		// Switch to relay+mtls and confirm GOST starts & listens cleanly.
		mtlsMode := ModeMTLS
		if _, err := mgr.UpdateConfig(ctx, ConfigPatch{Mode: &mtlsMode}); err != nil {
			t.Fatalf("switch to mtls failed: %v", err)
		}
		if st := mgr.Status(ctx); st.State != RunStateRunning || st.Mode != ModeMTLS {
			t.Fatalf("expected running mtls after switch, got %+v", st)
		}
		// Switch back to tls so we can verify persistence + auto-start after full shutdown.
		tlsMode := ModeTLS
		if _, err := mgr.UpdateConfig(ctx, ConfigPatch{Mode: &tlsMode}); err != nil {
			t.Fatalf("switch back to tls failed: %v", err)
		}
		mgr.Shutdown()

		// Simulate gateway reboot: new Manager loads persisted state and auto-starts GOST asynchronously.
		mgr2, err := NewManager(dataDir, nil, nil)
		if err != nil {
			t.Fatalf("NewManager after reboot: %v", err)
		}
		mgr2.StartBackground(ctx)
		t.Cleanup(mgr2.Shutdown)

		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if mgr2.Status(ctx).State == RunStateRunning {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if st := mgr2.Status(ctx); st.State != RunStateRunning {
			t.Fatalf("expected auto-started GOST after restart to reach running state, got %+v", st)
		}

		conn2, code2, err := dialGostRelayTLS(relayAddr, fp, rotated.Username, rotated.Password, "tcp", tcpEchoAddr)
		if err != nil || code2 != relayStatusOK {
			t.Fatalf("expected auto-started GOST after restart to accept persisted credential, code=0x%02x err=%v", code2, err)
		}
		_ = conn2.Close()

		// Confirm logs do not leak passwords.
		for _, l := range mgr2.Logs(500) {
			if strings.Contains(l.Line, rotated.Password) || strings.Contains(l.Line, cred.Password) {
				t.Fatalf("password leaked into GOST logs: %s", l.Line)
			}
		}
	})
}
