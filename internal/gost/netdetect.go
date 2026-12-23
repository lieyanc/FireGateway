package gost

import (
	"bufio"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// NetworkHints holds auto-detected LAN subnets, LAN DNS servers, and local
// search domains from the gateway host.
type NetworkHints struct {
	CIDRs      []string `json:"cidrs"`
	DNSServers []string `json:"dnsServers"`
	Domains    []string `json:"domains"`
}

var ignoredIfacePrefixes = []string{
	"lo",
	"docker",
	"veth",
	"br-",
	"virbr",
	"cni",
	"flannel",
	"kube",
	"wg",
	"tun",
	"tap",
	"utun",
	"tailscale",
	"zt",
	"podman",
}

// DetectNetwork inspects the host's active non-virtual interfaces and resolver
// configuration to suggest default LAN CIDRs, LAN DNS servers, and domain suffixes.
func DetectNetwork() NetworkHints {
	hints := NetworkHints{
		CIDRs:      detectLANCIDRs(),
		DNSServers: []string{},
		Domains:    []string{},
	}
	dns, doms := detectResolver([]string{"/etc/resolv.conf", "/run/systemd/resolve/resolv.conf"})
	hints.DNSServers = dns
	hints.Domains = doms
	return hints
}

func detectLANCIDRs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []string{}
	}
	seen := map[string]bool{}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isIgnoredInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipNet.IP)
			if !ok {
				continue
			}
			addr = addr.Unmap()
			ones, _ := ipNet.Mask.Size()
			if ones <= 0 {
				continue
			}
			prefix := netip.PrefixFrom(addr, ones).Masked()
			if !isWithinAny(prefix, privateRanges) {
				continue
			}
			s := prefix.String()
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)
	if out == nil {
		return []string{}
	}
	return out
}

func isIgnoredInterface(name string) bool {
	lower := strings.ToLower(name)
	for _, p := range ignoredIfacePrefixes {
		if lower == p || strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func detectResolver(paths []string) (dnsServers []string, domains []string) {
	seenDNS := map[string]bool{}
	seenDom := map[string]bool{}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			switch fields[0] {
			case "nameserver":
				addr, err := netip.ParseAddr(fields[1])
				if err != nil {
					continue
				}
				addr = addr.Unmap()
				if addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() {
					continue
				}
				pref := netip.PrefixFrom(addr, addr.BitLen())
				if !isWithinAny(pref, privateRanges) {
					continue
				}
				s := addr.String()
				if !seenDNS[s] {
					seenDNS[s] = true
					dnsServers = append(dnsServers, s)
				}
			case "search", "domain":
				for _, raw := range fields[1:] {
					d := normalizeDomainSuffix(raw)
					if d == "" || d == "localhost" || !validDomainSuffix(d) {
						continue
					}
					if !seenDom[d] {
						seenDom[d] = true
						domains = append(domains, d)
					}
				}
			}
		}
		_ = f.Close()
		// If the primary resolv.conf already yielded private LAN DNS, don't
		// duplicate from systemd-resolved's fallback file.
		if len(dnsServers) > 0 {
			break
		}
	}
	if dnsServers == nil {
		dnsServers = []string{}
	}
	if domains == nil {
		domains = []string{}
	}
	return dnsServers, domains
}
