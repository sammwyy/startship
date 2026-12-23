// Package setup holds the onboarding wizard's network detection,
// recommendations and the settings it writes.
package setup

import (
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sammwyy/startship/internal/config"
)

// Probes are the host lookups detection relies on; tests replace them.
type Probes struct {
	Interfaces func() ([]config.NetworkInterface, error)
	LookPath   func(string) (string, error)
	Processes  func() ([]string, error)
}

// SystemProbes inspects the current host.
func SystemProbes() Probes {
	return Probes{Interfaces: config.NetworkInterfaces, LookPath: exec.LookPath, Processes: processNames}
}

func processNames() ([]string, error) {
	paths, err := filepath.Glob("/proc/[0-9]*/comm")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(paths))
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil {
			names = append(names, strings.TrimSpace(string(b)))
		}
	}
	return names, nil
}

type InterfaceKind string

const (
	KindLoopback  InterfaceKind = "loopback"
	KindTailscale InterfaceKind = "tailscale"
	KindWireGuard InterfaceKind = "wireguard"
	KindVPN       InterfaceKind = "vpn"
	KindLAN       InterfaceKind = "lan"
	KindPublic    InterfaceKind = "public"
)

type Interface struct {
	Name      string        `json:"name"`
	Addresses []string      `json:"addresses"`
	Kind      InterfaceKind `json:"kind"`
}

// Network is what detection found on the host.
type Network struct {
	Interfaces         []Interface `json:"interfaces"`
	TailscaleCLI       bool        `json:"tailscale_cli"`
	CloudflaredCLI     bool        `json:"cloudflared_cli"`
	CloudflaredRunning bool        `json:"cloudflared_running"`
}

var (
	tailnetPrefix = netip.MustParsePrefix("100.64.0.0/10")
	ulaPrefix     = netip.MustParsePrefix("fc00::/7")
)

// Container and virtual bridges are never useful dashboard listeners.
var ignoredPrefixes = []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "cali", "lxc", "vxlan", "kube"}

func isPublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || tailnetPrefix.Contains(ip) || ulaPrefix.Contains(ip) {
		return false
	}
	return true
}

