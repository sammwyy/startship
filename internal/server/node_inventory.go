package server

import (
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) observeNodeInventory(w http.ResponseWriter, r *http.Request, cert *x509.Certificate) {
	var snapshot agent.Inventory
	if agent.Decode(w, r, &snapshot) != nil || snapshot.Entries == nil || len(snapshot.Entries) > agent.MaxInventory {
		fail(w, 400, "invalid node inventory")
		return
	}
	if snapshot.UpgradeKeyID != "" {
		if b, err := hex.DecodeString(snapshot.UpgradeKeyID); err != nil || len(b) != 32 {
			fail(w, 400, "invalid upgrade key identifier")
			return
		}
	}
	seen := make(map[string]bool, len(snapshot.Entries))
	for _, item := range snapshot.Entries {
		key := item.Kind + ":" + item.ID
		if (item.Kind != "deployment" && item.Kind != "service" && item.Kind != "volume") ||
			!agent.ValidID(item.ID) || !agent.ValidID(item.WorkspaceID) || item.Generation < 1 || seen[key] ||
			item.Kind == "volume" && item.Running {
			fail(w, 400, "invalid node inventory entry")
			return
		}
		seen[key] = true
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		node, ok := authenticatedNode(tx, cert)
		if !ok {
			return errNodeAuth
		}
		entries := make([]agent.InventoryEntry, 0, len(snapshot.Entries))
		for _, item := range snapshot.Entries {
			var matches bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workload_placements
				WHERE node_id=? AND target_kind=? AND target_id=? AND workspace_id=? AND generation=? AND state!='released')`,
				node.ID, item.Kind, item.ID, item.WorkspaceID, item.Generation).Scan(&matches); err != nil {
				return err
			}
			if matches {
				entries = append(entries, item)
			}
		}
		raw, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO node_inventory(node_id,node_generation,observed_at,entries,unexpected,upgrade_key_id,services,archives)
			VALUES(?,?,unixepoch(),?,?,?,?,?) ON CONFLICT(node_id) DO UPDATE SET node_generation=excluded.node_generation,
			observed_at=excluded.observed_at,entries=excluded.entries,unexpected=excluded.unexpected,
			upgrade_key_id=excluded.upgrade_key_id,services=excluded.services,archives=excluded.archives`,
			node.ID, node.Generation, string(raw), len(snapshot.Entries)-len(entries), snapshot.UpgradeKeyID, snapshot.Services, snapshot.Archives)
		return err
	})
	if agentMutationError(w, err) {
		return
	}
	w.WriteHeader(204)
}

func inventoryAllowsPlacement(tx *store.Tx, p store.WorkloadPlacement, node store.Node) (bool, error) {
	var allowed bool
	err := tx.QueryRow(`SELECT NOT EXISTS (
		SELECT 1 FROM node_inventory i JOIN workload_placements p ON p.id=? WHERE i.node_id=?
		AND i.node_generation=? AND (
			i.observed_at<? OR (i.observed_at>p.last_observed_at AND NOT EXISTS (
				SELECT 1 FROM json_each(i.entries) j WHERE json_extract(j.value,'$.kind')=p.target_kind
				AND json_extract(j.value,'$.id')=p.target_id AND json_extract(j.value,'$.workspace_id')=p.workspace_id
				AND json_extract(j.value,'$.generation')=p.generation::text
				AND (p.target_kind='volume' OR json_extract(j.value,'$.running')='1')
			))
		)
	)`, p.ID, node.ID, node.Generation, time.Now().Add(-nodeStaleAfter).Unix()).Scan(&allowed)
	return allowed, err
}
