package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os/exec"
	"strings"
	"time"
)

var tailscaleV4 = netip.MustParsePrefix("100.64.0.0/10")
var ErrTailscaleUnavailable = errors.New("Tailscale is unavailable: tailscaled must be running with an IPv4 address on tailscale0")

type Tailnet struct {
	IP  string `json:"ip"`
	DNS string `json:"dns,omitempty"`
}

func IsTailnetIP(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	return err == nil && tailscaleV4.Contains(addr)
}

func ListenTailnet(ctx context.Context, addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: bindTailnetInterface}
	return lc.Listen(ctx, "tcp4", addr)
}

func DetectTailnet(ctx context.Context) (Tailnet, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "tailscale", "status", "--json").Output()
	if err != nil {
		return Tailnet{}, ErrTailscaleUnavailable
	}
	iface, err := net.InterfaceByName("tailscale0")
	if err != nil || iface.Flags&net.FlagUp == 0 {
		return Tailnet{}, ErrTailscaleUnavailable
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return Tailnet{}, ErrTailscaleUnavailable
	}
	return parseTailnet(raw, addrs)
}

func parseTailnet(raw []byte, addrs []net.Addr) (Tailnet, error) {
	var status struct {
		BackendState string
		Self         struct {
			DNSName      string
			TailscaleIPs []string
		}
	}
	if json.Unmarshal(raw, &status) == nil && status.BackendState == "Running" {
		for _, ip := range status.Self.TailscaleIPs {
			for _, addr := range addrs {
				if host, _, _ := strings.Cut(addr.String(), "/"); host == ip && IsTailnetIP(ip) {
					return Tailnet{IP: ip, DNS: strings.TrimSuffix(status.Self.DNSName, ".")}, nil
				}
			}
		}
	}
	return Tailnet{}, ErrTailscaleUnavailable
}

func tailnetDial(ctx context.Context, _, address, peer string) (net.Conn, error) {
	if !IsTailnetIP(peer) {
		return nil, errors.New("invalid Tailscale controller address")
	}
	local, err := DetectTailnet(ctx)
	if err != nil {
		return nil, err
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(local.IP)}, Control: bindTailnetInterface}
	return dialer.DialContext(ctx, "tcp4", net.JoinHostPort(peer, port))
}
