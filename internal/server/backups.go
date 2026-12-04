package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/backup"
	"github.com/sammwyy/startship/internal/cron"
	"github.com/sammwyy/startship/internal/store"
	"github.com/sammwyy/startship/internal/version"
)

const (
	backupAdapter         = "service-volume"
	backupMaxAttempts     = 5
	backupLease           = 90 * time.Second
	backupWorkers         = 2
	volumePurposeRestore  = "restore"
	volumePurposePrevious = "restore-previous"
)

var backupRunningStates = []string{"capturing", "uploading", "verifying"}

func backupImage() string {
	if v := os.Getenv("STARTSHIP_BACKUP_IMAGE"); v != "" {
		return v
	}
	return "busybox:1.37"
}

type backupPolicy struct {
	ID            string     `json:"id"`
	TargetID      string     `json:"target_id"`
	DestinationID string     `json:"destination_id"`
	Enabled       bool       `json:"enabled"`
	Schedule      string     `json:"schedule"`
	Timezone      string     `json:"timezone"`
	Description   string     `json:"description"`
	NextDue       *time.Time `json:"next_due"`
	KeepCount     int        `json:"keep_count"`
	KeepDays      int        `json:"keep_days"`
	BeforeDeploy  string     `json:"before_deploy"`
	Consistency   string     `json:"consistency"`
	VerifyMode    string     `json:"verify_mode"`
}

type backupTarget struct {
	ID            string        `json:"id"`
	WorkspaceID   string        `json:"workspace_id"`
	EnvironmentID string        `json:"environment_id,omitempty"`
	Kind          string        `json:"kind"`
	ResourceID    string        `json:"resource_id"`
	Adapter       string        `json:"adapter"`
	Name          string        `json:"name"`
	Engine        string        `json:"engine"`
	Version       string        `json:"version"`
	Available     bool          `json:"available"`
	Policy        *backupPolicy `json:"policy"`
	LastSuccess   *time.Time    `json:"last_success"`
	LastState     string        `json:"last_state"`
}

type backupRunSnapshot struct {
	Target      backup.Target `json:"target"`
	Adapter     string        `json:"adapter"`
	Consistency string        `json:"consistency"`
	VerifyMode  string        `json:"verify_mode"`
}

type backupRun struct {
	ID              string           `json:"id"`
	WorkspaceID     string           `json:"workspace_id"`
	DestinationID   string           `json:"destination_id"`
	DestinationName string           `json:"destination_name"`
	DestinationKind string           `json:"destination_kind"`
	TargetID        string           `json:"target_id"`
	PolicyID        string           `json:"policy_id"`
	Target          backup.Target    `json:"target"`
	Adapter         string           `json:"adapter"`
	Consistency     string           `json:"consistency"`
	VerifyMode      string           `json:"verify_mode"`
	DeploymentID    string           `json:"deployment_id,omitempty"`
	Trigger         string           `json:"trigger"`
	State           string           `json:"state"`
	ObjectKey       string           `json:"object_key"`
	Manifest        *backup.Manifest `json:"manifest"`
	Digest          string           `json:"digest"`
	SizeBytes       int64            `json:"size_bytes"`
	Pinned          bool             `json:"pinned"`
	CreatedAt       time.Time        `json:"created_at"`
	VerifiedAt      *time.Time       `json:"verified_at"`
	FinishedAt      *time.Time       `json:"finished_at"`
	RetryAt         *time.Time       `json:"retry_at"`
	Attempt         int              `json:"attempt"`
	Error           string           `json:"error"`
	ErrorCode       string           `json:"error_code"`
	Actor           string           `json:"actor"`
	Stale           bool             `json:"stale"`
}

const runColumns = `r.id,r.workspace_id,r.destination_id,coalesce(d.name,''),coalesce(d.kind,''),coalesce(r.target_id,''),coalesce(r.policy_id,''),
	r.target_snapshot,coalesce(r.deployment_id,''),r.trigger,r.state,coalesce(r.object_key,''),coalesce(r.manifest,''),coalesce(r.digest,''),
	coalesce(r.size_bytes,0),r.pinned,r.created_at,r.verified_at,r.finished_at,r.retry_at,r.lease_until,r.attempt,r.error,coalesce(r.error_code,''),r.actor`

const runFrom = " FROM backup_runs r LEFT JOIN backup_destinations d ON d.id=r.destination_id "

