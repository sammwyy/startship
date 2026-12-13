package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
	"github.com/sammwyy/startship/internal/version"
)

const nodePageSize = 100

type nodePage struct {
	Nodes             []store.Node `json:"nodes"`
	Next              string       `json:"next,omitempty"`
	EnrollmentEnabled bool         `json:"enrollment_enabled"`
}

func (a *Server) nodePage(after string) (nodePage, error) {
	page := nodePage{Nodes: []store.Node{}, EnrollmentEnabled: a.agents.available()}
	err := a.store.Tx(func(tx *store.Tx) error {
		if err := tx.EnsureLocalNode(); err != nil {
			return err
		}
		nodes, err := tx.Nodes(after, nodePageSize+1)
		if err != nil {
			return err
		}
		if len(nodes) > nodePageSize {
			nodes = nodes[:nodePageSize]
			page.Next = nodes[len(nodes)-1].ID
		}
		for i := range nodes {
			nodes[i].Workspaces, err = tx.NodeWorkspaces(nodes[i].ID)
			if err != nil {
				return err
			}
		}
		page.Nodes = append(page.Nodes, nodes...)
		return nil
	})
	for i := range page.Nodes {
		a.populateLocalNode(&page.Nodes[i])
	}
	return page, err
}

func (a *Server) populateLocalNode(n *store.Node) {
	if n.Kind != "local" {
		return
	}
	host, _ := readHostTelemetry(a.telemetry.root, cpuTimes{})
	capacity := map[string]uint64{"cpus": uint64(runtime.NumCPU())}
	if host.Memory != nil {
		capacity["memory_bytes"] = host.Memory.Total
	}
	if host.Disk != nil {
		capacity["disk_free_bytes"] = host.Disk.Total - host.Disk.Used
	}
	n.Version = version.Version
	n.Capacity, _ = json.Marshal(capacity)
}

func (a *Server) publishNodes() { a.live.publish(liveEvent{changeKey: "nodes"}) }

type nodeConfiguration struct {
	Name       *string            `json:"name"`
	Labels     *map[string]string `json:"labels"`
	Workspaces *[]string          `json:"workspaces"`
}

func (cfg nodeConfiguration) apply(node *store.Node) bool {
	if cfg.Name != nil {
		node.Name = strings.TrimSpace(*cfg.Name)
	}
	if node.Name == "" || len(node.Name) > 80 || strings.ContainsAny(node.Name, "\r\n\t\x00") {
		return false
	}
	if cfg.Labels != nil {
		if len(*cfg.Labels) > 32 {
			return false
		}
		for key, value := range *cfg.Labels {
			if key == "" || len(key) > 64 || len(value) > 128 {
				return false
			}
		}
		node.Labels, _ = json.Marshal(*cfg.Labels)
	}
	if cfg.Workspaces != nil {
		if len(*cfg.Workspaces) > 100 {
			return false
		}
		node.Workspaces = *cfg.Workspaces
	}
	return true
}

func (a *Server) nodesAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, x *access) bool {
	if len(p) < 3 || p[1] != "system" || p[2] != "nodes" {
		return false
	}
	switch {
	case len(p) == 3 && r.Method == http.MethodGet:
		if !x.platform("nodes.view") {
			fail(w, 403, "forbidden")
			break
		}
		after := r.URL.Query().Get("after")
		if after != "" && after != store.LocalNodeID && !agent.ValidID(after) {
			fail(w, 400, "invalid nodes cursor")
			break
		}
		page, err := a.nodePage(after)
		if !agentMutationError(w, err) {
			reply(w, 200, page)
		}
	case len(p) == 4 && p[3] == "listener":
		if !x.platform("nodes.manage") {
			fail(w, 403, "forbidden")
			break
		}
		a.agentListenerAPI(w, r)
	case len(p) == 4 && p[3] == "enrollments" && r.Method == http.MethodPost:
		if !x.platform("nodes.manage") {
			fail(w, 403, "forbidden")
			break
		}
		a.planNode(w, r, uid, false)
	case len(p) == 4 && p[3] == "invitations" && r.Method == http.MethodPost:
		if !x.platform("nodes.manage") {
			fail(w, 403, "forbidden")
			break
		}
		a.planNode(w, r, uid, true)
	case len(p) == 4 && r.Method == http.MethodGet:
		if !x.platform("nodes.view") {
			fail(w, 403, "forbidden")
			break
		}
		var n store.Node
		err := a.store.Tx(func(tx *store.Tx) error {
			if err := tx.EnsureLocalNode(); err != nil {
				return err
			}
			var err error
			n, err = tx.Node(p[3])
			if err != nil {
				return err
			}
			n.Workspaces, err = tx.NodeWorkspaces(n.ID)
			return err
		})
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 404, "node not found")
		} else if !agentMutationError(w, err) {
			a.populateLocalNode(&n)
			reply(w, 200, n)
		}
	case len(p) == 5 && r.Method == http.MethodPost && p[4] == "upgrade":
		if !x.platform("nodes.upgrade") {
			fail(w, 403, "forbidden")
			break
		}
		a.upgradeNode(w, r, uid, p[3])
	case len(p) == 4 && (r.Method == http.MethodPatch || r.Method == http.MethodDelete),
		len(p) == 5 && r.Method == http.MethodPost && (p[4] == "drain" || p[4] == "revoke"):
		if !x.platform("nodes.manage") {
			fail(w, 403, "forbidden")
			break
		}
		operation := "update"
		if r.Method == http.MethodDelete {
			operation = "delete"
		} else if len(p) == 5 {
			operation = p[4]
		}
		a.changeNode(w, r, uid, p[3], operation)
	default:
		fail(w, 404, "node operation not found")
	}
	return true
}

