package ha

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lieyanc/FireGateway/internal/config"
)

// Protocol 5 replaces the single configuration writer with ledgers that
// both nodes write and merge; the traffic owner is exchanged in heartbeats.
const Protocol = 5

const PeerTimeout = 8 * time.Second
const RouterTimeout = 8 * time.Second
const peerBodyLimit = 8 << 20

// PeerState is what a node tells its peer in every heartbeat.
type PeerState struct {
	NodeID string `json:"nodeId"`
	// Digest identifies the node's ledger entries; equal digests mean the
	// nodes hold the same shared state.
	Digest   string `json:"digest"`
	Checksum string `json:"checksum"`
	Revision int64  `json:"revision"`
	// Ready reports whether every active rule of this node is bound.
	Ready   bool    `json:"ready"`
	Serving bool    `json:"serving"`
	Traffic Traffic `json:"traffic"`
	// Usage is the node's own traffic count per tenant for quota checks.
	Usage map[string]config.TenantUsage `json:"usage,omitempty"`
}
type PeerRequest struct {
	Protocol  int    `json:"protocol"`
	ClusterID string `json:"clusterId"`
	NodeID    string `json:"nodeId"`
	Receiver  string `json:"receiver"`
	Topology  string `json:"topology"`
	Method    string `json:"method"`
	// State is the sender's own state.
	State   *PeerState       `json:"state,omitempty"`
	Entries map[string]Entry `json:"entries,omitempty"`
}
type PeerResponse struct {
	Protocol int              `json:"protocol"`
	NodeID   string           `json:"nodeId"`
	Error    string           `json:"error,omitempty"`
	Code     string           `json:"code,omitempty"`
	State    *PeerState       `json:"state,omitempty"`
	Entries  map[string]Entry `json:"entries,omitempty"`
}
type PeerAPI interface {
	Call(context.Context, string, PeerRequest) (PeerResponse, error)
}

// Protocol/auth/config failures do not prove a machine has gone offline.
type PeerFault struct{ Message string }

func (e *PeerFault) Error() string { return e.Message }

type PeerClient struct {
	cfg  config.ClusterConfig
	node string
	http *http.Client
}

func secureHTTP(ca string, timeout time.Duration) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		b, err := os.ReadFile(ca)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(b) {
			return nil, errors.New("CA file has no certificates")
		}
		t.TLSClientConfig.RootCAs = pool
	}
	return &http.Client{Transport: t, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// NewPeerClient dials the peer's private node port with this node's
// certificate.
func NewPeerClient(cfg config.ClusterConfig, node string) (*PeerClient, error) {
	_, tlsCfg, err := peerTLS(cfg.PeerToken, cfg.ID, node, cfg.Address, cfg.PeerID)
	if err != nil {
		return nil, err
	}
	t := &http.Transport{
		TLSClientConfig:     tlsCfg,
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        2,
		IdleConnTimeout:     time.Minute,
		TLSHandshakeTimeout: 3 * time.Second,
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
	}
	return &PeerClient{cfg: cfg, node: node, http: &http.Client{Transport: t, Timeout: PeerTimeout}}, nil
}

func (p *PeerClient) Close() { p.http.CloseIdleConnections() }

// topology digests the settings both nodes must agree on.
func topology(cfg config.ClusterConfig, node string) string {
	v := struct {
		Mode, Primary, Router string
		Nodes                 map[string]string
		Redirects             []string
		PeerPort              int
	}{Mode: cfg.Mode, Nodes: map[string]string{node: cfg.Address, cfg.PeerID: cfg.PeerAddress}, PeerPort: cfg.PeerPort}
	if cfg.Failover() {
		v.Primary, v.Router, v.Redirects = cfg.Primary, cfg.RouterURL, cfg.Redirects
	}
	b, _ := json.Marshal(v)
	return digestOf(b)
}
func (p *PeerClient) Call(ctx context.Context, method string, req PeerRequest) (PeerResponse, error) {
	req.Protocol = Protocol
	req.ClusterID = p.cfg.ID
	req.NodeID = p.node
	req.Receiver = p.cfg.PeerID
	req.Topology = topology(p.cfg, p.node)
	req.Method = method
	b, err := json.Marshal(req)
	if err != nil {
		return PeerResponse{}, err
	}
	address := "https://" + peerEndpoint(p.cfg.PeerAddress, p.cfg.PeerPort) + "/v1"
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(b))
	if err != nil {
		return PeerResponse{}, err
	}
	hr.Header.Set("Content-Type", "application/json")
	res, err := p.http.Do(hr)
	if err != nil {
		return PeerResponse{}, peerFailure(err)
	}
	defer res.Body.Close()
	// Past the handshake only the peer itself can answer, so any malformed
	// reply is a configuration or version fault, never a sign of an outage.
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 256))
		if text := strings.TrimSpace(string(msg)); text != "" {
			return PeerResponse{}, &PeerFault{fmt.Sprintf("peer HTTP status %d: %s", res.StatusCode, text)}
		}
		return PeerResponse{}, &PeerFault{fmt.Sprintf("peer HTTP status %d", res.StatusCode)}
	}
	var out PeerResponse
	if err = json.NewDecoder(io.LimitReader(res.Body, peerBodyLimit)).Decode(&out); err != nil {
		if ctx.Err() != nil {
			return out, fmt.Errorf("peer connection failed: %w", err)
		}
		return out, &PeerFault{"invalid peer response"}
	}
	if out.Protocol != Protocol || out.NodeID != p.cfg.PeerID {
		return out, &PeerFault{fmt.Sprintf("peer identity or protocol mismatch (peer protocol %d, want %d); run the same release on both nodes", out.Protocol, Protocol)}
	}
	if out.Error != "" {
		if out.Code == "refused" {
			return out, &RefusedError{out.Error}
		}
		return out, &PeerFault{out.Error}
	}
	return out, nil
}

