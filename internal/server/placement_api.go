package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

type placementOption struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Kind     string `json:"kind"`
	Services bool   `json:"services,omitempty"`
}

func (a *Server) placementOptions(workspace string) ([]placementOption, error) {
	options := []placementOption{}
	err := a.store.Tx(func(tx *store.Tx) error {
		if err := tx.EnsureLocalNode(); err != nil {
			return err
		}
		nodes, err := tx.WorkspaceNodes(workspace)
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if n.State != "planned" && n.State != "revoked" {
				option := placementOption{ID: n.ID, Name: n.Name, State: n.State, Kind: n.Kind}
				if n.Kind == "agent" && n.State == "ready" {
					err := checkServiceNode(tx, n, workspace, false)
					if err != nil && !isRemotePlacementError(err) {
						return err
					}
					option.Services = err == nil
				}
				options = append(options, option)
			}
		}
		return nil
	})
	return options, err
}

func (a *Server) placementAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, x *access) bool {
	var workspace, project, target, kind string
	var serviceNode string
	switch {
	case len(p) == 4 && p[1] == "workspaces" && p[3] == "placement-options":
		ws, err := a.store.Get(p[2])
		if err != nil || ws.Kind != "workspaces" || !x.visible(ws) {
			fail(w, 404, "not found")
			return true
		}
		if r.Method != http.MethodGet {
			fail(w, 405, "method not allowed")
			return true
		}
		workspace = ws.ID
	case len(p) == 6 && p[1] == "projects" && p[3] == "environments" && p[5] == "placement":
		record, err := a.store.Get(p[2])
		if err != nil || record.Kind != "projects" || !x.visible(record) || !x.environmentAllows(a.store.DB, record, p[4], "project.view") {
			fail(w, 404, "not found")
			return true
		}
		workspace, project, target, kind = projectWorkspace(record), record.ID, p[4], "environment"
		if r.Method == http.MethodPut && (!x.can(record, "project.settings") || !x.environmentAllows(a.store.DB, record, target, "project.settings")) {
			fail(w, 403, "forbidden")
			return true
		}
	case len(p) == 4 && p[1] == "services" && p[3] == "placement":
		s, err := getResource[Service](a, "services", p[2])
		if err != nil || !x.visible(Record{ID: s.WorkspaceID, Kind: "workspaces"}) {
			fail(w, 404, "not found")
			return true
		}
		workspace, target, kind = s.WorkspaceID, s.ID, "service"
		serviceNode = s.NodeID
		if r.Method == http.MethodPut && !x.at(workspace, "")["services.manage"] {
			fail(w, 403, "forbidden")
			return true
		}
	default:
		return false
	}
	var input struct {
		Revision int64  `json:"revision"`
		NodeID   string `json:"preferred_node_id"`
	}
	if r.Method == http.MethodPut {
		if !x.at(workspace, "")["placement.manage"] {
			fail(w, 403, "forbidden")
			return true
		}
		if agent.Decode(w, r, &input) != nil || input.Revision < 0 ||
			input.NodeID != "" && input.NodeID != store.LocalNodeID && !agent.ValidID(input.NodeID) {
			fail(w, 400, "invalid placement policy")
			return true
		}
		if kind == "service" {
			requested := input.NodeID
			if requested == store.LocalNodeID {
				requested = ""
			}
			if requested != serviceNode {
				fail(w, 409, "service placement is pinned at creation; create a new service to use another node")
				return true
			}
		}
	} else if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return true
	}
	if kind == "" {
		options, err := a.placementOptions(workspace)
		if !agentMutationError(w, err) {
			reply(w, 200, options)
		}
		return true
	}
	policy := store.PlacementPolicy{WorkspaceID: workspace, TargetKind: kind, TargetID: target, Selector: json.RawMessage("{}"), Requirements: json.RawMessage("{}")}
	var serviceNodeName string
	scope := activityScope{kind: scopeWorkspace, id: workspace, workspace: workspace}
	if kind == "environment" {
		scope.kind, scope.id = scopeProject, project
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		if err := tx.EnsureLocalNode(); err != nil {
			return err
		}
		if kind == "environment" {
			env, err := tx.GetEnvironment(project, target)
			if err != nil {
				return err
			}
			if env.WorkspaceID != workspace || env.State == "archived" {
				return sql.ErrNoRows
			}
		}
		if r.Method == http.MethodGet {
			if serviceNode != "" {
				n, err := tx.Node(serviceNode)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				serviceNodeName = n.Name
			}
			value, err := tx.PlacementPolicy(workspace, kind, target)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			policy = value
			return err
		}
		if kind != "service" && input.NodeID != "" && input.NodeID != store.LocalNodeID {
			allowed, err := tx.NodeAvailableToWorkspace(input.NodeID, workspace)
			if err != nil {
				return err
			}
			if !allowed {
				return sql.ErrNoRows
			}
			n, err := tx.Node(input.NodeID)
			if err != nil {
				return err
			}
			if n.State == "revoked" || n.State == "planned" {
				return store.ErrConflict
			}
		}
		policy.Revision, policy.PreferredNodeID = input.Revision, input.NodeID
		if err := tx.SetPlacementPolicy(policy); err != nil {
			return err
		}
		policy.Revision++
		return writeAudit(tx, requestSession(r.Context()), uid, "placement.policy.updated", target, "system", scope, policy)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "not found")
	case !agentMutationError(w, err):
		if r.Method == http.MethodPut {
			a.publishActivity(uid, scope)
		}
		reply(w, 200, struct {
			store.PlacementPolicy
			NodeName string `json:"node_name,omitempty"`
		}{policy, serviceNodeName})
	}
	return true
}
