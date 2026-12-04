package store

import (
	"database/sql"
	"encoding/json"
)

type PlacementPolicy struct {
	WorkspaceID     string          `json:"workspace_id"`
	TargetKind      string          `json:"target_kind"`
	TargetID        string          `json:"target_id"`
	Revision        int64           `json:"revision"`
	PreferredNodeID string          `json:"preferred_node_id"`
	Selector        json.RawMessage `json:"selector"`
	Requirements    json.RawMessage `json:"requirements"`
}

func (tx *Tx) PlacementPolicy(workspace, kind, target string) (PlacementPolicy, error) {
	p := PlacementPolicy{WorkspaceID: workspace, TargetKind: kind, TargetID: target}
	var selector, requirements string
	err := tx.QueryRow(`SELECT revision,COALESCE(preferred_node_id,''),selector,requirements FROM placement_policies
		WHERE workspace_id=? AND target_kind=? AND target_id=?`, workspace, kind, target).
		Scan(&p.Revision, &p.PreferredNodeID, &selector, &requirements)
	p.Selector, p.Requirements = json.RawMessage(selector), json.RawMessage(requirements)
	return p, err
}

func (tx *Tx) SetPlacementPolicy(p PlacementPolicy) error {
	var id *string
	if p.PreferredNodeID != "" {
		id = &p.PreferredNodeID
	}
	if p.Revision == 0 {
		_, err := tx.Exec(`INSERT INTO placement_policies(workspace_id,target_kind,target_id,revision,preferred_node_id,selector,requirements)
			VALUES(?,?,?,1,?,?,?)`, p.WorkspaceID, p.TargetKind, p.TargetID, id, string(p.Selector), string(p.Requirements))
		return asConflict(err)
	}
	return requireChange(tx.Exec(`UPDATE placement_policies SET revision=revision+1,preferred_node_id=?,selector=?,requirements=?
		WHERE workspace_id=? AND target_kind=? AND target_id=? AND revision=?`,
		id, string(p.Selector), string(p.Requirements), p.WorkspaceID, p.TargetKind, p.TargetID, p.Revision))
}

func (tx *Tx) WorkspaceNodes(workspace string) ([]Node, error) {
	rows, err := tx.Query(`SELECT `+nodeFields+` FROM nodes WHERE kind='local' OR
		id IN (SELECT node_id FROM node_workspaces WHERE workspace_id=?) ORDER BY name,id LIMIT 100`, workspace)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, readNode)
}

type WorkloadPlacement struct {
	ID, WorkspaceID, TargetKind, TargetID, NodeID, State string
	Generation                                           int64
}

func (tx *Tx) DeploymentPlacement(id string) (WorkloadPlacement, error) {
	return tx.WorkloadPlacement("deployment", id)
}

func (tx *Tx) WorkloadPlacement(kind, id string) (WorkloadPlacement, error) {
	var p WorkloadPlacement
	err := tx.QueryRow(`SELECT id,workspace_id,target_kind,target_id,node_id,state,generation FROM workload_placements
		WHERE target_kind=? AND target_id=? AND state!='released'`, kind, id).
		Scan(&p.ID, &p.WorkspaceID, &p.TargetKind, &p.TargetID, &p.NodeID, &p.State, &p.Generation)
	return p, err
}

func (tx *Tx) ReserveDeployment(p WorkloadPlacement, env Environment) error {
	var ok bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM environment_deployments
		WHERE id=? AND environment_id=? AND project_id=? AND generation=? AND state='building')`,
		p.TargetID, env.ID, env.ProjectID, p.Generation).Scan(&ok); err != nil {
		return err
	}
	if !ok || p.WorkspaceID != env.WorkspaceID {
		return ErrInvalidScope
	}
	_, err := tx.Exec(`INSERT INTO workload_placements(id,workspace_id,target_kind,target_id,node_id,generation,state)
		VALUES(?,?,'deployment',?,?,?,'reserved')`, p.ID, p.WorkspaceID, p.TargetID, p.NodeID, p.Generation)
	return asConflict(err)
}

func (tx *Tx) SetPlacementState(id, from, to string) error {
	return requireChange(tx.Exec(`UPDATE workload_placements SET state=?,last_observed_at=unixepoch() WHERE id=? AND state=?`, to, id, from))
}

type NodeCommand struct {
	ID, NodeID, PlacementID, Operation, Payload, State string
	Generation, Deadline                               int64
	Result                                             sql.NullString
}

func (tx *Tx) InsertNodeCommand(c NodeCommand) error {
	_, err := tx.Exec(`INSERT INTO node_commands(id,node_id,placement_id,node_generation,operation,payload,state,created_at,deadline_at)
		VALUES(?,?,NULLIF(?,''),?,?,?,'queued',unixepoch(),?)`, c.ID, c.NodeID, c.PlacementID, c.Generation, c.Operation, c.Payload, c.Deadline)
	return err
}

const commandFields = `id,node_id,COALESCE(placement_id,''),node_generation,operation,payload,result,state,deadline_at`

func readNodeCommand(row scanner) (NodeCommand, error) {
	var c NodeCommand
	err := row.Scan(&c.ID, &c.NodeID, &c.PlacementID, &c.Generation, &c.Operation, &c.Payload, &c.Result, &c.State, &c.Deadline)
	return c, err
}

func (tx *Tx) NodeCommand(id string) (NodeCommand, error) {
	return readNodeCommand(tx.QueryRow("SELECT "+commandFields+" FROM node_commands WHERE id=?", id))
}

func (tx *Tx) DeliverableNodeCommand(n Node) (NodeCommand, error) {
	return readNodeCommand(tx.QueryRow(`SELECT `+commandFields+` FROM node_commands
		WHERE node_id=? AND node_generation=? AND state IN ('queued','sent') AND deadline_at>unixepoch()
		AND (state='sent' OR NOT EXISTS(SELECT 1 FROM node_commands WHERE node_id=? AND state='sent' AND deadline_at>unixepoch()))
		ORDER BY state DESC, created_at,id LIMIT 1`, n.ID, n.Generation, n.ID))
}

func (tx *Tx) MarkNodeCommandSent(id string) error {
	return requireChange(tx.Exec(`UPDATE node_commands SET state='sent' WHERE id=? AND state IN ('queued','sent')`, id))
}

func (tx *Tx) CompleteNodeCommand(id, to, result string) error {
	return requireChange(tx.Exec(`UPDATE node_commands SET result=?,state=?,observed_at=unixepoch()
		WHERE id=? AND state='sent' AND deadline_at>unixepoch()`, result, to, id))
}
