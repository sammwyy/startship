package server

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/backup"
	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) executeAgentRestore(ctx context.Context, x restoreRun, b backupRun, s Service) {
	if s.Status != "running" && s.Status != "stopped" {
		a.failRestore(x, "target_changed", errors.New("agent service state is not known"))
		return
	}
	a.setRestoreState(x.ID, "restoring")
	a.restoresChanged(x.WorkspaceID)
	scratch := Volume{ID: randomID(), WorkspaceID: s.WorkspaceID, NodeID: s.NodeID, Name: s.Name + "-restore-" + x.ID[:6],
		Purpose: volumePurposeRestore, Created: time.Now().UTC(), CreatedBy: x.Actor}
	raw, err := json.Marshal(scratch)
	if err == nil {
		err = a.store.Tx(func(tx *store.Tx) error {
			if _, err := tx.Exec("INSERT INTO volumes VALUES(?,?,?)", scratch.ID, scratch.WorkspaceID, string(raw)); err != nil {
				return err
			}
			if err := reserveAgentResource(tx, "volume", scratch.ID, scratch.WorkspaceID, scratch.NodeID); err != nil {
				return err
			}
			_, err := tx.Exec("UPDATE restore_runs SET scratch_volume_id=? WHERE id=?", scratch.ID, x.ID)
			return err
		})
	}
	if err != nil {
		a.failRestore(x, "scratch_volume", err)
		return
	}
	a.store.Notify(Record{Kind: "volumes", ID: scratch.ID, WorkspaceID: scratch.WorkspaceID})
	st, prefix, err := a.runStore(b)
	if err == nil {
		var archiveErr error
		reader, getErr := st.Get(ctx, backup.ArchiveKey(prefix, b.Manifest.BackupID))
		if getErr == nil {
			archiveErr = a.runVolumeArchive(ctx, s, scratch.ID, agent.ArchiveCommand{Action: "extract", Manifest: b.Manifest}, reader, nil)
			reader.Close()
		}
		err = errors.Join(getErr, archiveErr)
	}
	if err != nil {
		_ = a.removeAgentRestoreVolume(s, scratch.ID)
		a.failRestore(x, "extract", err)
		return
	}
	a.setRestoreState(x.ID, "switching")
	a.restoresChanged(x.WorkspaceID)
	wasRunning := s.Status == "running"
	old := s.VolumeID
	if err := a.remoteServiceOperation(ctx, s, "detach"); err != nil {
		_ = a.removeAgentRestoreVolume(s, scratch.ID)
		a.failRestore(x, "stop", err)
		return
	}
	if err := a.switchAgentRestoreVolume(&s, scratch.ID, x.ID, old); err != nil {
		a.failRestore(x, "switch", err)
		return
	}
	a.setRestoreState(x.ID, "validating")
	a.restoresChanged(x.WorkspaceID)
	if err := a.finishAgentRestoreService(ctx, s, wasRunning); err != nil {
		// Both disks remain pinned; the operator can retry rollback when the agent is reachable.
		a.store.DB.Exec(`UPDATE restore_runs SET state='unknown', finished_at=unixepoch(), lease_until=NULL,
			error_code='validation', error='Could not verify the restored agent service. Previous data is retained for rollback.' WHERE id=?`, x.ID)
		return
	}
	a.store.DB.Exec("UPDATE restore_runs SET state='completed', finished_at=unixepoch(), lease_until=NULL WHERE id=?", x.ID)
	a.audit(ctx, x.Actor, "restore.completed", s.Name, scopeWorkspace, s.WorkspaceID,
		map[string]string{"restore_id": x.ID, "backup_id": b.ID, "previous_volume_id": old, "volume_id": scratch.ID})
	a.dispatchWorkspaceNotification(s.WorkspaceID, restoreCompleted, s.Name+": restore completed; confirm it to remove the previous data")
}

