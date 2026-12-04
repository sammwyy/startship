package server

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

const nodeStaleAfter = 25 * time.Second
const nodeOfflineAfter = time.Minute

type nodeTransport struct {
	url      string
	ca       *agent.Authority
	payloads sync.Map
	tunnels  nodeTunnels
	archives sync.Map
}

func (a *Server) startNodeTransport(ctx context.Context, listenAddr, publicURL string) (*http.Server, error) {
	if listenAddr == "" && publicURL == "" {
		return nil, nil
	}
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" || listenAddr == "" {
		return nil, errors.New("STARTSHIP_AGENT_ADDR and a bare HTTPS STARTSHIP_AGENT_URL are both required")
	}
	dir := filepath.Join(a.data, "agents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	ca, err := agent.OpenAuthority(dir)
	if err != nil {
		return nil, err
	}
	tlsConfig, err := ca.ServerTLS(u.Hostname(), time.Now())
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen for Startship agents: %w", err)
	}
	a.agents = &nodeTransport{url: publicURL, ca: ca}
	srv := &http.Server{
		Handler: http.HandlerFunc(a.nodeTransportAPI), TLSConfig: tlsConfig,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
		IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	go srv.ServeTLS(l, "", "")
	go a.watchNodes(ctx)
	return srv, nil
}

func (a *Server) watchNodes(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			var changed bool
			if err := a.store.Tx(func(tx *store.Tx) error {
				var err error
				changed, err = tx.ExpireNodes(now.Add(-nodeStaleAfter).Unix(), now.Add(-nodeOfflineAfter).Unix())
				return err
			}); err == nil && changed {
				a.publishNodes()
			}
			a.reconcileRemoteDeployments()
		}
	}
}

func authenticatedNode(tx *store.Tx, cert *x509.Certificate) (store.Node, bool) {
	node, err := tx.Node(cert.Subject.CommonName)
	return node, err == nil && node.Kind == "agent" && node.State != "revoked" && node.State != "planned" &&
		cert.NotAfter.After(time.Now()) && node.Fingerprint == agent.Digest(cert.RawSubjectPublicKeyInfo)
}

func (a *Server) nodeTransportAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/tunnel/") {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
			fail(w, 401, "node certificate required")
			return
		}
		a.connectNodeTunnel(w, r, r.TLS.PeerCertificates[0], r.URL.Path[len("/tunnel/"):])
		return
	}
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	if r.URL.Path == "/enroll" {
		a.enrollAgent(w, r)
		return
	}
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		fail(w, 401, "node certificate required")
		return
	}
	cert := r.TLS.PeerCertificates[0]
	if id, ok := strings.CutPrefix(r.URL.Path, "/volume-archive/"); ok {
		a.serveVolumeArchive(w, r, cert, id)
		return
	}
	switch r.URL.Path {
	case "/renew":
		a.renewAgent(w, r, cert)
	case "/heartbeat":
		a.observeAgent(w, r, cert)
	case "/inventory":
		a.observeNodeInventory(w, r, cert)
	case "/work":
		a.nodeWork(w, r, cert)
	case "/result":
		a.nodeResult(w, r, cert)
	case "/tunnels":
		a.pendingNodeTunnel(w, r, cert)
	default:
		fail(w, 404, "not found")
	}
}

var errNodeAuth = errors.New("node authentication failed")

func (a *Server) enrollAgent(w http.ResponseWriter, r *http.Request) {
	var req agent.CertificateRequest
	if r.TLS == nil || agent.Decode(w, r, &req) != nil || !agent.ValidID(req.Token) || len(req.CSR) > 4096 {
		fail(w, 400, "invalid enrollment request")
		return
	}
	now := time.Now()
	digest := agent.Digest([]byte(req.Token))
	var response agent.CertificateResponse
	err := a.store.Tx(func(tx *store.Tx) error {
		id, err := tx.EnrollmentNode(digest, now.Unix())
		if errors.Is(err, sql.ErrNoRows) {
			return errNodeAuth
		}
		if err != nil {
			return err
		}
		der, fingerprint, expiry, err := a.agents.ca.IssueNode(id, req.CSR, now)
		if err != nil {
			return errNodeAuth
		}
		if err := tx.EnrollNode(id, digest, fingerprint, now.Unix(), expiry); err != nil {
			return err
		}
		response = agent.CertificateResponse{ID: id, Certificate: der}
		return writeAudit(tx, sessionIdentity{}, "", "node.certificate.issued", id, "agent", activityScope{kind: scopePlatform}, nil)
	})
	if agentMutationError(w, err) {
		return
	}
	a.publishActivity("", activityScope{kind: scopePlatform})
	a.publishNodes()
	reply(w, 201, response)
}

func (a *Server) renewAgent(w http.ResponseWriter, r *http.Request, cert *x509.Certificate) {
	var req agent.CertificateRequest
	if agent.Decode(w, r, &req) != nil || req.Token != "" || len(req.CSR) > 4096 {
		fail(w, 400, "invalid certificate request")
		return
	}
	var response agent.CertificateResponse
	err := a.store.Tx(func(tx *store.Tx) error {
		n, ok := authenticatedNode(tx, cert)
		if !ok {
			return errNodeAuth
		}
		now := time.Now()
		if time.Until(cert.NotAfter) > agent.CertificateLifetime/2 {
			return store.ErrConflict
		}
		der, fingerprint, expiry, err := a.agents.ca.IssueNode(n.ID, req.CSR, now)
		if err != nil || fingerprint != n.Fingerprint {
			return errNodeAuth
		}
		if err := tx.RenewNode(n, expiry); err != nil {
			return err
		}
		response = agent.CertificateResponse{ID: n.ID, Certificate: der}
		return writeAudit(tx, sessionIdentity{}, "", "node.certificate.renewed", n.ID, "agent", activityScope{kind: scopePlatform}, nil)
	})
	if agentMutationError(w, err) {
		return
	}
	a.publishActivity("", activityScope{kind: scopePlatform})
	a.publishNodes()
	reply(w, 200, response)
}

func (a *Server) observeAgent(w http.ResponseWriter, r *http.Request, cert *x509.Certificate) {
	var hb agent.Heartbeat
	if agent.Decode(w, r, &hb) != nil || hb.Protocol < 1 || hb.Protocol > 65535 ||
		len(hb.Version) > 80 || len(hb.Architecture) > 20 || hb.OS != "linux" || hb.CPUs < 1 || hb.CPUs > 65535 {
		fail(w, 400, "invalid heartbeat")
		return
	}
	capabilities, _ := json.Marshal(map[string]any{"docker": hb.Docker, "architecture": hb.Architecture, "os": hb.OS})
	capacity, _ := json.Marshal(map[string]any{"cpus": hb.CPUs, "memory_bytes": hb.MemoryBytes, "disk_free_bytes": hb.DiskFreeBytes})
	err := a.store.Tx(func(tx *store.Tx) error {
		n, ok := authenticatedNode(tx, cert)
		if !ok {
			return errNodeAuth
		}
		return tx.ObserveNode(n, time.Now().Unix(), hb.Protocol, hb.Version, string(capabilities), string(capacity))
	})
	if agentMutationError(w, err) {
		return
	}
	a.publishNodes()
	w.WriteHeader(204)
}

func agentMutationError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, errNodeAuth):
		fail(w, 401, "node authentication failed")
	case errors.Is(err, store.ErrConflict):
		fail(w, 409, "node state conflict")
	default:
		fail(w, 500, "node operation unavailable")
	}
	return true
}