func scanRun(row scanner) (backupRun, error) {
	var b backupRun
	var snapshot, manifest string
	var created int64
	var verified, finished, retry, lease sql.NullInt64
	err := row.Scan(&b.ID, &b.WorkspaceID, &b.DestinationID, &b.DestinationName, &b.DestinationKind, &b.TargetID, &b.PolicyID,
		&snapshot, &b.DeploymentID, &b.Trigger, &b.State, &b.ObjectKey, &manifest, &b.Digest,
		&b.SizeBytes, &b.Pinned, &created, &verified, &finished, &retry, &lease, &b.Attempt, &b.Error, &b.ErrorCode, &b.Actor)
	if err != nil {
		return b, err
	}
	var snap backupRunSnapshot
	json.Unmarshal([]byte(snapshot), &snap)
	b.Target, b.Adapter, b.Consistency, b.VerifyMode = snap.Target, snap.Adapter, snap.Consistency, snap.VerifyMode
	if manifest != "" {
		var m backup.Manifest
		if json.Unmarshal([]byte(manifest), &m) == nil {
			b.Manifest = &m
			b.Consistency = m.Consistency
		}
	}
	b.CreatedAt, b.VerifiedAt, b.FinishedAt, b.RetryAt = time.Unix(created, 0).UTC(), unixPtr(verified), unixPtr(finished), unixPtr(retry)
	if lease.Valid && contains(backupRunningStates, b.State) && lease.Int64 < time.Now().Unix() {
		b.Stale = true
	}
	return b, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (a *Server) backupRun(ws, id string) (backupRun, error) {
	return scanRun(a.store.DB.QueryRow("SELECT "+runColumns+runFrom+"WHERE r.id=? AND r.workspace_id=?", id, ws))
}

func (a *Server) backupRunByID(id string) (backupRun, error) {
	return scanRun(a.store.DB.QueryRow("SELECT "+runColumns+runFrom+"WHERE r.id=?", id))
}

type runCursor struct {
	at int64
	id string
}

func parseRunCursor(v string) (*runCursor, error) {
	if v == "" {
		return nil, nil
	}
	at, id, ok := strings.Cut(v, ":")
	n, err := strconv.ParseInt(at, 10, 64)
	if !ok || err != nil || id == "" {
		return nil, errors.New("invalid cursor")
	}
	return &runCursor{n, id}, nil
}

// backupRuns lists a workspace's catalog newest first, optionally for one target.
func (a *Server) backupRuns(ws, target string, limit int, cursor *runCursor) ([]backupRun, string, error) {
	q, args := "SELECT "+runColumns+runFrom+"WHERE r.workspace_id=?", []any{ws}
	if target != "" {
		q, args = q+" AND r.target_id=?", append(args, target)
	}
	if cursor != nil {
		q, args = q+" AND (r.created_at<? OR r.created_at=? AND r.id<?)", append(args, cursor.at, cursor.at, cursor.id)
	}
	rows, err := a.store.DB.Query(q+" ORDER BY r.created_at DESC, r.id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []backupRun{}
	for rows.Next() {
		b, err := scanRun(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, b)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = fmt.Sprintf("%d:%s", last.CreatedAt.Unix(), last.ID)
	}
	return out, next, rows.Err()
}

const policyColumns = "id,target_id,destination_id,enabled,coalesce(schedule,''),next_due,keep_count,keep_days,before_deploy,consistency,verify_mode,settings"

func scanPolicy(row scanner) (backupPolicy, error) {
	var p backupPolicy
	var next sql.NullInt64
	var settings string
	err := row.Scan(&p.ID, &p.TargetID, &p.DestinationID, &p.Enabled, &p.Schedule, &next, &p.KeepCount, &p.KeepDays, &p.BeforeDeploy, &p.Consistency, &p.VerifyMode, &settings)
	var s struct {
		Timezone string `json:"timezone"`
	}
	json.Unmarshal([]byte(settings), &s)
	p.Timezone, p.NextDue = s.Timezone, unixPtr(next)
	if p.Timezone == "" {
		p.Timezone = "UTC"
	}
	if sched, err := cron.Parse(p.Schedule); err == nil && p.Schedule != "" {
		p.Description = sched.Describe() + " (" + p.Timezone + ")"
	} else {
		p.Description = "Manual only"
	}
	return p, err
}

func (a *Server) backupPolicy(targetID string) (*backupPolicy, error) {
	p, err := scanPolicy(a.store.DB.QueryRow("SELECT "+policyColumns+" FROM backup_policies WHERE target_id=?", targetID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (a *Server) backupTargetView(id, ws, envID, kind, resource, adapter string) backupTarget {
	t := backupTarget{ID: id, WorkspaceID: ws, EnvironmentID: envID, Kind: kind, ResourceID: resource, Adapter: adapter}
	if s, err := getResource[Service](a, "services", resource); err == nil && s.WorkspaceID == ws {
		t.Name, t.Engine, t.Version, t.Available = s.Name, s.Engine, s.Version, s.VolumeID != ""
	}
	t.Policy, _ = a.backupPolicy(id)
	var at sql.NullInt64
	a.store.DB.QueryRow("SELECT max(created_at) FROM backup_runs WHERE target_id=? AND state='completed'", id).Scan(&at)
	t.LastSuccess = unixPtr(at)
	a.store.DB.QueryRow("SELECT state FROM backup_runs WHERE target_id=? ORDER BY created_at DESC, id DESC LIMIT 1", id).Scan(&t.LastState)
	return t
}

func (a *Server) backupTargets(ws string) ([]backupTarget, error) {
	rows, err := a.store.DB.Query("SELECT id,coalesce(environment_id,''),kind,resource_id,adapter FROM backup_targets WHERE workspace_id=? ORDER BY id", ws)
	if err != nil {
		return nil, err
	}
	type row struct{ id, env, kind, resource, adapter string }
	list := []row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.env, &r.kind, &r.resource, &r.adapter); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
	}
	rows.Close()
	out := []backupTarget{}
	for _, r := range list {
		out = append(out, a.backupTargetView(r.id, ws, r.env, r.kind, r.resource, r.adapter))
	}
	return out, nil
}

func (a *Server) backupTarget(ws, id string) (backupTarget, error) {
	var env, kind, resource, adapter string
	err := a.store.DB.QueryRow("SELECT coalesce(environment_id,''),kind,resource_id,adapter FROM backup_targets WHERE id=? AND workspace_id=?", id, ws).Scan(&env, &kind, &resource, &adapter)
	if err != nil {
		return backupTarget{}, err
	}
	return a.backupTargetView(id, ws, env, kind, resource, adapter), nil
}

// ensureServiceTarget returns the backup target for a volume-backed service, creating it.
func (a *Server) ensureServiceTarget(s Service) (string, error) {
	if s.VolumeID == "" {
		return "", errors.New("service has no persistent volume")
	}
	id := randomID()
	_, err := a.store.DB.Exec(`INSERT INTO backup_targets(id,workspace_id,kind,resource_id,adapter)
		SELECT ?,id,'managed_service',?,? FROM records WHERE id=? AND kind='workspaces'
		ON CONFLICT DO NOTHING`, id, s.ID, backupAdapter, s.WorkspaceID)
	if err != nil {
		return "", err
	}
	err = a.store.DB.QueryRow("SELECT id FROM backup_targets WHERE workspace_id=? AND kind='managed_service' AND resource_id=? AND environment_id IS NULL", s.WorkspaceID, s.ID).Scan(&id)
	return id, err
}

type policyInput struct {
	DestinationID string `json:"destination_id"`
	Enabled       *bool  `json:"enabled"`
	Schedule      string `json:"schedule"`
	Timezone      string `json:"timezone"`
	KeepCount     int    `json:"keep_count"`
	KeepDays      int    `json:"keep_days"`
	BeforeDeploy  string `json:"before_deploy"`
	Consistency   string `json:"consistency"`
	VerifyMode    string `json:"verify_mode"`
}

func nextPolicyDue(schedule, timezone string, now time.Time) (*int64, error) {
	if schedule == "" {
		return nil, nil
	}
	sched, err := cron.Parse(schedule)
	if err != nil {
		return nil, fmt.Errorf("schedule: %w", err)
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, errors.New("unknown timezone")
	}
	next := sched.Next(now.In(loc))
	if next.IsZero() {
		return nil, errors.New("schedule never runs")
	}
	v := next.Unix()
	return &v, nil
}

func (a *Server) savePolicy(t backupTarget, in policyInput) (backupPolicy, error) {
	if in.Timezone == "" {
		in.Timezone = "UTC"
	}
	if in.BeforeDeploy == "" {
		in.BeforeDeploy = "off"
	}
	if in.Consistency == "" {
		in.Consistency = backup.ConsistencyPaused
	}
	if in.VerifyMode == "" {
		in.VerifyMode = "full"
	}
	enabled := in.Enabled == nil || *in.Enabled
	in.Schedule = strings.Join(strings.Fields(in.Schedule), " ")
	switch {
	case in.KeepCount < 1 || in.KeepCount > 1000:
		return backupPolicy{}, errors.New("keep_count must be 1-1000")
	case in.KeepDays < 1 || in.KeepDays > 3650:
		return backupPolicy{}, errors.New("keep_days must be 1-3650")
	case !contains([]string{"off", "advisory", "required"}, in.BeforeDeploy):
		return backupPolicy{}, errors.New("before_deploy must be off, advisory or required")
	case in.Consistency != backup.ConsistencyPaused && in.Consistency != backup.ConsistencyStopped:
		return backupPolicy{}, errors.New("consistency must be paused or stopped")
	case in.VerifyMode != "size" && in.VerifyMode != "full":
		return backupPolicy{}, errors.New("verify_mode must be size or full")
	case !t.Available:
		return backupPolicy{}, errors.New("service has no persistent volume")
	}
	d, err := a.backupDestination(t.WorkspaceID, in.DestinationID)
	if err != nil {
		return backupPolicy{}, errors.New("destination not found")
	}
	if !d.Enabled {
		return backupPolicy{}, errors.New("destination is disabled")
	}
	next, err := nextPolicyDue(in.Schedule, in.Timezone, time.Now())
	if err != nil {
		return backupPolicy{}, err
	}
	if !enabled {
		next = nil
	}
	var schedule any
	if in.Schedule != "" {
		schedule = in.Schedule
	}
	settings, _ := json.Marshal(map[string]string{"timezone": in.Timezone})
	_, err = a.store.DB.Exec(`INSERT INTO backup_policies(id,target_id,workspace_id,destination_id,enabled,schedule,next_due,keep_count,keep_days,before_deploy,consistency,verify_mode,settings)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(target_id) DO UPDATE SET destination_id=excluded.destination_id,enabled=excluded.enabled,
		schedule=excluded.schedule,next_due=excluded.next_due,keep_count=excluded.keep_count,keep_days=excluded.keep_days,
		before_deploy=excluded.before_deploy,consistency=excluded.consistency,verify_mode=excluded.verify_mode,settings=excluded.settings`,
		randomID(), t.ID, t.WorkspaceID, d.ID, enabled, schedule, next, in.KeepCount, in.KeepDays, in.BeforeDeploy, in.Consistency, in.VerifyMode, string(settings))
	if err != nil {
		return backupPolicy{}, err
	}
	p, err := a.backupPolicy(t.ID)
	if err != nil || p == nil {
		return backupPolicy{}, errors.New("policy not saved")
	}
	return *p, nil
}

// enqueueBackup persists the intent to back up a target before any side effect.
func (a *Server) enqueueBackup(ws, targetID, destinationID, trigger, actor, idempotencyKey, deploymentID string) (string, bool, error) {
	t, err := a.backupTarget(ws, targetID)
	if err != nil {
		return "", false, errors.New("target not found")
	}
	if !t.Available {
		return "", false, errors.New("service has no persistent volume")
	}
	s, _ := getResource[Service](a, "services", t.ResourceID)
	snap := backupRunSnapshot{Adapter: backupAdapter, Consistency: backup.ConsistencyPaused, VerifyMode: "full"}
	policyID := ""
	if t.Policy != nil {
		snap.Consistency, snap.VerifyMode, policyID = t.Policy.Consistency, t.Policy.VerifyMode, t.Policy.ID
		if destinationID == "" {
			destinationID = t.Policy.DestinationID
		}
	}
	if destinationID == "" {
		return "", false, errors.New("choose a destination or set a backup policy first")
	}
	d, err := a.backupDestination(ws, destinationID)
	if err != nil {
		return "", false, errors.New("destination not found")
	}
	if !d.Enabled {
		return "", false, errors.New("destination is disabled")
	}
	_, prefix, err := a.destinationStore(d)
	if err != nil {
		return "", false, err
	}
	dataPath := ""
	if e, ok := s.engineDefinition(); ok {
		dataPath = e.DataPath
	}
	vol, _ := getResource[Volume](a, "volumes", s.VolumeID)
	snap.Target = backup.Target{Kind: t.Kind, ResourceID: s.ID, Name: s.Name, Engine: s.Engine, EngineVersion: s.Version, EnvironmentID: t.EnvironmentID, VolumeID: s.VolumeID, VolumeName: vol.Name, DataPath: dataPath}
	b, _ := json.Marshal(snap)
	var key, deployment any
	if idempotencyKey != "" {
		key = idempotencyKey
	}
	if deploymentID != "" {
		deployment = deploymentID
	}
	id := randomID()
	_, err = a.store.DB.Exec(`INSERT INTO backup_runs(id,workspace_id,destination_id,target_id,policy_id,target_snapshot,deployment_id,trigger,idempotency_key,state,object_key,created_at,actor)
		VALUES(?,?,?,?,?,?,?,?,?,'queued',?,?,?)`, id, ws, d.ID, t.ID, nullable(policyID), string(b), deployment, trigger, key, backup.ArchiveKey(prefix, id), time.Now().Unix(), actor)
	if isUniqueViolation(err) && idempotencyKey != "" {
		var existing string
		if a.store.DB.QueryRow("SELECT id FROM backup_runs WHERE idempotency_key=? AND workspace_id=?", idempotencyKey, ws).Scan(&existing) == nil {
			return existing, false, nil
		}
	}
	if err != nil {
		return "", false, err
	}
	a.backupsChanged(ws)
	a.wakeBackups()
	return id, true, nil
}

func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func (a *Server) wakeBackups() {
	a.backupOnce.Do(func() {
		a.backupWake = make(chan struct{}, 1)
		go a.backupLoop(context.Background())
	})
	select {
	case a.backupWake <- struct{}{}:
	default:
	}
}

// startBackups reconciles interrupted work and starts the queue.
func (a *Server) startBackups() {
	a.reconcileBackups()
	a.wakeBackups()
}

func (a *Server) backupLoop(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	lastStaging := time.Time{}
	for {
		a.dispatchBackups()
		select {
		case <-ctx.Done():
			return
		case <-a.backupWake:
		case now := <-ticker.C:
			a.enqueueDueBackups(now)
			a.retryBackupDeletes()
			if now.Sub(lastStaging) > time.Hour {
				lastStaging = now
				a.cleanBackupStaging()
			}
		}
	}
}

func (a *Server) dispatchBackups() {
	for {
		a.backupMu.Lock()
		if a.backupActive >= backupWorkers {
			a.backupMu.Unlock()
			return
		}
		now := time.Now().Unix()
		var id string
		err := a.store.DB.QueryRow(`UPDATE backup_runs SET state='capturing', attempt=attempt+1, lease_until=?, retry_at=NULL
			WHERE id=(SELECT q.id FROM backup_runs q WHERE q.state='queued' AND coalesce(q.retry_at,0)<=?
				AND NOT EXISTS (SELECT 1 FROM backup_runs b WHERE b.destination_id=q.destination_id AND b.state IN ('capturing','uploading','verifying'))
				ORDER BY q.created_at, q.id LIMIT 1)
			RETURNING id`, now+int64(backupLease/time.Second), now).Scan(&id)
		if err != nil {
			a.backupMu.Unlock()
			return
		}
		a.backupActive++
		a.backupMu.Unlock()
		go func() {
			defer func() {
				a.backupMu.Lock()
				a.backupActive--
				a.backupMu.Unlock()
				a.wakeBackups()
			}()
			a.executeBackup(id)
		}()
	}
}

func (a *Server) setRunState(id, from, to string) error {
	res, err := a.store.DB.Exec("UPDATE backup_runs SET state=?, lease_until=? WHERE id=? AND state=?", to, time.Now().Add(backupLease).Unix(), id, from)
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			err = errors.New("backup run changed state")
		}
	}
	return err
}

type permanentBackupError struct{ msg string }

func (e permanentBackupError) Error() string { return e.msg }

func (a *Server) executeBackup(id string) {
	run, err := a.backupRunByID(id)
	if err != nil {
		return
	}
	defer a.backupsChanged(run.WorkspaceID)
	d, err := a.backupDestination(run.WorkspaceID, run.DestinationID)
	if err == nil && !d.Enabled {
		err = permanentBackupError{"destination is disabled"}
	}
	var st backup.Store
	var prefix string
	if err == nil {
		st, prefix, err = a.destinationStore(d)
	}
	if err != nil {
		a.failBackup(run, permanentBackupError{err.Error()})
		return
	}
	s, err := getResource[Service](a, "services", run.Target.ResourceID)
	if err != nil || s.WorkspaceID != run.WorkspaceID || s.VolumeID == "" {
		a.failBackup(run, permanentBackupError{"service no longer exists or has no persistent volume"})
		return
	}
	lock := serviceLock(s.ID)
	if !lock.TryLock() {
		a.store.DB.Exec("UPDATE backup_runs SET state='queued', attempt=attempt-1, retry_at=?, lease_until=NULL WHERE id=? AND state='capturing'", time.Now().Add(15*time.Second).Unix(), id)
		return
	}
	defer lock.Unlock()
	if s, err = getResource[Service](a, "services", s.ID); err != nil || s.VolumeID == "" {
		a.failBackup(run, permanentBackupError{"service no longer exists or has no persistent volume"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	go a.renewLease(ctx, "backup_runs", id)
	key := run.ObjectKey
	prefix = keyPrefix(key)
	if err := st.Abort(ctx, key); err != nil {
		a.failBackup(run, err)
		return
	}
	if s.NodeID == "" {
		if err := a.ensureBackupImage(); err != nil {
			a.failBackup(run, backup.TransientError{Err: err})
			return
		}
	}
	consistency, resume, err := a.quiesceService(ctx, s, run.Consistency)
	if err != nil {
		a.failBackup(run, err)
		return
	}
	if err := a.setRunState(id, "capturing", "uploading"); err != nil {
		resume()
		return
	}
	m := backup.Manifest{Format: backup.Format, Version: backup.ManifestVersion, BackupID: run.ID, WorkspaceID: run.WorkspaceID, CreatedAt: run.CreatedAt,
		Trigger: run.Trigger, Adapter: backupAdapter, Consistency: consistency, Startship: version.Version, Target: run.Target, Encryption: backup.Encryption{Mode: "none"}}
	m.Target.Name, m.Target.EngineVersion = s.Name, s.Version
	if s.NodeID != "" {
		m, err = a.publishAgentBackup(ctx, s, st, prefix, m, resume)
	} else {
		pr, pw := io.Pipe()
		go func() {
			pw.CloseWithError(a.backupStream(ctx, pw, "run", "--rm", "--label", "startship.managed=true", "--network", "none", "-v", volumeName(s.VolumeID)+":/data:ro", backupImage(), "tar", "-cf", "-", "-C", "/data", "."))
		}()
		m, err = backup.Publish(ctx, st, prefix, m, pr, backup.DefaultLimits)
		pr.CloseWithError(io.ErrClosedPipe)
	}
	resume()
	if err != nil {
		a.failBackup(run, err)
		return
	}
	if err := a.setRunState(id, "uploading", "verifying"); err != nil {
		return
	}
	full := run.VerifyMode == "full"
	if err := backup.Verify(ctx, st, prefix, m, full, backup.DefaultLimits); err != nil {
		a.failBackup(run, err)
		return
	}
	if err := backup.Commit(ctx, st, prefix, m); err != nil {
		a.failBackup(run, err)
		return
	}
	manifest, _ := json.Marshal(m)
	now := time.Now().Unix()
	var verified any
	if full {
		verified = now
	}
	a.store.DB.Exec(`UPDATE backup_runs SET state='completed', manifest=?, digest=?, size_bytes=?, verified_at=?, finished_at=?, lease_until=NULL, error='', error_code=NULL
		WHERE id=? AND state='verifying'`, string(manifest), m.Archive.Digest, m.Archive.SizeBytes, verified, now, id)
	a.audit(context.Background(), run.Actor, "backup.completed", s.Name, scopeWorkspace, run.WorkspaceID, map[string]any{"backup_id": id, "destination_id": d.ID, "digest": m.Archive.Digest, "size_bytes": m.Archive.SizeBytes, "consistency": consistency})
	a.dispatchWorkspaceNotification(run.WorkspaceID, backupCompleted, s.Name+": backup completed on "+d.Name)
	if run.PolicyID != "" {
		a.pruneBackups(run.WorkspaceID, run.TargetID)
	}
}

func (a *Server) renewLease(ctx context.Context, table, id string) {
	t := time.NewTicker(backupLease / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.store.DB.Exec("UPDATE "+table+" SET lease_until=? WHERE id=?", time.Now().Add(backupLease).Unix(), id)
		}
	}
}

func (a *Server) ensureBackupImage() error {
	if _, err := a.serviceDocker("image", "inspect", backupImage()); err != nil {
		if _, err = a.serviceDocker("pull", backupImage()); err != nil {
			return err
		}
	}
	return nil
}

// quiesceService pauses or stops a running service for a capture and
// reports the consistency level the capture actually has.
func (a *Server) publishAgentBackup(ctx context.Context, s Service, st backup.Store, prefix string, m backup.Manifest, resume func()) (backup.Manifest, error) {
	file, err := os.CreateTemp(a.data, "agent-backup-")
	if err != nil {
		return m, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	err = a.runVolumeArchive(ctx, s, s.VolumeID, agent.ArchiveCommand{Action: "capture"}, nil, file)
	resume()
	if err != nil {
		return m, backup.TransientError{Err: err}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return m, err
	}
	return backup.Publish(ctx, st, prefix, m, file, backup.DefaultLimits)
}

func (a *Server) quiesceService(ctx context.Context, s Service, want string) (string, func(), error) {
	noop := func() {}
	if s.NodeID != "" {
		if s.Status != "running" && s.Status != "stopped" {
			return "", noop, permanentBackupError{"agent service state is not known"}
		}
		if err := a.remoteServiceOperation(ctx, s, "stop"); err != nil {
			return "", noop, backup.TransientError{Err: err}
		}
		var once sync.Once
		return backup.ConsistencyStopped, func() {
			once.Do(func() {
				if s.Status == "running" {
					if err := a.remoteServiceOperation(context.Background(), s, "start"); err != nil {
						s.Status, s.LastError = "failed", "Could not resume service after agent backup."
						_ = a.saveService(s)
					}
				}
			})
		}, nil
	}
	if s.Status != "running" {
		return backup.ConsistencyStopped, noop, nil
	}
	container := serviceContainer(s.ID)
	if want == backup.ConsistencyStopped {
		if _, err := a.serviceDocker("stop", container); err != nil {
			return "", noop, permanentBackupError{"could not stop the service: " + err.Error()}
		}
		return backup.ConsistencyStopped, func() {
			if _, err := a.serviceDocker("start", container); err == nil {
				a.connectService(s)
			} else {
				a.serviceAction(s.ID, "recreate")
			}
		}, nil
	}
	if _, err := a.serviceDocker("pause", container); err != nil {
		return "", noop, permanentBackupError{"could not pause the service; use stopped consistency instead: " + err.Error()}
	}
	return backup.ConsistencyPaused, func() { a.serviceDocker("unpause", container) }, nil
}

func backupErrorCode(err error) string {
	var p permanentBackupError
	switch {
	case errors.Is(err, backup.ErrUnsafeArchive):
		return "unsafe_archive"
	case backup.IsTransient(err):
		return "transient"
	case errors.As(err, &p):
		return "precondition"
	}
	return "failed"
}

func backupRetryDelay(attempt int) time.Duration {
	d := 30 * time.Second << max(attempt-1, 0)
	if d > 30*time.Minute || d <= 0 {
		d = 30 * time.Minute
	}
	return d
}

func (a *Server) failBackup(run backupRun, err error) {
	msg := err.Error()
	if backup.IsTransient(err) && run.Attempt < backupMaxAttempts {
		a.store.DB.Exec("UPDATE backup_runs SET state='queued', retry_at=?, lease_until=NULL, error=?, error_code=? WHERE id=? AND state IN ('capturing','uploading','verifying')",
			time.Now().Add(backupRetryDelay(run.Attempt)).Unix(), msg, backupErrorCode(err), run.ID)
		a.backupsChanged(run.WorkspaceID)
		return
	}
	res, _ := a.store.DB.Exec("UPDATE backup_runs SET state='failed', finished_at=?, lease_until=NULL, error=?, error_code=? WHERE id=? AND state IN ('queued','capturing','uploading','verifying')",
		time.Now().Unix(), msg, backupErrorCode(err), run.ID)
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	if d, err := a.backupDestination(run.WorkspaceID, run.DestinationID); err == nil {
		if st, _, err := a.destinationStore(d); err == nil && run.ObjectKey != "" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			st.Abort(ctx, run.ObjectKey)
			st.Delete(ctx, run.ObjectKey)
			cancel()
		}
	}
	a.audit(context.Background(), run.Actor, "backup.failed", run.Target.Name, scopeWorkspace, run.WorkspaceID, map[string]string{"backup_id": run.ID, "destination_id": run.DestinationID, "error_code": backupErrorCode(err)})
	a.dispatchWorkspaceNotification(run.WorkspaceID, backupFailed, run.Target.Name+": backup failed: "+msg)
	a.backupsChanged(run.WorkspaceID)
}

// reconcileBackups re-enters work a daemon restart interrupted.
func (a *Server) reconcileBackups() {
	now := time.Now().Unix()
	a.store.DB.Exec(`UPDATE backup_runs SET state='failed', finished_at=?, lease_until=NULL, error='interrupted by a daemon restart', error_code='interrupted'
		WHERE state IN ('capturing','uploading','verifying') AND attempt>=?`, now, backupMaxAttempts)
	a.store.DB.Exec(`UPDATE backup_runs SET state='queued', retry_at=?, lease_until=NULL, error='interrupted by a daemon restart; retrying', error_code='interrupted'
		WHERE state IN ('capturing','uploading','verifying')`, now)
	a.store.DB.Exec("UPDATE backup_runs SET lease_until=0 WHERE state='deleting'")
	a.reconcileRestores()
}

func (a *Server) enqueueDueBackups(now time.Time) {
	rows, err := a.store.DB.Query("SELECT id,target_id,workspace_id,destination_id,coalesce(schedule,''),settings,next_due FROM backup_policies WHERE enabled=1 AND next_due IS NOT NULL AND next_due<=?", now.Unix())
	if err != nil {
		return
	}
	type due struct {
		id, target, ws, dest, schedule, settings string
		at                                       int64
	}
	list := []due{}
	for rows.Next() {
		var d due
		if rows.Scan(&d.id, &d.target, &d.ws, &d.dest, &d.schedule, &d.settings, &d.at) == nil {
			list = append(list, d)
		}
	}
	rows.Close()
	for _, d := range list {
		var s struct {
			Timezone string `json:"timezone"`
		}
		json.Unmarshal([]byte(d.settings), &s)
		if s.Timezone == "" {
			s.Timezone = "UTC"
		}
		next, err := nextPolicyDue(d.schedule, s.Timezone, now)
		if err != nil {
			next = nil
		}
		res, err := a.store.DB.Exec("UPDATE backup_policies SET next_due=? WHERE id=? AND next_due=?", next, d.id, d.at)
		if n, _ := res.RowsAffected(); err != nil || n == 0 {
			continue
		}
		if _, _, err := a.enqueueBackup(d.ws, d.target, d.dest, "schedule", "", fmt.Sprintf("policy:%s:%d", d.id, d.at), ""); err != nil {
			a.store.DB.Exec(`INSERT INTO backup_runs(id,workspace_id,destination_id,target_id,policy_id,target_snapshot,trigger,idempotency_key,state,created_at,finished_at,error,error_code)
				VALUES(?,?,?,?,?,'{}','schedule',?,'failed',?,?,?,'precondition') ON CONFLICT DO NOTHING`, randomID(), d.ws, d.dest, d.target, d.id, fmt.Sprintf("policy:%s:%d", d.id, d.at), now.Unix(), now.Unix(), err.Error())
			a.dispatchWorkspaceNotification(d.ws, backupFailed, "Scheduled backup could not start: "+err.Error())
			a.backupsChanged(d.ws)
		}
	}
}

// pruneBackups applies a policy's retention: the newest keep_count successful
// runs and every run younger than keep_days stay; pinned runs and runs a
// restore still references are never removed.
func (a *Server) pruneBackups(ws, target string) {
	p, err := a.backupPolicy(target)
	if err != nil || p == nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -p.KeepDays).Unix()
	var latest int64
	a.store.DB.QueryRow("SELECT coalesce(max(created_at),0) FROM backup_runs WHERE target_id=? AND state='completed'", target).Scan(&latest)
	rows, err := a.store.DB.Query(`SELECT r.id,r.created_at FROM backup_runs r WHERE r.target_id=? AND r.workspace_id=? AND r.state='completed' AND r.pinned=0 AND r.trigger IN ('schedule','deploy')
		AND NOT EXISTS (SELECT 1 FROM restore_runs x WHERE x.backup_id=r.id AND (x.state NOT IN ('completed','failed') OR x.old_volume_id IS NOT NULL))
		ORDER BY r.created_at DESC, r.id DESC`, target, ws)
	if err != nil {
		return
	}
	remove, n := []string{}, 0
	for rows.Next() {
		var id string
		var at int64
		if rows.Scan(&id, &at) != nil {
			continue
		}
		if n++; n > p.KeepCount && at < cutoff && at < latest {
			remove = append(remove, id)
		}
	}
	rows.Close()
	for _, id := range remove {
		a.deleteBackupRun(ws, id)
	}
}

// deleteBackupRun marks a run deleting and purges its objects before the row.
func (a *Server) deleteBackupRun(ws, id string) error {
	res, err := a.store.DB.Exec("UPDATE backup_runs SET state='deleting', lease_until=? WHERE id=? AND workspace_id=? AND state IN ('completed','failed')", time.Now().Add(5*time.Minute).Unix(), id, ws)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("backup is busy")
	}
	a.backupsChanged(ws)
	go a.purgeBackupRun(id)
	return nil
}

func (a *Server) purgeBackupRun(id string) {
	run, err := a.backupRunByID(id)
	if err != nil || run.State != "deleting" {
		return
	}
	defer a.backupsChanged(run.WorkspaceID)
	d, err := a.backupDestination(run.WorkspaceID, run.DestinationID)
	var st backup.Store
	if err == nil {
		st, _, err = a.destinationStore(d)
	}
	if err == nil && run.ObjectKey != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		manifestKey := path.Join(path.Dir(run.ObjectKey), backup.ManifestName)
		if err = st.Delete(ctx, manifestKey); err == nil {
			if err = st.Abort(ctx, run.ObjectKey); err == nil {
				err = st.Delete(ctx, run.ObjectKey)
			}
		}
		cancel()
	}
	if err != nil {
		a.store.DB.Exec("UPDATE backup_runs SET error=? WHERE id=?", "delete failed, retrying: "+err.Error(), id)
		return
	}
	a.store.Tx(func(tx *store.Tx) error {
		if _, err := tx.Exec("DELETE FROM restore_runs WHERE backup_id=? AND state IN ('completed','failed','unknown') AND old_volume_id IS NULL", id); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM backup_runs WHERE id=? AND state='deleting' AND NOT EXISTS (SELECT 1 FROM restore_runs WHERE backup_id=?)", id, id)
		return err
	})
}