func (a *Server) planNode(w http.ResponseWriter, r *http.Request, uid string, invitation bool) {
	endpoint, peer := a.agents.endpoint()
	if endpoint == "" {
		fail(w, 409, "agent transport is not configured")
		return
	}
	var cfg nodeConfiguration
	n := store.Node{ID: store.RandomID(), Labels: json.RawMessage("{}")}
	if agent.Decode(w, r, &cfg) != nil || !cfg.apply(&n) {
		fail(w, 400, "invalid node configuration")
		return
	}
	token := store.RandomID()
	now := time.Now()
	expires := now.Add(15 * time.Minute)
	var joinCommand string
	ca := a.agents.authority.Load()
	if invitation {
		expires = now.Add(5 * time.Minute)
		if peer != "" {
			detected, err := agent.DetectTailnet(r.Context())
			if err != nil || detected.IP != peer {
				fail(w, 409, "Tailscale listener address is unavailable")
				return
			}
		}
		claims := joinClaims{Node: n.ID, Endpoint: endpoint, Peer: peer, CA: agent.Digest(ca.PEM()), Nonce: token, Expiry: expires.Unix()}
		token = signJoin(ca, claims)
		joinCommand = workerJoinCommand(claims, ca.PEM())
	}
	scope := activityScope{kind: scopePlatform}
	err := a.store.Tx(func(tx *store.Tx) error {
		if err := tx.EnsureLocalNode(); err != nil {
			return err
		}
		if err := tx.PlanNode(n, agent.Digest([]byte(token)), uid, now.Unix(), expires.Unix()); err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), uid, "node.enrollment.created", n.ID, "system", scope, map[string]any{"name": n.Name, "workspaces": n.Workspaces})
	})
	if errors.Is(err, store.ErrInvalidScope) {
		fail(w, 400, "invalid workspace")
		return
	}
	if agentMutationError(w, err) {
		return
	}
	a.publishActivity(uid, scope)
	a.publishNodes()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", "/api/system/nodes/"+n.ID)
	if invitation {
		reply(w, 201, map[string]any{"node_id": n.ID, "expires_at": expires.Unix(), "command": joinCommand, "invitation": token})
		return
	}
	reply(w, 201, struct {
		agent.Enrollment
		NodeID  string `json:"node_id"`
		Expires int64  `json:"expires_at"`
	}{agent.Enrollment{URL: endpoint, CA: ca.PEM(), Token: token, TailnetPeer: peer}, n.ID, expires.Unix()})
}

var errNodeConfiguration = errors.New("invalid node configuration")

func (a *Server) changeNode(w http.ResponseWriter, r *http.Request, uid, id, operation string) {
	var cfg nodeConfiguration
	if operation == "update" && agent.Decode(w, r, &cfg) != nil {
		fail(w, 400, "invalid node configuration")
		return
	}
	scope := activityScope{kind: scopePlatform}
	err := a.store.Tx(func(tx *store.Tx) error {
		node, err := tx.Node(id)
		if err != nil {
			return err
		}
		var detail any
		switch operation {
		case "update":
			node.Workspaces, err = tx.NodeWorkspaces(id)
			if err != nil {
				return err
			}
			if !cfg.apply(&node) {
				return errNodeConfiguration
			}
			detail = map[string]any{"name": node.Name, "workspaces": node.Workspaces, "labels": node.Labels}
			err = tx.UpdateNode(node)
		case "drain":
			err = tx.DrainNode(id)
		case "revoke":
			err = tx.RevokeNode(id)
		case "delete":
			err = tx.DeleteUnenrolledNode(id)
		}
		if err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), uid, "node."+operation, id, "system", scope, detail)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "node not found")
	case errors.Is(err, store.ErrInvalidScope), errors.Is(err, errNodeConfiguration):
		fail(w, 400, "invalid node configuration")
	case !agentMutationError(w, err):
		if a.agents != nil && (operation == "revoke" || operation == "update") {
			a.agents.tunnels.cancelNode(id)
		}
		a.publishActivity(uid, scope)
		a.publishNodes()
		a.refresh()
		w.WriteHeader(204)
	}
}