func hasTailnetAddr(addrs []string) bool {
	for _, a := range addrs {
		if ip, err := netip.ParseAddr(strings.Split(a, "%")[0]); err == nil && tailnetPrefix.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

func classify(iface config.NetworkInterface, tailscaleCLI bool) (InterfaceKind, bool) {
	name := strings.ToLower(iface.Name)
	for _, p := range ignoredPrefixes {
		if strings.HasPrefix(name, p) {
			return "", false
		}
	}
	switch {
	case iface.Loopback:
		return KindLoopback, true
	case strings.HasPrefix(name, "tailscale"):
		return KindTailscale, true
	case strings.HasPrefix(name, "wg"):
		return KindWireGuard, true
	case tailscaleCLI && hasTailnetAddr(iface.Addresses):
		return KindTailscale, true
	case strings.HasPrefix(name, "tun"), strings.HasPrefix(name, "tap"), strings.HasPrefix(name, "ppp"), strings.HasPrefix(name, "utun"), strings.HasPrefix(name, "zt"):
		return KindVPN, true
	}
	for _, a := range iface.Addresses {
		if ip, err := netip.ParseAddr(strings.Split(a, "%")[0]); err == nil && isPublicAddr(ip) {
			return KindPublic, true
		}
	}
	return KindLAN, true
}

// Detect inspects interfaces, VPN clients and tunnels. Missing probes and
// probe errors count as "not found" so the wizard always has an answer.
func Detect(p Probes) Network {
	var n Network
	has := func(bin string) bool {
		if p.LookPath == nil {
			return false
		}
		_, err := p.LookPath(bin)
		return err == nil
	}
	n.TailscaleCLI = has("tailscale")
	n.CloudflaredCLI = has("cloudflared")
	if p.Processes != nil {
		if names, err := p.Processes(); err == nil {
			for _, name := range names {
				if name == "cloudflared" {
					n.CloudflaredRunning = true
				}
			}
		}
	}
	if p.Interfaces != nil {
		if raw, err := p.Interfaces(); err == nil {
			for _, iface := range raw {
				if !iface.Up {
					continue
				}
				kind, ok := classify(iface, n.TailscaleCLI)
				if !ok {
					continue
				}
				n.Interfaces = append(n.Interfaces, Interface{Name: iface.Name, Addresses: append([]string{}, iface.Addresses...), Kind: kind})
			}
		}
	}
	rank := map[InterfaceKind]int{KindTailscale: 0, KindWireGuard: 1, KindVPN: 2, KindLAN: 3, KindPublic: 4, KindLoopback: 5}
	sort.SliceStable(n.Interfaces, func(i, j int) bool { return rank[n.Interfaces[i].Kind] < rank[n.Interfaces[j].Kind] })
	return n
}

func (n Network) of(kinds ...InterfaceKind) []Interface {
	var out []Interface
	for _, iface := range n.Interfaces {
		for _, k := range kinds {
			if iface.Kind == k {
				out = append(out, iface)
			}
		}
	}
	return out
}

// VPNInterfaces lists private overlay interfaces, Tailscale first.
func (n Network) VPNInterfaces() []Interface { return n.of(KindTailscale, KindWireGuard, KindVPN) }
func (n Network) LANInterfaces() []Interface { return n.of(KindLAN) }
func (n Network) PublicInterfaces() []Interface {
	return n.of(KindPublic)
}

// PublicURLSuggestion only uses addresses present on the host; it does not
// contact an outside service or assume a public address behind NAT.
func (n Network) PublicURLSuggestion() string {
	for _, iface := range n.PublicInterfaces() {
		for _, raw := range iface.Addresses {
			if ip, err := netip.ParseAddr(raw); err == nil && ip.Zone() == "" && isPublicAddr(ip) {
				if origin, err := config.NormalizePublicURL(ip.Unmap().String()); err == nil {
					return origin
				}
			}
		}
	}
	return ""
}
func (n Network) Tailscale() (Interface, bool) {
	if l := n.of(KindTailscale); len(l) > 0 {
		return l[0], true
	}
	return Interface{}, false
}
func (n Network) Cloudflared() bool { return n.CloudflaredCLI || n.CloudflaredRunning }

// Findings are short human-readable detection results.
func (n Network) Findings() []string {
	var out []string
	if ts, ok := n.Tailscale(); ok {
		out = append(out, "Tailscale on "+ts.Name+" ("+strings.Join(ts.Addresses, ", ")+")")
	} else if n.TailscaleCLI {
		out = append(out, "Tailscale CLI installed, but no tailnet interface is up")
	}
	for _, iface := range n.of(KindWireGuard) {
		out = append(out, "WireGuard on "+iface.Name+" ("+strings.Join(iface.Addresses, ", ")+")")
	}
	for _, iface := range n.of(KindVPN) {
		out = append(out, "VPN interface "+iface.Name+" ("+strings.Join(iface.Addresses, ", ")+")")
	}
	switch {
	case n.CloudflaredRunning:
		out = append(out, "Cloudflare Tunnel (cloudflared is running)")
	case n.CloudflaredCLI:
		out = append(out, "Cloudflare Tunnel client installed (cloudflared)")
	}
	for _, iface := range n.LANInterfaces() {
		out = append(out, "Private network on "+iface.Name+" ("+strings.Join(iface.Addresses, ", ")+")")
	}
	for _, iface := range n.PublicInterfaces() {
		out = append(out, "Public address on "+iface.Name+" ("+strings.Join(iface.Addresses, ", ")+")")
	}
	if len(out) == 0 {
		out = append(out, "Only loopback networking was found")
	}
	return out
}