func (a *Server) retryBackupDeletes() {
	rows, err := a.store.DB.Query("SELECT id FROM backup_runs WHERE state='deleting' AND coalesce(lease_until,0)<?", time.Now().Unix())
	if err != nil {
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		a.store.DB.Exec("UPDATE backup_runs SET lease_until=? WHERE id=?", time.Now().Add(5*time.Minute).Unix(), id)
		go a.purgeBackupRun(id)
	}
}

// cleanBackupStaging removes abandoned local staging files.
func (a *Server) cleanBackupStaging() {
	rows, err := a.store.DB.Query("SELECT config FROM backup_destinations WHERE kind='local'")
	if err != nil {
		return
	}
	paths := []string{}
	for rows.Next() {
		var config string
		var c localDestinationConfig
		if rows.Scan(&config) == nil && json.Unmarshal([]byte(config), &c) == nil {
			paths = append(paths, c.Path)
		}
	}
	rows.Close()
	for _, p := range paths {
		backup.Local{Dir: p}.StaleStaging("", 24*time.Hour)
	}
}

var backupVerifying sync.Map

// verifyBackupRun downloads a stored backup and checks it against its manifest.
func (a *Server) verifyBackupRun(run backupRun) error {
	if _, busy := backupVerifying.LoadOrStore(run.ID, true); busy {
		return errors.New("verification already running")
	}
	go func() {
		defer backupVerifying.Delete(run.ID)
		err := a.checkBackupRun(run, true)
		if err != nil {
			a.store.DB.Exec("UPDATE backup_runs SET verified_at=NULL, error=?, error_code='verify_failed' WHERE id=? AND state='completed'", "verification failed: "+err.Error(), run.ID)
			a.dispatchWorkspaceNotification(run.WorkspaceID, backupFailed, run.Target.Name+": backup verification failed")
		} else {
			a.store.DB.Exec("UPDATE backup_runs SET verified_at=?, error='', error_code=NULL WHERE id=? AND state='completed'", time.Now().Unix(), run.ID)
		}
		a.audit(context.Background(), run.Actor, "backup.verified", run.Target.Name, scopeWorkspace, run.WorkspaceID, map[string]any{"backup_id": run.ID, "ok": err == nil})
		a.backupsChanged(run.WorkspaceID)
	}()
	return nil
}

