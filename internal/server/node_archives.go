package server

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

type nodeArchive struct {
	ctx      context.Context
	action   string
	service  Service
	reader   io.Reader
	writer   io.Writer
	claimed  atomic.Bool
	finished atomic.Bool
}

func (a *Server) authorizedVolumeArchive(tx *store.Tx, n store.Node, row store.NodeCommand, p store.WorkloadPlacement, cmd agent.Command) (*nodeArchive, error) {
	if !a.agents.available() || cmd.Archive == nil || row.Operation != "volume_archive" || row.NodeID != n.ID ||
		row.Generation != n.Generation || row.PlacementID != p.ID || row.Deadline <= time.Now().Unix() ||
		p.NodeID != n.ID || p.TargetID != cmd.DeploymentID || p.Generation != cmd.Generation || p.WorkspaceID != cmd.WorkspaceID {
		return nil, errNoNodeWork
	}
	value, ok := a.agents.archives.Load(cmd.ID)
	if !ok {
		return nil, errNoNodeWork
	}
	transfer := value.(*nodeArchive)
	s := transfer.service
	if transfer.ctx.Err() != nil || transfer.action != cmd.Archive.Action || s.NodeID != n.ID || s.WorkspaceID != p.WorkspaceID {
		return nil, errNoNodeWork
	}
	if err := checkServiceNode(tx, n, p.WorkspaceID, true); err != nil {
		if isRemotePlacementError(err) {
			return nil, errNoNodeWork
		}
		return nil, err
	}
	var capable, linked bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_inventory WHERE node_id=? AND node_generation=? AND archives=1),
		EXISTS(SELECT 1 FROM volumes v JOIN services s ON s.id=? AND s.workspace_id=v.workspace_id
		WHERE v.id=? AND v.workspace_id=? AND json_extract(v.body,'$.node_id')=?
		AND json_extract(s.body,'$.node_id')=? AND (
		(?='capture' AND json_extract(s.body,'$.volume_id')=v.id AND json_extract(v.body,'$.service_id')=s.id)
		OR (?='extract' AND COALESCE(json_extract(v.body,'$.service_id'),'')='' AND json_extract(v.body,'$.purpose')='restore')
		OR (?='remove' AND COALESCE(json_extract(v.body,'$.service_id'),'')='' AND json_extract(v.body,'$.purpose') IN ('restore','restore-previous')))
		)`, n.ID, n.Generation, s.ID, p.TargetID, s.WorkspaceID, n.ID, n.ID,
		transfer.action, transfer.action, transfer.action).Scan(&capable, &linked)
	if err != nil {
		return nil, err
	}
	if !capable || !linked || transfer.action == "capture" && p.State != "assigned" || transfer.action == "extract" && p.State != "reserved" {
		return nil, errNoNodeWork
	}
	return transfer, nil
}

func (a *Server) runVolumeArchive(ctx context.Context, s Service, volumeID string, archive agent.ArchiveCommand, in io.Reader, out io.Writer) error {
	if !a.agents.available() {
		return store.ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 24*time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	cmd := agent.Command{ID: store.RandomID(), Operation: "volume_archive", DeploymentID: volumeID, WorkspaceID: s.WorkspaceID,
		Archive: &archive, Deadline: deadline.Unix()}
	transfer := &nodeArchive{ctx: ctx, action: archive.Action, service: s, reader: in, writer: out}
	a.agents.archives.Store(cmd.ID, transfer)
	defer a.agents.archives.Delete(cmd.ID)
	if err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.WorkloadPlacement("volume", volumeID)
		if err != nil {
			return err
		}
		n, err := tx.Node(p.NodeID)
		if err != nil {
			return err
		}
		cmd.Generation = p.Generation
		row := store.NodeCommand{ID: cmd.ID, Operation: cmd.Operation, NodeID: n.ID, PlacementID: p.ID, Generation: n.Generation, Deadline: cmd.Deadline}
		if _, err := a.authorizedVolumeArchive(tx, n, row, p, cmd); err != nil {
			return err
		}
		return enqueueNodeCommand(tx, n, p, cmd)
	}); err != nil {
		return err
	}
	return a.awaitRemoteOperation(ctx, cmd)
}

func (a *Server) serveVolumeArchive(w http.ResponseWriter, r *http.Request, cert *x509.Certificate, path string) {
	id, action, ok := strings.Cut(path, "/")
	if !ok || !agent.ValidID(id) || action != "capture" && action != "extract" {
		fail(w, 404, "archive not found")
		return
	}
	transfer, deadline, err := a.lookupVolumeArchive(cert, id, action)
	if err != nil || !transfer.claimed.CompareAndSwap(false, true) {
		fail(w, 403, "archive unavailable")
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
	w.Header().Set("Cache-Control", "no-store")
	if action == "capture" {
		n, err := io.Copy(transfer.writer, http.MaxBytesReader(w, r.Body, agent.MaxVolumeArchive))
		if err != nil || n == 0 || transfer.ctx.Err() != nil {
			fail(w, 422, "archive capture failed")
			return
		}
		transfer.finished.Store(true)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	n, err := io.Copy(w, transfer.reader)
	if err == nil && n > 0 && transfer.ctx.Err() == nil {
		transfer.finished.Store(true)
	}
}

func (a *Server) lookupVolumeArchive(cert *x509.Certificate, id, action string) (*nodeArchive, time.Time, error) {
	var transfer *nodeArchive
	var deadline time.Time
	err := a.store.Tx(func(tx *store.Tx) error {
		n, ok := authenticatedNode(tx, cert)
		if !ok {
			return errNodeAuth
		}
		row, err := tx.NodeCommand(id)
		if err != nil || row.State != "sent" || row.Operation != "volume_archive" {
			return errNoNodeWork
		}
		var cmd agent.Command
		if err := json.Unmarshal([]byte(row.Payload), &cmd); err != nil || cmd.Archive == nil || cmd.Archive.Action != action {
			return errNoNodeWork
		}
		p, err := tx.WorkloadPlacement("volume", cmd.DeploymentID)
		if err != nil {
			return err
		}
		transfer, err = a.authorizedVolumeArchive(tx, n, row, p, cmd)
		deadline = time.Unix(row.Deadline, 0)
		return err
	})
	return transfer, deadline, err
}
