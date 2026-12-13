package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/config"
)

type agentListenerSettings struct {
	Enabled       bool   `json:"enabled"`
	Addr          string `json:"addr"`
	URL           string `json:"url"`
	TailscaleOnly bool   `json:"tailscale_only"`
}

type agentListener struct {
	addr, endpoint, peer string
	tls                  *tls.Config
	server               *http.Server
}

func (t *nodeTransport) endpoint() (string, string) {
	if t == nil {
		return "", ""
	}
	if l := t.listener.Load(); l != nil {
		return l.endpoint, l.peer
	}
	return "", ""
}

func (t *nodeTransport) available() bool {
	if t == nil {
		return false
	}
	return t.listener.Load() != nil
}

func (a *Server) initNodeTransport(ctx context.Context, d config.Daemon) {
	a.agents = &nodeTransport{configPath: d.ConfigPath, settings: agentListenerSettings{
		Enabled: d.AgentEnabled, Addr: d.AgentAddr, URL: d.AgentURL, TailscaleOnly: d.AgentTailscaleOnly,
	}}
	if d.AgentEnabled {
		tailnet, _ := detectAgentTailnet(ctx, d.AgentTailscaleOnly)
		if err := a.applyAgentListener(a.agents.settings, tailnet, false); err != nil {
			log.Printf("Agent listener did not start: %v", err)
		}
	}
	go a.watchNodes(ctx)
}

func detectAgentTailnet(ctx context.Context, enabled bool) (agent.Tailnet, error) {
	if !enabled {
		return agent.Tailnet{}, nil
	}
	return agent.DetectTailnet(ctx)
}

func (a *Server) stopNodeTransport() {
	if a.agents != nil {
		if l := a.agents.listener.Swap(nil); l != nil {
			l.server.Close()
		}
	}
}

func (s agentListenerSettings) resolve(tailnet agent.Tailnet) (addr, endpoint, peer, host string, err error) {
	if err := config.ValidateListen(s.Addr); err != nil {
		return "", "", "", "", err
	}
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" {
		return "", "", "", "", errors.New("advertised URL must be a bare HTTPS URL")
	}
	if u.Port() != "" {
		if n, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || n == 0 {
			return "", "", "", "", errors.New("invalid advertised port")
		}
	}
	addr, endpoint, host = s.Addr, u.String(), u.Hostname()
	if s.TailscaleOnly {
		if !agent.IsTailnetIP(tailnet.IP) {
			return "", "", "", "", agent.ErrTailscaleUnavailable
		}
		_, port, err := net.SplitHostPort(s.Addr)
		if err != nil {
			return "", "", "", "", errors.New("bind address must include a port")
		}
		advertisedPort := u.Port()
		if advertisedPort == "" {
			advertisedPort = "443"
		}
		if port != advertisedPort || (host != tailnet.IP && host != tailnet.DNS) {
			return "", "", "", "", errors.New("advertise the detected Tailscale IP or MagicDNS name on the listener port")
		}
		addr, peer = net.JoinHostPort(tailnet.IP, port), tailnet.IP
	}
	return
}

func (a *Server) applyAgentListener(s agentListenerSettings, tailnet agent.Tailnet, persist bool) error {
	t := a.agents
	prev := t.listener.Load()
	var next *agentListener
	var bound net.Listener
	if s.Enabled {
		addr, endpoint, peer, host, err := s.resolve(tailnet)
		if err != nil {
			return err
		}
		ca := t.authority.Load()
		if ca == nil {
			dir := filepath.Join(a.data, "agents")
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
			ca, err = agent.OpenAuthority(dir)
			if err != nil {
				return err
			}
			t.authority.Store(ca)
		}
		cfg, err := ca.ServerTLS(host, time.Now())
		if err != nil {
			return err
		}
		if prev == nil || prev.addr != addr {
			if peer != "" {
				bound, err = agent.ListenTailnet(context.Background(), addr)
			} else {
				bound, err = net.Listen("tcp", addr)
			}
			if err != nil {
				return err
			}
		} else if (prev.peer != "") != (peer != "") {
			return errors.New("disable the listener before changing network mode on the same bind address")
		}
		next = &agentListener{addr: addr, endpoint: endpoint, peer: peer, tls: cfg}
		if bound == nil {
			next.server = prev.server
		} else {
			next.server = &http.Server{
				ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute,
				IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16 << 10,
				TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
					current := t.listener.Load()
					if current == nil || current.server != next.server {
						return nil, errors.New("agent listener disabled")
					}
					return current.tls, nil
				}},
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					current := t.listener.Load()
					if current == nil || current.server != next.server {
						fail(w, 503, "agent listener disabled")
						return
					}
					a.nodeTransportAPI(w, r)
				}),
			}
		}
	}
	if persist {
		err := config.EditSettings(t.configPath, map[string][]string{
			"agent_enabled": {strconv.FormatBool(s.Enabled)}, "agent_addr": {s.Addr},
			"agent_url": {s.URL}, "agent_tailscale_only": {strconv.FormatBool(s.TailscaleOnly)},
		})
		if err != nil {
			if bound != nil {
				bound.Close()
			}
			return err
		}
	}
	t.settings = s
	t.listener.Store(next)
	if prev != nil && (next == nil || prev.server != next.server) {
		prev.server.Close()
		t.tunnels.mu.Lock()
		for _, tunnel := range t.tunnels.pending {
			tunnel.cancel()
		}
		t.tunnels.mu.Unlock()
	}
	if bound != nil {
		go func() {
			if err := next.server.ServeTLS(bound, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.listener.CompareAndSwap(next, nil)
				log.Printf("Agent listener stopped: %v", err)
			}
		}()
	}
	return nil
}

func (a *Server) agentListenerAPI(w http.ResponseWriter, r *http.Request) {
	t := a.agents
	if t == nil {
		fail(w, 409, "agent listener configuration unavailable")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		fail(w, 405, "method not allowed")
		return
	}
	tailnet, _ := agent.DetectTailnet(r.Context())
	t.mu.Lock()
	defer t.mu.Unlock()
	if r.Method == http.MethodPut {
		var input agentListenerSettings
		if decode(w, r, &input) != nil {
			fail(w, 400, "invalid agent listener configuration")
			return
		}
		if err := a.applyAgentListener(input, tailnet, true); err != nil {
			fail(w, 409, err.Error())
			return
		}
		a.publishNodes()
	}
	reply(w, 200, struct {
		agentListenerSettings
		Tailnet agent.Tailnet `json:"tailscale"`
		Active  bool          `json:"active"`
	}{t.settings, tailnet, t.listener.Load() != nil})
}