func (a *Server) switchAgentRestoreVolume(s *Service, to, restoreID, previous string) error {
	from := s.VolumeID
	next := *s
	next.VolumeID, next.Status, next.Container, next.Updated = to, "restoring", "", time.Now().UTC()
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	err = a.store.Tx(func(tx *store.Tx) error {
		for _, id := range []string{from, to} {
			p, err := tx.WorkloadPlacement("volume", id)
			if err != nil {
				return err
			}
			if p.NodeID != s.NodeID || p.WorkspaceID != s.WorkspaceID || p.State != "assigned" {
				return store.ErrInvalidScope
			}
		}
		res, err := tx.Exec(`UPDATE volumes SET body=json_set(body,'$.service_id',?,'$.purpose',?) WHERE workspace_id=? AND id=?
			AND json_extract(body,'$.node_id')=? AND json_extract(body,'$.service_id')=?`, "", volumePurposePrevious, s.WorkspaceID, from, s.NodeID, s.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return store.ErrConflict
		}
		res, err = tx.Exec(`UPDATE volumes SET body=json_set(body,'$.service_id',?,'$.purpose','') WHERE workspace_id=? AND id=?
			AND json_extract(body,'$.node_id')=? AND COALESCE(json_extract(body,'$.service_id'),'')=''`, s.ID, s.WorkspaceID, to, s.NodeID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return store.ErrConflict
		}
		if _, err := tx.Exec("UPDATE services SET body=? WHERE workspace_id=? AND id=?", string(raw), s.WorkspaceID, s.ID); err != nil {
			return err
		}
		if previous != "" {
			_, err := tx.Exec("UPDATE restore_runs SET old_volume_id=? WHERE id=?", previous, restoreID)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	*s = next
	a.store.Notify(Record{Kind: "services", ID: s.ID, WorkspaceID: s.WorkspaceID})
	for _, id := range []string{from, to} {
		a.store.Notify(Record{Kind: "volumes", ID: id, WorkspaceID: s.WorkspaceID})
	}
	return nil
}

func (a *Server) finishAgentRestoreService(ctx context.Context, s Service, running bool) error {
	s.Status, s.LastError = "stopped", ""
	if running {
		if err := a.remoteServiceOperation(ctx, s, "recreate"); err != nil {
			return err
		}
		deadline := time.Now().Add(restoreReadyTimeout)
		for {
			if err := a.remoteServiceOperation(ctx, s, "ready"); err == nil {
				break
			} else if ctx.Err() != nil || time.Now().After(deadline) {
				return err
			}
		}
		s.Status, s.Container = "running", s.ID
	}
	return a.saveService(s)
}

func (a *Server) removeAgentRestoreVolume(s Service, id string) error {
	err := a.runVolumeArchive(context.Background(), s, id, agent.ArchiveCommand{Action: "remove"}, nil, nil)
	if err == nil {
		a.deleteResource("volumes", id, s.WorkspaceID)
	}
	return err
}

func (a *Server) rollbackAgentRestore(x restoreRun, s Service, uid string) {
	ctx := context.Background()
	if s.VolumeID != x.ScratchVolumeID {
		return
	}
	running := s.Status == "running" || s.Status == "restoring" && x.Target.WasRunning
	if err := a.remoteServiceOperation(ctx, s, "detach"); err != nil {
		return
	}
	if err := a.switchAgentRestoreVolume(&s, x.OldVolumeID, "", ""); err != nil {
		return
	}
	if err := a.finishAgentRestoreService(ctx, s, running); err != nil {
		a.store.DB.Exec(`UPDATE restore_runs SET state='unknown', error_code='rollback_validation',
			error='Previous data is attached but the service could not be verified.' WHERE id=?`, x.ID)
		return
	}
	_ = a.removeAgentRestoreVolume(s, x.ScratchVolumeID)
	a.store.DB.Exec("UPDATE restore_runs SET old_volume_id=NULL, confirmed_at=unixepoch(), error_code='rolled_back', error='rolled back to the previous data' WHERE id=?", x.ID)
	a.audit(ctx, uid, "restore.rolled_back", s.Name, scopeWorkspace, s.WorkspaceID, map[string]string{"restore_id": x.ID})
	a.restoresChanged(x.WorkspaceID)
}
