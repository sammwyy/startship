package server

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

type nodeTunnels struct {
	mu      sync.Mutex
	pending map[string]*nodeTunnel
	wake    sync.Map
}

type nodeTunnel struct {
	request        agent.Tunnel
	nodeID         string
	nodeGeneration int64
	offered        bool
	claimed        bool
	ctx            context.Context
	cancel         context.CancelFunc
	connected      chan net.Conn
}

func (t *nodeTunnels) notification(node string) chan struct{} {
	c, _ := t.wake.LoadOrStore(node, make(chan struct{}, 1))
	return c.(chan struct{})
}

func (t *nodeTunnels) cancelNode(node string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, tunnel := range t.pending {
		if tunnel.nodeID == node {
			tunnel.cancel()
		}
	}
}

func (a *Server) remoteTransport(d Record, port int) http.RoundTripper {
	if !a.agents.available() || port != d.Port || port < 1 || !agent.ValidID(d.RemoteRuntime) || d.RemoteRuntime != d.ReleaseID {
		return nil
	}
	return &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 30 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return a.openNodeTunnel(ctx, d)
		},
	}
}

func (a *Server) openNodeTunnel(ctx context.Context, d Record) (net.Conn, error) {
	t := &nodeTunnel{request: agent.Tunnel{ID: store.RandomID(), DeploymentID: d.ReleaseID, Port: d.Port}, connected: make(chan net.Conn, 1)}
	registry := &a.agents.tunnels
	err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.DeploymentPlacement(d.ReleaseID)
		if err != nil {
			return err
		}
		t.request.WorkspaceID, t.request.Generation = p.WorkspaceID, p.Generation
		node, err := tx.Node(p.NodeID)
		if err != nil {
			return err
		}
		if err := tunnelAllowed(tx, t.request, p, node, d.ID); err != nil {
			return err
		}
		t.nodeID, t.nodeGeneration = node.ID, node.Generation
		t.ctx, t.cancel = context.WithTimeout(context.Background(), 5*time.Minute)
		registry.mu.Lock()
		defer registry.mu.Unlock()
		active := 0
		for _, other := range registry.pending {
			if other.nodeID == t.nodeID {
				active++
			}
		}
		if len(registry.pending) >= 512 || active >= 32 {
			t.cancel()
			return errors.New("agent ingress capacity exhausted")
		}
		if registry.pending == nil {
			registry.pending = make(map[string]*nodeTunnel)
		}
		registry.pending[t.request.ID] = t
		return nil
	})
	if err != nil {
		if t.cancel != nil {
			t.cancel()
			registry.mu.Lock()
			delete(registry.pending, t.request.ID)
			registry.mu.Unlock()
		}
		return nil, err
	}
	go func() {
		<-t.ctx.Done()
		registry.mu.Lock()
		delete(registry.pending, t.request.ID)
		registry.mu.Unlock()
	}()
	select {
	case registry.notification(t.nodeID) <- struct{}{}:
	default:
	}
	timeout := time.NewTimer(8 * time.Second)
	defer timeout.Stop()
	select {
	case conn := <-t.connected:
		return conn, nil
	case <-timeout.C:
		t.cancel()
		return nil, errors.New("agent ingress timed out")
	case <-ctx.Done():
		t.cancel()
		return nil, ctx.Err()
	case <-t.ctx.Done():
		return nil, errors.New("agent ingress canceled")
	}
}

