package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/store"
)

func TestJoinInvitationPinnedAndSingleUse(t *testing.T) {
	a := testServer(t)
	a.agents = &nodeTransport{}
	ca, err := agent.OpenAuthority(a.data)
	if err != nil {
		t.Fatal(err)
	}
	a.agents.authority.Store(ca)
	var transportLog bytes.Buffer
	logger := log.New(&transportLog, "", 0)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.Printf("%s %s", r.Method, r.URL.RequestURI())
		a.nodeTransportAPI(w, r)
	}))
	srv.TLS, err = ca.ServerTLS("127.0.0.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "https://" + srv.Listener.Addr().String()
	a.agents.listener.Store(&agentListener{endpoint: endpoint})
	srv.StartTLS()
	defer srv.Close()
	now := time.Now()
	rec := httptest.NewRecorder()
	a.planNode(rec, httptest.NewRequest("POST", "/api/system/nodes/invitations", strings.NewReader(`{"name":"Worker"}`)), "", true)
	var invitation struct {
		Command    string
		Invitation string
	}
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &invitation) != nil || invitation.Invitation == "" {
		t.Fatalf("planning status: %d", rec.Code)
	}
	claims, valid := verifyJoin(ca, invitation.Invitation, endpoint, "", now)
	if !valid || strings.Contains(invitation.Command, invitation.Invitation) ||
		!strings.Contains(invitation.Command, agent.Digest(workerInstaller)) ||
		!strings.Contains(invitation.Command, agent.Digest(ca.PEM())) {
		t.Fatal("command or invitation is not properly pinned")
	}
	for _, c := range []struct {
		token, url, ip string
		now            time.Time
	}{
		{"X" + invitation.Invitation, endpoint, "", now},
		{invitation.Invitation, endpoint + "0", "", now},
		{invitation.Invitation, endpoint, "100.64.0.1", now},
		{invitation.Invitation, endpoint, "", now.Add(6 * time.Minute)},
	} {
		if _, ok := verifyJoin(ca, c.token, c.url, c.ip, c.now); ok {
			t.Fatal("accepted a tampered, expired, or mismatched invitation")
		}
	}
	identityDir := t.TempDir()
	cafile := filepath.Join(identityDir, "ca.pem")
	if err := os.WriteFile(cafile, ca.PEM(), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(write, invitation.Invitation); err != nil {
			t.Fatal(err)
		}
		write.Close()
		dir := identityDir
		if i != 0 {
			dir = t.TempDir()
		}
		err = agent.Join(context.Background(), dir, endpoint, cafile, "", read)
		read.Close()
		if i == 0 && err != nil {
			t.Fatal(err)
		}
		if i != 0 && (err == nil || strings.Contains(err.Error(), invitation.Invitation)) {
			t.Fatal("replay accepted or error contained invitation")
		}
	}
	data, err := os.ReadFile(filepath.Join(identityDir, "identity.json"))
	if err != nil || bytes.Contains(data, []byte(invitation.Invitation)) {
		t.Fatal("worker identity missing or contains credential")
	}
	if err := a.store.Tx(func(tx *store.Tx) error {
		n, err := tx.Node(claims.Node)
		if err == nil && (n.State != "offline" || n.Fingerprint == "") {
			t.Fatal("planned node did not enroll")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.PEM())
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	res, err := client.Get(endpoint + "/join/installer")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Equal(raw, workerInstaller) {
		t.Fatal("controller did not serve the verified installer")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(agent.CertificateRequest{Token: invitation.Invitation, CSR: csr})
	res, err = client.Post(endpoint+"/enroll", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("signed invitation accepted by manual endpoint: %d", res.StatusCode)
	}
	srv.Close()
	if !strings.Contains(transportLog.String(), "POST /join/enroll\n") || bytes.Contains(transportLog.Bytes(), []byte(invitation.Invitation)) {
		t.Fatal("join request did not use the enrollment route, or leaked the invitation in its URL")
	}
}

func TestAgentListenerFailClosedAndLive(t *testing.T) {
	s := agentListenerSettings{Enabled: true, TailscaleOnly: true, Addr: "0.0.0.0:8443", URL: "https://control.test.ts.net:8443"}
	addr, _, _, _, err := s.resolve(agent.Tailnet{})
	if err != agent.ErrTailscaleUnavailable || addr != "" {
		t.Fatal("missing Tailscale did not fail closed")
	}
	tailnet := agent.Tailnet{IP: "100.80.0.8", DNS: "control.test.ts.net"}
	addr, endpoint, peer, _, err := s.resolve(tailnet)
	if err != nil || addr != "100.80.0.8:8443" || peer != tailnet.IP || endpoint != s.URL {
		t.Fatal("listener did not bind only to detected Tailscale address")
	}
	s.URL = "https://public.example:8443"
	if _, _, _, _, err := s.resolve(tailnet); err == nil {
		t.Fatal("public endpoint accepted in Tailscale-only mode")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "startship.toml")
	a := &Server{data: dir, agents: &nodeTransport{configPath: path}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bind := listener.Addr().String()
	listener.Close()
	s = agentListenerSettings{Enabled: true, Addr: bind, URL: "https://" + bind}
	if err := a.applyAgentListener(s, agent.Tailnet{}, true); err != nil || !a.agents.available() {
		t.Fatal("enable listener", err)
	}
	first := a.agents.listener.Load()
	s.URL = "https://localhost"
	if err := a.applyAgentListener(s, agent.Tailnet{}, true); err != nil || a.agents.listener.Load().server != first.server {
		t.Fatal("same-address settings did not update live", err)
	}
	s.Enabled = false
	if err := a.applyAgentListener(s, agent.Tailnet{}, true); err != nil || a.agents.available() {
		t.Fatal("listener did not disable", err)
	}
	t.Setenv("STARTSHIP_AGENT_ENABLED", "true")
	t.Setenv("STARTSHIP_AGENT_URL", "https://should-not-win.example")
	d, err := config.Load([]string{"--config", path}, io.Discard)
	if err != nil || d.AgentEnabled || d.AgentURL != s.URL || d.AgentAddr != bind {
		t.Fatal("persisted agent settings did not override environment", err)
	}
}
