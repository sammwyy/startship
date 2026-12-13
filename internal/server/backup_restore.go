package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/backup"
)

type restoreSnapshot struct {
	ServiceID   string        `json:"service_id"`
	ServiceName string        `json:"service_name"`
	Engine      string        `json:"engine"`
	Version     string        `json:"version"`
	WasRunning  bool          `json:"was_running"`
	Source      backup.Target `json:"source"`
}

type restoreRun struct {
	ID              string          `json:"id"`
	WorkspaceID     string          `json:"workspace_id"`
	BackupID        string          `json:"backup_id"`
	TargetID        string          `json:"target_id"`
	Target          restoreSnapshot `json:"target"`
	ScratchVolumeID string          `json:"scratch_volume_id"`
	OldVolumeID     string          `json:"old_volume_id"`
	State           string          `json:"state"`
	Attempt         int             `json:"attempt"`
	Actor           string          `json:"actor"`
	Error           string          `json:"error"`
	ErrorCode       string          `json:"error_code"`
	CreatedAt       time.Time       `json:"created_at"`
	FinishedAt      *time.Time      `json:"finished_at"`
	ConfirmedAt     *time.Time      `json:"confirmed_at"`
	AwaitingConfirm bool            `json:"awaiting_confirmation"`
}

const restoreColumns = `id,workspace_id,backup_id,coalesce(target_id,''),target_snapshot,coalesce(scratch_volume_id,''),coalesce(old_volume_id,''),state,attempt,actor,error,coalesce(error_code,''),created_at,finished_at,confirmed_at`

func scanRestore(row scanner) (restoreRun, error) {
	var x restoreRun
	var snapshot string
	var created int64
	var finished, confirmed sql.NullInt64
	err := row.Scan(&x.ID, &x.WorkspaceID, &x.BackupID, &x.TargetID, &snapshot, &x.ScratchVolumeID, &x.OldVolumeID, &x.State, &x.Attempt, &x.Actor, &x.Error, &x.ErrorCode, &created, &finished, &confirmed)
	json.Unmarshal([]byte(snapshot), &x.Target)
	x.CreatedAt, x.FinishedAt, x.ConfirmedAt = time.Unix(created, 0).UTC(), unixPtr(finished), unixPtr(confirmed)
	x.AwaitingConfirm = (x.State == "completed" || x.State == "unknown") && x.OldVolumeID != ""
	return x, err
}

func (a *Server) restoreRun(ws, id string) (restoreRun, error) {
	return scanRestore(a.store.DB.QueryRow("SELECT "+restoreColumns+" FROM restore_runs WHERE id=? AND workspace_id=?", id, ws))
}

