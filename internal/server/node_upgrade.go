package server

import (
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

func checkNodeUpgrade(tx *store.Tx, node store.Node, manifest agent.UpgradeManifest, key ed25519.PublicKey) error {
	cutoff := time.Now().Add(-nodeStaleAfter).Unix()
	var platform struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
	}
	if node.Kind != "agent" || (node.State != "ready" && node.State != "draining") || node.LastSeen < cutoff ||
		node.Protocol != manifest.FromProtocol || node.Version != manifest.FromVersion ||
		json.Unmarshal(node.Capabilities, &platform) != nil || platform.OS != "linux" || platform.Architecture != manifest.Architecture {
		return store.ErrConflict
	}
	var supported bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_inventory WHERE node_id=? AND node_generation=?
		AND observed_at>=? AND upgrade_key_id=?)`, node.ID, node.Generation, cutoff, agent.Digest(key)).Scan(&supported); err != nil {
		return err
	}
	if !supported {
		return store.ErrConflict
	}
	return nil
}

func (a *Server) upgradeNode(w http.ResponseWriter, r *http.Request, uid, id string) {
	if !a.agents.available() || agent.UpgradeKey() == nil {
		fail(w, 409, "managed upgrades are not configured")
		return
	}
	var envelope agent.UpgradeEnvelope
	if agent.Decode(w, r, &envelope) != nil {
		fail(w, 400, "invalid upgrade request")
		return
	}
	key := agent.UpgradeKey()
	manifest, err := agent.VerifyUpgrade(envelope, key)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	scope := activityScope{kind: scopePlatform}
	cmd := agent.Command{ID: store.RandomID(), Operation: "upgrade", Upgrade: &envelope,
		Deadline: time.Now().Add(15 * time.Minute).Unix()}
	err = a.store.Tx(func(tx *store.Tx) error {
		node, err := tx.Node(id)
		if err != nil {
			return err
		}
		if err := checkNodeUpgrade(tx, node, manifest, key); err != nil {
			return err
		}
		var pending bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_commands WHERE node_id=? AND node_generation=?
			AND operation='upgrade' AND state IN ('queued','sent') AND deadline_at>unixepoch())`, node.ID, node.Generation).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return store.ErrConflict
		}
		cmd.Generation = node.Generation
		payload, err := json.Marshal(cmd)
		if err != nil {
			return err
		}
		if err := tx.InsertNodeCommand(store.NodeCommand{ID: cmd.ID, NodeID: node.ID, Generation: node.Generation,
			Operation: cmd.Operation, Payload: string(payload), Deadline: cmd.Deadline}); err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), uid, "node.upgrade.requested", id, "system", scope,
			map[string]any{"version": manifest.Version, "protocol": manifest.Protocol, "command_id": cmd.ID})
	})
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "node not found")
		return
	}
	if agentMutationError(w, err) {
		return
	}
	a.publishActivity(uid, scope)
	reply(w, 202, map[string]any{"command_id": cmd.ID, "version": manifest.Version, "protocol": manifest.Protocol})
}
