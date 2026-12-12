package server

import (
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

var errNoNodeWork = errors.New("no node work")

func (a *Server) nodeWork(w http.ResponseWriter, r *http.Request, cert *x509.Certificate) {
	var req agent.WorkRequest
	if agent.Decode(w, r, &req) != nil || !agent.Compatible(req.Protocol) {
		fail(w, 409, "incompatible agent protocol")
		return
	}
	var response agent.Command
	err := a.store.Tx(func(tx *store.Tx) error {
		node, ok := authenticatedNode(tx, cert)
		if !ok {
			return errNodeAuth
		}
		c, err := tx.DeliverableNodeCommand(node)
		if err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(c.Payload), &response); err != nil {
			return err
		}
		if c.Operation == "upgrade" {
			if response.Upgrade == nil || req.Protocol != node.Protocol {
				return errNoNodeWork
			}
			key := agent.UpgradeKey()
			manifest, err := agent.VerifyUpgrade(*response.Upgrade, key)
			if err != nil {
				return errNoNodeWork
			}
			if err := checkNodeUpgrade(tx, node, manifest, key); errors.Is(err, store.ErrConflict) {
				return errNoNodeWork
			} else if err != nil {
				return err
			}
			return tx.MarkNodeCommandSent(c.ID)
		}
		kind := "deployment"
		if c.Operation == "service" {
			kind = "service"
		}
		if c.Operation == "volume_archive" {
			kind = "volume"
		}
		p, err := tx.WorkloadPlacement(kind, response.DeploymentID)
		if err != nil {
			return err
		}
		if p.ID != c.PlacementID || p.Generation != response.Generation || p.NodeID != node.ID || p.WorkspaceID != response.WorkspaceID {
			return errNoNodeWork
		}
		if c.Operation == "volume_archive" {
			if req.Protocol != node.Protocol {
				return errNoNodeWork
			}
			if _, err := a.authorizedVolumeArchive(tx, node, c, p, response); err != nil {
				return err
			}
		}
		if c.Operation == "service" {
			if req.Protocol != node.Protocol {
				return errNoNodeWork
			}
			if err := recheckServiceCommand(tx, node, p, response); err != nil {
				if isRemotePlacementError(err) {
					return errNoNodeWork
				}
				return err
			}
			if response.Service.Action == "recreate" {
				payload, ok := a.agents.payloads.Load(c.ID)
				if !ok {
					return errNoNodeWork
				}
				response = payload.(agent.Command)
			}
		}
		if c.Operation == "deploy" {
			allowed, err := tx.NodeAvailableToWorkspace(node.ID, p.WorkspaceID)
			if err != nil {
				return err
			}
			if !allowed || node.State != "ready" || node.LastSeen < time.Now().Add(-nodeStaleAfter).Unix() || p.State != "reserved" {
				return errNoNodeWork
			}
			payload, ok := a.agents.payloads.Load(c.ID)
			if !ok {
				return errNoNodeWork
			}
			response = payload.(agent.Command)
			if len(response.BuildArgs) > 0 && req.Protocol < agent.BuildArgsProtocol {
				return errNoNodeWork
			}
		}
		return tx.MarkNodeCommandSent(c.ID)
	})
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNoNodeWork) {
		reply(w, 200, agent.Command{})
		return
	}
	if agentMutationError(w, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, 200, response)
}

func (a *Server) nodeResult(w http.ResponseWriter, r *http.Request, cert *x509.Certificate) {
	var result agent.Result
	if agent.Decode(w, r, &result) != nil || !agent.ValidID(result.ID) || result.Generation < 1 ||
		(result.ImageID != "" && !agent.ValidImageID(result.ImageID)) {
		fail(w, 400, "invalid command result")
		return
	}
	if !result.OK {
		switch result.Code {
		case "invalid_command", "journal_error", "interrupted", "expired", "invalid_context", "invalid_environment",
			"environment_file_failed", "build_failed", "image_unavailable", "network_failed", "start_failed",
			"unhealthy", "stop_failed", "runtime_identity_mismatch", "docker_unavailable",
			"upgrade_untrusted", "upgrade_download_failed", "upgrade_install_failed", "upgrade_digest_mismatch",
			"invalid_service", "service_action_failed", "service_volume_missing", "volume_archive_failed":
		default:
			fail(w, 400, "invalid command result code")
			return
		}
	} else if result.Code != "" {
		fail(w, 400, "invalid command result code")
		return
	}
	scope := activityScope{kind: scopePlatform}
	var observed bool
	err := a.store.Tx(func(tx *store.Tx) error {
		node, ok := authenticatedNode(tx, cert)
		if !ok {
			return errNodeAuth
		}
		c, err := tx.NodeCommand(result.ID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (c.NodeID != node.ID || c.Generation != node.Generation) {
			return errNodeAuth
		}
		if err != nil {
			return err
		}
		var command agent.Command
		if err := json.Unmarshal([]byte(c.Payload), &command); err != nil {
			return err
		}
		if command.Generation != result.Generation || result.OK && (c.Operation == "deploy") != (result.ImageID != "") {
			return store.ErrConflict
		}
		if c.State == "completed" || c.State == "failed" {
			return nil
		}
		var p store.WorkloadPlacement
		if c.Operation != "upgrade" {
			kind := "deployment"
			if c.Operation == "service" {
				kind = "service"
			}
			if c.Operation == "volume_archive" {
				kind = "volume"
			}
			p, err = tx.WorkloadPlacement(kind, command.DeploymentID)
			if err != nil {
				return err
			}
			if p.ID != c.PlacementID || p.NodeID != node.ID || p.WorkspaceID != command.WorkspaceID || p.Generation != result.Generation {
				return errNodeAuth
			}
		}
		state := "completed"
		if !result.OK {
			state = "failed"
		}
		raw, _ := json.Marshal(result)
		if err := tx.CompleteNodeCommand(c.ID, state, string(raw)); err != nil {
			return err
		}
		if c.Operation == "stop" && result.OK {
			if err := tx.SetPlacementState(p.ID, "fencing", "released"); err != nil {
				return err
			}
		}
		if c.Operation == "service" && result.OK {
			if err := observeServiceCommand(tx, p, command); err != nil {
				return err
			}
		}
		if c.Operation == "volume_archive" && result.OK {
			transfer, err := a.authorizedVolumeArchive(tx, node, c, p, command)
			if errors.Is(err, errNoNodeWork) {
				return store.ErrConflict
			}
			if err != nil {
				return err
			}
			if command.Archive.Action != "remove" && !transfer.finished.Load() {
				return store.ErrConflict
			}
			if command.Archive.Action == "extract" {
				if err := tx.SetPlacementState(p.ID, "reserved", "assigned"); err != nil {
					return err
				}
			}
			if command.Archive.Action == "remove" {
				if err := tx.SetPlacementState(p.ID, p.State, "released"); err != nil {
					return err
				}
			}
		}
		observed = true
		if c.Operation == "upgrade" {
			return writeAudit(tx, sessionIdentity{}, "", "node.upgrade."+state, node.ID, "agent", scope,
				map[string]string{"command_id": c.ID, "code": result.Code})
		}
		return writeAudit(tx, sessionIdentity{}, "", "node.command."+state, c.ID, "agent", scope,
			map[string]any{"node_id": node.ID, "deployment_id": p.TargetID, "operation": c.Operation, "code": result.Code})
	})
	if agentMutationError(w, err) {
		return
	}
	if observed {
		a.publishActivity("", scope)
	}
	w.WriteHeader(204)
}
