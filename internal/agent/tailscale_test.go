package agent

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestParseTailnetRequiresRunningDaemonAndInterface(t *testing.T) {
	status := []byte(`{"BackendState":"Running","Self":{"DNSName":"control.test.ts.net.","TailscaleIPs":["100.80.1.8","fd7a:115c:a1e0::1"]}}`)
	addr := &net.IPNet{IP: net.ParseIP("100.80.1.8"), Mask: net.CIDRMask(32, 32)}
	if got, err := parseTailnet(status, []net.Addr{addr}); err != nil || got.IP != "100.80.1.8" || got.DNS != "control.test.ts.net" {
		t.Fatal("did not detect matching interface", got, err)
	}
	for _, raw := range [][]byte{status, []byte(`{"BackendState":"Stopped"}`), nil} {
		if _, err := parseTailnet(raw, nil); !errors.Is(err, ErrTailscaleUnavailable) {
			t.Fatal("accepted Tailscale without its interface")
		}
	}
	t.Setenv("/home/ubuntu/repos/startship", t.TempDir())
	if conn, err := tailnetDial(context.Background(), "tcp", "public.example:443", "100.80.1.8"); conn != nil || !errors.Is(err, ErrTailscaleUnavailable) {
		t.Fatal("worker dial did not fail closed with no tailscaled")
	}
}