func tunnelAllowed(tx *store.Tx, t agent.Tunnel, p store.WorkloadPlacement, node store.Node, outputID string) error {
	if p.State != "assigned" || p.NodeID != node.ID || p.WorkspaceID != t.WorkspaceID || p.Generation != t.Generation ||
		node.State != "ready" && node.State != "draining" || node.LastSeen < time.Now().Add(-nodeStaleAfter).Unix() {
		return errNoNodeWork
	}
	ok, err := tx.NodeAvailableToWorkspace(node.ID, p.WorkspaceID)
	if err != nil {
		return err
	}
	if !ok {
		return errNoNodeWork
	}
	ok, err = inventoryAllowsPlacement(tx, p, node)
	if err != nil {
		return err
	}
	if !ok {
		return errNoNodeWork
	}
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM active_environment_deployments a
		JOIN environments e ON e.id=a.environment_id
		JOIN deployment_outputs o ON o.deployment_id=a.deployment_id
		JOIN records r ON r.id=o.id AND r.kind='deployments'
		WHERE a.deployment_id=? AND e.workspace_id=? AND e.state!='archived'
		AND o.runtime_id=? AND o.health='ready' AND json_extract(r.body,'$.port')=?
		AND (?='' OR o.id=?))`, t.DeploymentID, t.WorkspaceID, t.DeploymentID, t.Port, outputID, outputID).Scan(&ok)
	if err == nil && !ok {
		err = errNoNodeWork
	}
	return err
}

func (a *Server) pendingNodeTunnel(w http.ResponseWriter, r *http.Request, cert *x509.Certificate) {
	var req agent.WorkRequest
	if agent.Decode(w, r, &req) != nil || !agent.Compatible(req.Protocol) {
		fail(w, 409, "incompatible agent protocol")
		return
	}
	var n store.Node
	err := a.store.Tx(func(tx *store.Tx) error {
		var ok bool
		n, ok = authenticatedNode(tx, cert)
		if !ok {
			return errNodeAuth
		}
		return nil
	})
	if agentMutationError(w, err) {
		return
	}
	t := &a.agents.tunnels
	wakeup := t.notification(n.ID)
	timer := time.NewTimer(12 * time.Second)
	defer timer.Stop()
	for {
		t.mu.Lock()
		var request agent.Tunnel
		for _, candidate := range t.pending {
			if candidate.nodeID == n.ID && candidate.nodeGeneration == n.Generation && !candidate.offered && candidate.ctx.Err() == nil {
				candidate.offered = true
				request = candidate.request
				break
			}
		}
		t.mu.Unlock()
		if request.ID != "" {
			reply(w, 200, request)
			return
		}
		select {
		case <-timer.C:
			reply(w, 200, agent.Tunnel{})
			return
		case <-r.Context().Done():
			return
		case <-wakeup:
		}
	}
}

type nodeTunnelConn struct {
	net.Conn
	cancel context.CancelFunc
}

func (c nodeTunnelConn) Close() error {
	c.cancel()
	return c.Conn.Close()
}

func (a *Server) connectNodeTunnel(w http.ResponseWriter, r *http.Request, cert *x509.Certificate, id string) {
	registry := &a.agents.tunnels
	registry.mu.Lock()
	t := registry.pending[id]
	registry.mu.Unlock()
	if !agent.ValidID(id) || t == nil || cert.Subject.CommonName != t.nodeID {
		fail(w, 404, "tunnel not found")
		return
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		n, ok := authenticatedNode(tx, cert)
		if !ok || n.Generation != t.nodeGeneration {
			return errNodeAuth
		}
		p, err := tx.DeploymentPlacement(t.request.DeploymentID)
		if err != nil {
			return errNodeAuth
		}
		return tunnelAllowed(tx, t.request, p, n, "")
	})
	if err != nil {
		fail(w, 403, "tunnel unavailable")
		return
	}
	registry.mu.Lock()
	claim := t.offered && !t.claimed && t.ctx.Err() == nil
	if claim {
		t.claimed = true
	}
	registry.mu.Unlock()
	if !claim {
		fail(w, 409, "tunnel already used")
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		t.cancel()
		return
	}
	defer ws.CloseNow()
	conn := websocket.NetConn(t.ctx, ws, websocket.MessageBinary)
	t.connected <- nodeTunnelConn{conn, t.cancel}
	<-t.ctx.Done()
}
