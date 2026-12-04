package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

const LocalNodeID = "local"

type Node struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Kind               string          `json:"kind"`
	State              string          `json:"state"`
	Generation         int64           `json:"generation"`
	Fingerprint        string          `json:"-"`
	CertificateExpires int64           `json:"certificate_expires_at,omitempty"`
	LastSeen           int64           `json:"last_seen_at,omitempty"`
	InventoryObserved  int64           `json:"inventory_observed_at,omitempty"`
	UnexpectedRuntimes int             `json:"unexpected_runtimes,omitempty"`
	Protocol           int             `json:"protocol,omitempty"`
	Version            string          `json:"version,omitempty"`
	Capabilities       json.RawMessage `json:"capabilities"`
	Capacity           json.RawMessage `json:"capacity"`
	Labels             json.RawMessage `json:"labels"`
	Workspaces         []string        `json:"workspaces,omitempty"`
}

const nodeFields = `id,name,kind,state,generation,COALESCE(cert_fingerprint,''),COALESCE(cert_expires_at,0),
	COALESCE(last_seen_at,0),COALESCE(protocol,0),COALESCE(version,''),capabilities,capacity,labels,
	COALESCE((SELECT observed_at FROM node_inventory WHERE node_id=nodes.id AND node_generation=nodes.generation),0),
	COALESCE((SELECT unexpected FROM node_inventory WHERE node_id=nodes.id AND node_generation=nodes.generation),0)`

func readNode(row scanner) (Node, error) {
	var n Node
	var capabilities, capacity, labels string
	err := row.Scan(&n.ID, &n.Name, &n.Kind, &n.State, &n.Generation, &n.Fingerprint, &n.CertificateExpires,
		&n.LastSeen, &n.Protocol, &n.Version, &capabilities, &capacity, &labels, &n.InventoryObserved, &n.UnexpectedRuntimes)
	n.Capabilities, n.Capacity, n.Labels = json.RawMessage(capabilities), json.RawMessage(capacity), json.RawMessage(labels)
	return n, err
}

func (tx *Tx) EnsureLocalNode() error {
	_, err := tx.Exec(`INSERT INTO nodes(id,name,kind,state) VALUES('local','Local host','local','ready') ON CONFLICT(id) DO NOTHING`)
	return err
}

func (tx *Tx) Node(id string) (Node, error) {
	return readNode(tx.QueryRow("SELECT "+nodeFields+" FROM nodes WHERE id=?", id))
}

func (tx *Tx) Nodes(after string, limit int) ([]Node, error) {
	rows, err := tx.Query("SELECT "+nodeFields+" FROM nodes WHERE id>? ORDER BY id LIMIT ?", after, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, readNode)
}

func (tx *Tx) NodeWorkspaces(id string) ([]string, error) {
	rows, err := tx.Query("SELECT workspace_id FROM node_workspaces WHERE node_id=? ORDER BY workspace_id", id)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func (tx *Tx) NodeAvailableToWorkspace(id, workspace string) (bool, error) {
	var exists bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM node_workspaces WHERE node_id=? AND workspace_id=?)", id, workspace).Scan(&exists)
	return exists, err
}

func (tx *Tx) SetNodeWorkspaces(node string, workspaces []string) error {
	if _, err := tx.Exec("DELETE FROM node_workspaces WHERE node_id=?", node); err != nil {
		return err
	}
	for _, id := range workspaces {
		r, err := tx.Get(id)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && r.Kind != "workspaces") {
			return ErrInvalidScope
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO node_workspaces(node_id,workspace_id) VALUES(?,?) ON CONFLICT DO NOTHING", node, id); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) PlanNode(n Node, digest, actor string, now, expires int64) error {
	if _, err := tx.Exec(`INSERT INTO nodes(id,name,kind,state,labels) VALUES(?,?,'agent','planned',?)`, n.ID, n.Name, string(n.Labels)); err != nil {
		return asConflict(err)
	}
	if err := tx.SetNodeWorkspaces(n.ID, n.Workspaces); err != nil {
		return err
	}
	_, err := tx.Exec("INSERT INTO node_enrollments(token_digest,node_id,created_at,expires_at,created_actor) VALUES(?,?,?,?,?)", digest, n.ID, now, expires, actor)
	return err
}

func (tx *Tx) EnrollmentNode(digest string, now int64) (string, error) {
	var id string
	err := tx.QueryRow(`SELECT n.id FROM node_enrollments e JOIN nodes n ON n.id=e.node_id
		WHERE e.token_digest=? AND e.consumed_at IS NULL AND e.expires_at>? AND n.state='planned'`, digest, now).Scan(&id)
	return id, err
}

func (tx *Tx) EnrollNode(id, digest, fingerprint string, now, expires int64) error {
	if err := requireChange(tx.Exec(`UPDATE node_enrollments SET consumed_at=? WHERE token_digest=? AND node_id=? AND consumed_at IS NULL AND expires_at>?`, now, digest, id, now)); err != nil {
		return err
	}
	return requireChange(tx.Exec(`UPDATE nodes SET state='offline',cert_fingerprint=?,cert_expires_at=? WHERE id=? AND state='planned'`, fingerprint, expires, id))
}

func (tx *Tx) RenewNode(n Node, expires int64) error {
	return requireChange(tx.Exec(`UPDATE nodes SET cert_expires_at=? WHERE id=? AND generation=? AND state NOT IN ('planned','revoked')`, expires, n.ID, n.Generation))
}

func (tx *Tx) ObserveNode(n Node, now int64, protocol int, version, capabilities, capacity string) error {
	return requireChange(tx.Exec(`UPDATE nodes SET last_seen_at=?, protocol=?, version=?, capabilities=?, capacity=?,
		state=CASE WHEN state='draining' THEN state ELSE 'ready' END
		WHERE id=? AND generation=? AND state NOT IN ('planned','revoked')`, now, protocol, version, capabilities, capacity, n.ID, n.Generation))
}

func (tx *Tx) ExpireNodes(stale, offline int64) (bool, error) {
	result, err := tx.Exec(`UPDATE nodes SET state=CASE WHEN last_seen_at<=? THEN 'offline' ELSE 'stale' END
		WHERE kind='agent' AND ((state='ready' AND last_seen_at<=?) OR (state='stale' AND last_seen_at<=?))`, offline, stale, offline)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

func (tx *Tx) UpdateNode(n Node) error {
	if err := requireChange(tx.Exec("UPDATE nodes SET name=?,labels=? WHERE id=? AND kind='agent' AND state!='revoked'", n.Name, string(n.Labels), n.ID)); err != nil {
		return asConflict(err)
	}
	return tx.SetNodeWorkspaces(n.ID, n.Workspaces)
}

func (tx *Tx) DrainNode(id string) error {
	return requireChange(tx.Exec(`UPDATE nodes SET state='draining' WHERE id=? AND kind='agent' AND state NOT IN ('planned','revoked')`, id))
}

func (tx *Tx) RevokeNode(id string) error {
	return requireChange(tx.Exec(`UPDATE nodes SET state='revoked',generation=generation+1 WHERE id=? AND kind='agent' AND state!='revoked'`, id))
}

func (tx *Tx) DeleteUnenrolledNode(id string) error {
	return requireChange(tx.Exec(`DELETE FROM nodes WHERE id=? AND kind='agent' AND cert_fingerprint IS NULL AND state IN ('planned','revoked')`, id))
}