func (a *Server) restoreRuns(ws string, limit int) ([]restoreRun, error) {
	rows, err := a.store.DB.Query("SELECT "+restoreColumns+" FROM restore_runs WHERE workspace_id=? ORDER BY created_at DESC, id DESC LIMIT ?", ws, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []restoreRun{}
	for rows.Next() {
		x, err := scanRestore(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (a *Server) setRestoreState(id, to string) {
	a.store.DB.Exec("UPDATE restore_runs SET state=?, lease_until=? WHERE id=?", to, time.Now().Add(backupLease).Unix(), id)
}

// startRestore validates a restore and records its intent; the restore runs in the background.
func (a *Server) startRestore(ws, backupID, serviceID, actor string) (restoreRun, int, error) {
	b, err := a.backupRun(ws, backupID)
	if err != nil {
		return restoreRun{}, 404, errors.New("backup not found")
	}
	if b.State != "completed" || b.Manifest == nil {
		return restoreRun{}, 409, errors.New("backup is not complete")
	}
	if serviceID == "" {
		serviceID = b.Target.ResourceID
	}
	s, err := getResource[Service](a, "services", serviceID)
	if err != nil || s.WorkspaceID != ws {
		return restoreRun{}, 404, errors.New("service not found")
	}
	m := b.Manifest
	if s.VolumeID == "" {
		return restoreRun{}, 400, errors.New("service has no persistent volume")
	}
	if m.Target.Kind != "managed_service" || m.Target.Engine != s.Engine || m.Target.EngineVersion != s.Version {
		return restoreRun{}, 400, errors.New("backup was taken from " + m.Target.Engine + " " + m.Target.EngineVersion + "; restore needs a service with the same engine and version")
	}
	target, err := a.ensureServiceTarget(s)
	if err != nil {
		return restoreRun{}, 500, err
	}
	var busy bool
	a.store.DB.QueryRow(`SELECT EXISTS (SELECT 1 FROM restore_runs WHERE target_id=? AND (state IN ('queued','verifying','restoring','validating','switching','unknown') OR old_volume_id IS NOT NULL))`, target).Scan(&busy)
	if busy {
		return restoreRun{}, 409, errors.New("this service has a restore in progress or awaiting confirmation")
	}
	snap, _ := json.Marshal(restoreSnapshot{ServiceID: s.ID, ServiceName: s.Name, Engine: s.Engine, Version: s.Version, WasRunning: s.Status == "running", Source: m.Target})
	id := randomID()
	if _, err := a.store.DB.Exec(`INSERT INTO restore_runs(id,workspace_id,backup_id,target_id,target_snapshot,state,actor,created_at) VALUES(?,?,?,?,?,'queued',?,?)`,
		id, ws, b.ID, target, string(snap), actor, time.Now().Unix()); err != nil {
		return restoreRun{}, 500, err
	}
	go a.executeRestore(id)
	a.restoresChanged(ws)
	x, err := a.restoreRun(ws, id)
	return x, 202, err
}

func (a *Server) failRestore(x restoreRun, code string, err error) {
	a.store.DB.Exec("UPDATE restore_runs SET state='failed', finished_at=?, lease_until=NULL, error=?, error_code=? WHERE id=?", time.Now().Unix(), err.Error(), code, x.ID)
	a.audit(context.Background(), x.Actor, "restore.failed", x.Target.ServiceName, scopeWorkspace, x.WorkspaceID, map[string]string{"restore_id": x.ID, "backup_id": x.BackupID, "error_code": code})
	a.dispatchWorkspaceNotification(x.WorkspaceID, restoreFailed, x.Target.ServiceName+": restore failed: "+err.Error())
	a.restoresChanged(x.WorkspaceID)
}

func (a *Server) removeScratchVolume(id string) {
	if id == "" {
		return
	}
	if v, err := getResource[Volume](a, "volumes", id); err == nil {
		if v.NodeID != "" {
			return
		}
		a.serviceDocker("volume", "rm", volumeName(id))
		a.deleteResource("volumes", id, v.WorkspaceID)
	}
}

// executeRestore verifies the backup, extracts it into a new scratch volume,
// swaps the service onto it and checks the service starts. The previous
// volume is kept until the operator confirms or rolls back.
func (a *Server) executeRestore(id string) {
	x, err := a.restoreRunByID(id)
	if err != nil {
		return
	}
	defer a.restoresChanged(x.WorkspaceID)
	lock := serviceLock(x.Target.ServiceID)
	lock.Lock()
	defer lock.Unlock()
	a.store.DB.Exec("UPDATE restore_runs SET attempt=attempt+1 WHERE id=?", id)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	go a.renewLease(ctx, "restore_runs", id)
	b, err := a.backupRun(x.WorkspaceID, x.BackupID)
	if err != nil || b.Manifest == nil {
		a.failRestore(x, "missing_backup", errors.New("backup is no longer available"))
		return
	}
	a.setRestoreState(id, "verifying")
	a.restoresChanged(x.WorkspaceID)
	if err := a.checkBackupRun(b, false); err != nil {
		a.failRestore(x, "verify_failed", errors.New("backup failed verification: "+err.Error()))
		return
	}
	s, err := getResource[Service](a, "services", x.Target.ServiceID)
	if err != nil || s.WorkspaceID != x.WorkspaceID || s.VolumeID == "" || s.Engine != b.Manifest.Target.Engine || s.Version != b.Manifest.Target.EngineVersion {
		a.failRestore(x, "target_changed", errors.New("service changed or was removed"))
		return
	}
	if s.NodeID != "" {
		a.executeAgentRestore(ctx, x, b, s)
		return
	}
	st, prefix, err := a.runStore(b)
	if err != nil {
		a.failRestore(x, "download", err)
		return
	}
	r, err := st.Get(ctx, backup.ArchiveKey(prefix, b.Manifest.BackupID))
	if err != nil {
		a.failRestore(x, "download", err)
		return
	}
	archive, err := stageRestoreArchive(a.data, *b.Manifest, r)
	r.Close()
	if err != nil {
		a.failRestore(x, "verify_failed", err)
		return
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	if err := a.ensureBackupImage(); err != nil {
		a.failRestore(x, "image", err)
		return
	}
	a.setRestoreState(id, "restoring")
	a.restoresChanged(x.WorkspaceID)
	scratch := Volume{ID: randomID(), WorkspaceID: s.WorkspaceID, Name: s.Name + "-restore-" + id[:6], Purpose: volumePurposeRestore, Created: time.Now().UTC(), CreatedBy: x.Actor}
	if _, err := a.serviceDocker("volume", "create", volumeName(scratch.ID)); err != nil {
		a.failRestore(x, "scratch_volume", err)
		return
	}
	a.saveVolume(scratch)
	a.store.DB.Exec("UPDATE restore_runs SET scratch_volume_id=? WHERE id=?", scratch.ID, id)
	err = a.dockerWithInput(ctx, archive, "run", "--rm", "-i", "--label", "startship.managed=true", "--network", "none", "-v", volumeName(scratch.ID)+":/data", backupImage(), "tar", "-xzf", "-", "-C", "/data")
	if err != nil {
		a.removeScratchVolume(scratch.ID)
		a.failRestore(x, "extract", err)
		return
	}
	a.staleVolumeSizes()
	a.setRestoreState(id, "switching")
	a.restoresChanged(x.WorkspaceID)
	s, _ = getResource[Service](a, "services", s.ID)
	wasRunning := s.Status == "running" || s.Status == "starting"
	if _, err := a.serviceDocker("stop", serviceContainer(s.ID)); err != nil && !missingContainer(err) {
		a.removeScratchVolume(scratch.ID)
		a.failRestore(x, "stop", err)
		return
	}
	old := s.VolumeID
	if err := a.attachServiceVolume(s, old, scratch.ID); err != nil {
		a.removeScratchVolume(scratch.ID)
		a.failRestore(x, "switch", err)
		return
	}
	a.store.DB.Exec("UPDATE restore_runs SET old_volume_id=? WHERE id=?", old, id)
	a.setRestoreState(id, "validating")
	a.restoresChanged(x.WorkspaceID)
	if wasRunning {
		if err := a.startServiceAndWait(s.ID); err != nil {
			s, _ = getResource[Service](a, "services", s.ID)
			a.serviceDocker("stop", serviceContainer(s.ID))
			a.attachServiceVolume(s, scratch.ID, old)
			a.serviceAction(s.ID, "recreate")
			a.removeScratchVolume(scratch.ID)
			a.store.DB.Exec("UPDATE restore_runs SET old_volume_id=NULL WHERE id=?", id)
			a.failRestore(x, "validation", errors.New("service did not start on the restored data, so its previous data was attached again: "+err.Error()))
			return
		}
	} else {
		s, _ = getResource[Service](a, "services", s.ID)
		s.Status = "stopped"
		a.saveService(s)
	}
	a.store.DB.Exec("UPDATE restore_runs SET state='completed', finished_at=?, lease_until=NULL WHERE id=?", time.Now().Unix(), id)
	a.audit(context.Background(), x.Actor, "restore.completed", s.Name, scopeWorkspace, x.WorkspaceID, map[string]string{"restore_id": id, "backup_id": b.ID, "previous_volume_id": old, "volume_id": scratch.ID})
	a.dispatchWorkspaceNotification(x.WorkspaceID, restoreCompleted, s.Name+": restore completed; confirm it to remove the previous data")
}

func stageRestoreArchive(dir string, m backup.Manifest, archive io.Reader) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".startship-restore-")
	if err != nil {
		return nil, err
	}
	if _, err = backup.VerifyArchive(m, io.TeeReader(archive, f), backup.DefaultLimits); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

func missingContainer(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such container") || strings.Contains(msg, "no such object")
}

// attachServiceVolume moves a service from one volume to another. The
// detached volume is kept and marked as a previous restore copy.
func (a *Server) attachServiceVolume(s Service, from, to string) error {
	next, err := getResource[Volume](a, "volumes", to)
	if err != nil {
		return err
	}
	if prev, err := getResource[Volume](a, "volumes", from); err == nil {
		prev.ServiceID, prev.Purpose = "", volumePurposePrevious
		if err := a.saveVolume(prev); err != nil {
			return err
		}
	}
	next.ServiceID, next.Purpose = s.ID, ""
	if err := a.saveVolume(next); err != nil {
		return err
	}
	s.VolumeID, s.Status = to, "restoring"
	return a.saveService(s)
}

func (a *Server) startServiceAndWait(id string) error {
	if err := a.serviceAction(id, "recreate"); err != nil {
		return err
	}
	deadline := time.Now().Add(restoreReadyTimeout)
	for {
		out, err := a.serviceDocker("inspect", "--format", "{{.State.Running}} {{if .State.Health}}{{.State.Health.Status}}{{end}}", serviceContainer(id))
		fields := strings.Fields(out)
		if err == nil && len(fields) > 0 && fields[0] == "true" && (len(fields) == 1 || fields[1] == "healthy") {
			return nil
		}
		if len(fields) > 1 && fields[1] == "unhealthy" {
			return errors.New("service is unhealthy")
		}
		if time.Now().After(deadline) {
			return errors.New("service did not become ready")
		}
		time.Sleep(time.Second)
	}
}

var restoreReadyTimeout = 2 * time.Minute

func (a *Server) restoreRunByID(id string) (restoreRun, error) {
	return scanRestore(a.store.DB.QueryRow("SELECT "+restoreColumns+" FROM restore_runs WHERE id=?", id))
}

// confirmRestore deletes the data a completed restore replaced.
func (a *Server) confirmRestore(x restoreRun, uid string) (int, error) {
	if !x.AwaitingConfirm {
		return 409, errors.New("restore is not awaiting confirmation")
	}
	s, err := getResource[Service](a, "services", x.Target.ServiceID)
	if err == nil && s.WorkspaceID == x.WorkspaceID && s.NodeID != "" {
		lock := serviceLock(s.ID)
		if !lock.TryLock() {
			return 409, errors.New("service is busy")
		}
		defer lock.Unlock()
		s, err = getResource[Service](a, "services", s.ID)
		if err != nil || s.VolumeID != x.ScratchVolumeID || s.Status == "restoring" {
			return 409, errors.New("the service has not confirmed its restored volume")
		}
		if err := a.removeAgentRestoreVolume(s, x.OldVolumeID); err != nil {
			return 409, err
		}
	} else {
		if v, err := getResource[Volume](a, "volumes", x.OldVolumeID); err == nil && v.NodeID != "" {
			return 409, errors.New("cannot confirm without the service on its pinned node")
		}
		if _, err := a.serviceDocker("volume", "rm", volumeName(x.OldVolumeID)); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such volume") {
			return 500, err
		}
		a.deleteResource("volumes", x.OldVolumeID, x.WorkspaceID)
	}
	a.store.DB.Exec("UPDATE restore_runs SET old_volume_id=NULL, confirmed_at=? WHERE id=?", time.Now().Unix(), x.ID)
	a.staleVolumeSizes()
	a.audit(context.Background(), uid, "restore.confirmed", x.Target.ServiceName, scopeWorkspace, x.WorkspaceID, map[string]string{"restore_id": x.ID, "removed_volume_id": x.OldVolumeID})
	a.restoresChanged(x.WorkspaceID)
	return 200, nil
}

// rollbackRestore puts the previous data back and removes the restored copy.
func (a *Server) rollbackRestore(x restoreRun, uid string) (int, error) {
	if !x.AwaitingConfirm {
		return 409, errors.New("restore is not awaiting confirmation")
	}
	s, err := getResource[Service](a, "services", x.Target.ServiceID)
	if err != nil || s.VolumeID != x.ScratchVolumeID {
		return 409, errors.New("the service no longer uses the restored volume")
	}
	lock := serviceLock(s.ID)
	if !lock.TryLock() {
		return 409, errors.New("service is busy")
	}
	go func() {
		defer lock.Unlock()
		s, _ := getResource[Service](a, "services", x.Target.ServiceID)
		if s.NodeID != "" {
			a.rollbackAgentRestore(x, s, uid)
			return
		}
		running := s.Status == "running"
		a.serviceDocker("stop", serviceContainer(s.ID))
		if err := a.attachServiceVolume(s, x.ScratchVolumeID, x.OldVolumeID); err != nil {
			return
		}
		if running {
			a.serviceAction(s.ID, "recreate")
		} else {
			s, _ = getResource[Service](a, "services", s.ID)
			s.Status = "stopped"
			a.saveService(s)
		}
		a.removeScratchVolume(x.ScratchVolumeID)
		a.store.DB.Exec("UPDATE restore_runs SET old_volume_id=NULL, confirmed_at=?, error_code='rolled_back', error='rolled back to the previous data' WHERE id=?", time.Now().Unix(), x.ID)
		a.audit(context.Background(), uid, "restore.rolled_back", s.Name, scopeWorkspace, x.WorkspaceID, map[string]string{"restore_id": x.ID})
		a.restoresChanged(x.WorkspaceID)
	}()
	return 202, nil
}

func (a *Server) reconcileRestores() {
	now := time.Now().Unix()
	rows, err := a.store.DB.Query("SELECT id,coalesce(scratch_volume_id,''),state FROM restore_runs WHERE state IN ('queued','verifying','restoring')")
	if err == nil {
		type row struct{ id, scratch, state string }
		list := []row{}
		for rows.Next() {
			var r row
			if rows.Scan(&r.id, &r.scratch, &r.state) == nil {
				list = append(list, r)
			}
		}
		rows.Close()
		for _, r := range list {
			if r.state == "restoring" {
				a.removeScratchVolume(r.scratch)
			}
			a.store.DB.Exec("UPDATE restore_runs SET state='failed', finished_at=?, lease_until=NULL, error='interrupted by a daemon restart before the service was changed', error_code='interrupted' WHERE id=?", now, r.id)
		}
	}
	a.store.DB.Exec(`UPDATE restore_runs SET state='unknown', finished_at=?, lease_until=NULL, error_code='interrupted',
		error='interrupted by a daemon restart while switching volumes; check the service, then confirm or roll back' WHERE state IN ('switching','validating')`, now)
}