func (a *Server) runStore(run backupRun) (backup.Store, string, error) {
	d, err := a.backupDestination(run.WorkspaceID, run.DestinationID)
	if err != nil {
		return nil, "", err
	}
	st, _, err := a.destinationStore(d)
	return st, keyPrefix(run.ObjectKey), err
}

// keyPrefix returns the destination prefix of an archive key (prefix/id/data.tar.gz).
func keyPrefix(key string) string {
	if p := path.Dir(path.Dir(key)); p != "." {
		return p
	}
	return ""
}

func (a *Server) checkBackupRun(run backupRun, full bool) error {
	if run.Manifest == nil {
		return errors.New("backup has no manifest")
	}
	st, prefix, err := a.runStore(run)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	stored, err := backup.ReadManifest(ctx, st, prefix, run.Manifest.BackupID)
	if err != nil {
		return err
	}
	if stored.Archive != run.Manifest.Archive {
		return errors.New("stored manifest differs from the catalog")
	}
	return backup.Verify(ctx, st, prefix, stored, full, backup.DefaultLimits)
}

type importResult struct {
	Imported int      `json:"imported"`
	Existing int      `json:"existing"`
	Invalid  []string `json:"invalid"`
}

// importBackups catalogs completed manifests found on a destination, so a
// fresh installation can restore without the original database.
func (a *Server) importBackups(ws string, d backupDestination, actor string) (importResult, error) {
	res := importResult{Invalid: []string{}}
	st, prefix, err := a.destinationStore(d)
	if err != nil {
		return res, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ids, err := backup.Discover(ctx, st, prefix)
	if err != nil {
		return res, err
	}
	for _, id := range ids {
		key := backup.ArchiveKey(prefix, id)
		var exists bool
		a.store.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM backup_runs WHERE destination_id=? AND object_key=?)", d.ID, key).Scan(&exists)
		if exists {
			res.Existing++
			continue
		}
		m, err := backup.ReadManifest(ctx, st, prefix, id)
		if err != nil {
			res.Invalid = append(res.Invalid, id+": "+err.Error())
			continue
		}
		snap, _ := json.Marshal(backupRunSnapshot{Target: m.Target, Adapter: m.Adapter, Consistency: m.Consistency, VerifyMode: "full"})
		manifest, _ := json.Marshal(m)
		_, err = a.store.DB.Exec(`INSERT INTO backup_runs(id,workspace_id,destination_id,target_snapshot,trigger,state,object_key,manifest,digest,size_bytes,created_at,finished_at,actor)
			VALUES(?,?,?,?,'import','completed',?,?,?,?,?,?,?)`, randomID(), ws, d.ID, string(snap), key, string(manifest), m.Archive.Digest, m.Archive.SizeBytes, m.CreatedAt.Unix(), m.CompletedAt.Unix(), actor)
		if err != nil {
			res.Invalid = append(res.Invalid, id+": "+err.Error())
			continue
		}
		res.Imported++
	}
	a.backupsChanged(ws)
	return res, nil
}