// RefusedError is a request the peer understood and declined, e.g. a
// switchover to a peer that is not ready.
type RefusedError struct{ Message string }

func (e *RefusedError) Error() string { return e.Message }

// Listen serves the node link on this node's LAN address. Call it before Run.
func (c *Controller) Listen() error {
	server, _, err := peerTLS(c.cfg.PeerToken, c.cfg.ID, c.node, c.cfg.Address, c.cfg.PeerID)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", peerEndpoint(c.cfg.Address, c.cfg.PeerPort))
	if err != nil {
		return fmt.Errorf("node link: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("POST /v1", c.peerHandler())
	srv := &http.Server{Handler: mux, TLSConfig: server, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: PeerTimeout, WriteTimeout: 2 * PeerTimeout, IdleTimeout: time.Minute, ErrorLog: log.New(io.Discard, "", 0)}
	c.server = srv
	go func() { _ = srv.Serve(tls.NewListener(ln, server)) }()
	return nil
}

func (c *Controller) peerHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		var req PeerRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, peerBodyLimit))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "invalid node request", 400)
			return
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			http.Error(w, "invalid trailing JSON", 400)
			return
		}
		if req.Protocol != Protocol {
			http.Error(w, fmt.Sprintf("peer protocol %d is not supported (want %d); run the same release on both nodes", req.Protocol, Protocol), 400)
			return
		}
		if req.ClusterID != c.cfg.ID || req.NodeID != c.cfg.PeerID || req.Receiver != c.node || req.Topology != topology(c.cfg, c.node) {
			http.Error(w, "node identity or pair topology mismatch", 403)
			return
		}
		out := PeerResponse{Protocol: Protocol, NodeID: c.node}
		var err error
		switch req.Method {
		case "heartbeat":
			// A connection test from the management API sends no state.
			if req.State != nil {
				c.hear(*req.State)
			}
			st := c.peerState()
			out.State = &st
		case "sync":
			// The answer may be lost, so this node cannot know that the
			// peer received its entries.
			if err = c.merge(req.Entries, time.Time{}); err == nil {
				st := c.peerState()
				out.State = &st
				out.Entries = c.ledger.Entries()
			}
		case "claim":
			err = c.becomeOwner()
		default:
			err = errors.New("unknown node method")
		}
		if err != nil {
			out.Error = err.Error()
			out.Code = "invalid"
			var refused *RefusedError
			if errors.As(err, &refused) {
				out.Code = "refused"
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
}
