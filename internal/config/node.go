package config

import (
	"encoding/json"
	"net/netip"
	"net/url"
	"regexp"
)

// NodeConfig is private to this machine and is never included in a RuleSet.
type NodeConfig struct {
	ID string `json:"id"`
	// RuleOverrides holds the per-rule address overrides of earlier releases.
	// They no longer apply; aliases replace them. The entries are kept, and
	// reported, until an administrator clears them.
	RuleOverrides map[RuleID]json.RawMessage `json:"ruleOverrides,omitempty"`
}

// Cluster modes: in failover mode the router's DNAT destination picks the
// one node that forwards, in active mode both nodes forward all the time.
const (
	ModeFailover = "failover"
	ModeActive   = "active"
)

// ClusterConfig is read at startup. Credentials and TLS files remain node-local.
type ClusterConfig struct {
	ID        string `json:"id"`
	PeerID    string `json:"peerId"`
	PeerToken string `json:"peerToken"`
	// PeerPort is the private node-to-node port. Each node listens on its own
	// LAN Address and dials PeerAddress, so the link bypasses the management
	// API and any reverse proxy in front of it.
	PeerPort int    `json:"peerPort"`
	Mode     string `json:"mode"`
	// Primary is the node that takes the router's ingress in failover mode
	// while the router points at neither node. Traffic stays where it is
	// after a takeover; switching back is a manual step.
	Primary string `json:"primary"`
	// InitialWriter is the predecessor of Primary, read from older files.
	InitialWriter string   `json:"initialWriter,omitempty"`
	Address       string   `json:"address"`
	PeerAddress   string   `json:"peerAddress"`
	RouterURL     string   `json:"routerUrl"`
	Username      string   `json:"username"`
	Password      string   `json:"password"`
	CAFile        string   `json:"caFile,omitempty"`
	Redirects     []string `json:"redirects"`
	PollInterval  int      `json:"pollInterval"`
	FailoverAfter int      `json:"failoverAfter"`
}

func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Scheme == "https" || u.Scheme == "http")
}

// Failover reports whether the cluster switches the router between nodes.
func (cc *ClusterConfig) Failover() bool { return cc.Mode != ModeActive }

// upgrade carries settings of older releases over to their replacements.
func (cc *ClusterConfig) upgrade() {
	if cc.Primary == "" {
		cc.Primary = cc.InitialWriter
	}
	cc.InitialWriter = ""
	if cc.Mode == "" {
		cc.Mode = ModeFailover
	}
}

func (c *Config) ValidateNode() error {
	if c.Node.ID != "" {
		if err := ValidateID(RuleID(c.Node.ID)); err != nil {
			return &FieldError{"node.id", err.Error()}
		}
	}
	cc := c.Cluster
	if cc == nil {
		return nil
	}
	if c.Node.ID == "" {
		return &FieldError{"node.id", "required in cluster mode"}
	}
	if err := ValidateID(RuleID(cc.ID)); err != nil {
		return &FieldError{"cluster.id", err.Error()}
	}
	if !c.API.Enabled {
		return &FieldError{"api.enabled", "node replication requires the management API"}
	}
	if cc.PeerID == c.Node.ID || ValidateID(RuleID(cc.PeerID)) != nil {
		return &FieldError{"cluster.peerId", "requires a distinct peer node ID"}
	}
	if cc.Mode != ModeFailover && cc.Mode != ModeActive {
		return &FieldError{"cluster.mode", "must be failover or active"}
	}
	if !validPort(cc.PeerPort) || cc.PeerPort == c.API.Port {
		return &FieldError{"cluster.peerPort", "use a port 1-65535 that differs from the management API port"}
	}
	if len(cc.PeerToken) < 32 {
		return &FieldError{"cluster.peerToken", "use a shared random token of at least 32 characters"}
	}
	for field, address := range map[string]string{"address": cc.Address, "peerAddress": cc.PeerAddress} {
		ip, err := netip.ParseAddr(address)
		if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() {
			return &FieldError{"cluster." + field, "requires a unicast LAN IPv4 address"}
		}
	}
	if cc.Address == cc.PeerAddress {
		return &FieldError{"cluster.peerAddress", "node addresses must differ"}
	}
	if cc.PollInterval < 1 || cc.PollInterval > 5 {
		return &FieldError{"cluster.pollInterval", "must be between 1 and 5 seconds"}
	}
	if !cc.Failover() {
		return nil
	}
	if cc.Primary != c.Node.ID && cc.Primary != cc.PeerID {
		return &FieldError{"cluster.primary", "must name one member of the pair"}
	}
	if !validEndpoint(cc.RouterURL) {
		return &FieldError{"cluster.routerUrl", "use an http(s) ubus endpoint without embedded credentials"}
	}
	if cc.Username == "" || cc.Password == "" {
		return &FieldError{"cluster.username", "router credentials are required"}
	}
	if cc.FailoverAfter < 10 || cc.FailoverAfter > 300 || cc.FailoverAfter < 3*cc.PollInterval {
		return &FieldError{"cluster.failoverAfter", "must be 10–300 seconds and at least three polling intervals"}
	}
	if len(cc.Redirects) == 0 {
		return &FieldError{"cluster.redirects", "specify existing named DNAT redirects"}
	}
	seen := map[string]bool{}
	for _, name := range cc.Redirects {
		if !redirectName.MatchString(name) || seen[name] {
			return &FieldError{"cluster.redirects", "use unique stable UCI section names"}
		}
		seen[name] = true
	}
	return nil
}

var redirectName = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)