func (a *Server) backupsLive(ws string) (map[string]any, error) {
	destinations, err := a.backupDestinations(ws)
	if err != nil {
		return nil, err
	}
	targets, err := a.backupTargets(ws)
	if err != nil {
		return nil, err
	}
	runs, next, err := a.backupRuns(ws, "", 100, nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{"destinations": destinations, "targets": targets, "runs": runs, "next": next}, nil
}

// forgetServiceBackups detaches a removed service from backup targets; runs keep their snapshot.
func (a *Server) forgetServiceBackups(ws, service string) error {
	return a.store.Tx(func(tx *store.Tx) error {
		var busy bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM backup_runs r JOIN backup_targets t ON t.id=r.target_id WHERE t.resource_id=? AND r.state IN ('queued','capturing','uploading','verifying'))
			OR EXISTS (SELECT 1 FROM restore_runs x JOIN backup_targets t ON t.id=x.target_id WHERE t.resource_id=? AND (x.state NOT IN ('completed','failed','unknown') OR x.old_volume_id IS NOT NULL))`, service, service).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return errors.New("wait for this service's backups and restores to finish, and confirm or roll back restores first")
		}
		if _, err := tx.Exec("UPDATE restore_runs SET target_id=NULL WHERE target_id IN (SELECT id FROM backup_targets WHERE resource_id=? AND workspace_id=?)", service, ws); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE backup_runs SET target_id=NULL, policy_id=NULL WHERE target_id IN (SELECT id FROM backup_targets WHERE resource_id=? AND workspace_id=?)", service, ws); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM backup_targets WHERE resource_id=? AND workspace_id=?", service, ws)
		return err
	})
}

func (a *Server) backupStream(ctx context.Context, w io.Writer, args ...string) error {
	if a.dockerStream != nil {
		return a.dockerStream(w, args...)
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout = w
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (a *Server) dockerWithInput(ctx context.Context, r io.Reader, args ...string) error {
	if a.dockerInput != nil {
		return a.dockerInput(r, args...)
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = r
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (a *Server) staleVolumeSizes() {
	a.volumeSizeMu.Lock()
	a.volumeSizeAt = time.Time{}
	a.volumeSizeMu.Unlock()
}
