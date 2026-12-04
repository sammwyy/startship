package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/sammwyy/startship/internal/backup"
)

// backupsAPI serves workspace backup destinations, targets, runs and restores.
func (a *Server) backupsAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, x *access) bool {
	if len(p) < 4 || p[1] != "workspaces" {
		return false
	}
	switch p[3] {
	case "backups", "backup-destinations", "backup-targets", "backup-runs", "backup-imports", "restores":
	default:
		return false
	}
	ws, err := a.store.Get(p[2])
	if err != nil || ws.Kind != "workspaces" || !x.visible(ws) {
		fail(w, 404, "not found")
		return true
	}
	perms := x.at(ws.ID, "")
	if !perms["backups.view"] {
		forbidden(w)
		return true
	}
	switch p[3] {
	case "backups":
		if len(p) != 4 || r.Method != "GET" {
			fail(w, 405, "method not allowed")
			return true
		}
		data, err := a.backupsLive(ws.ID)
		if err != nil {
			fail(w, 500, "backup storage unavailable")
			return true
		}
		reply(w, 200, data)
	case "backup-destinations":
		a.destinationsAPI(w, r, ws, p, uid, x)
	case "backup-targets":
		a.backupTargetsAPI(w, r, ws, p, uid, perms)
	case "backup-runs":
		a.backupRunsAPI(w, r, ws, p, uid, perms)
	case "backup-imports":
		if len(p) != 4 || r.Method != "POST" {
			fail(w, 405, "method not allowed")
			return true
		}
		if !perms["backups.manage"] {
			forbidden(w)
			return true
		}
		var in struct {
			DestinationID string `json:"destination_id"`
		}
		if decode(w, r, &in) != nil {
			fail(w, 400, "invalid JSON")
			return true
		}
		d, err := a.backupDestination(ws.ID, in.DestinationID)
		if err != nil {
			fail(w, 404, "destination not found")
			return true
		}
		res, err := a.importBackups(ws.ID, d, uid)
		if err != nil {
			fail(w, 502, err.Error())
			return true
		}
		a.audit(r.Context(), uid, "backup.import", d.Name, scopeWorkspace, ws.ID, map[string]any{"destination_id": d.ID, "imported": res.Imported})
		reply(w, 200, res)
	case "restores":
		a.restoresAPI(w, r, ws, p, uid, perms)
	}
	return true
}

func (a *Server) backupTargetsAPI(w http.ResponseWriter, r *http.Request, ws Record, p []string, uid string, perms map[string]bool) {
	if len(p) == 4 {
		switch r.Method {
		case "GET":
			targets, err := a.backupTargets(ws.ID)
			if err != nil {
				fail(w, 500, "backup storage unavailable")
				return
			}
			reply(w, 200, map[string]any{"targets": targets})
		case "POST":
			if !perms["backups.manage"] || !perms["services.manage"] {
				forbidden(w)
				return
			}
			var in struct {
				Kind       string `json:"kind"`
				ResourceID string `json:"resource_id"`
			}
			if decode(w, r, &in) != nil {
				fail(w, 400, "invalid JSON")
				return
			}
			if in.Kind != "" && in.Kind != "managed_service" {
				fail(w, 400, "only managed service targets are supported")
				return
			}
			s, err := getResource[Service](a, "services", in.ResourceID)
			if err != nil || s.WorkspaceID != ws.ID {
				fail(w, 404, "service not found")
				return
			}
			id, err := a.ensureServiceTarget(s)
			if err != nil {
				fail(w, 400, err.Error())
				return
			}
			t, _ := a.backupTarget(ws.ID, id)
			a.backupsChanged(ws.ID)
			reply(w, 200, t)
		default:
			fail(w, 405, "method not allowed")
		}
		return
	}
	t, err := a.backupTarget(ws.ID, p[4])
	if err != nil {
		fail(w, 404, "not found")
		return
	}
	switch {
	case len(p) == 5 && r.Method == "GET":
		reply(w, 200, t)
	case len(p) == 5 && r.Method == "DELETE":
		if !perms["backups.manage"] {
			forbidden(w)
			return
		}
		if err := a.forgetServiceBackups(ws.ID, t.ResourceID); err != nil {
			fail(w, 409, err.Error())
			return
		}
		a.audit(r.Context(), uid, "backup_target.delete", t.Name, scopeWorkspace, ws.ID, map[string]string{"target_id": t.ID})
		a.backupsChanged(ws.ID)
		reply(w, 200, map[string]bool{"ok": true})
	case len(p) == 6 && p[5] == "policy" && r.Method == "GET":
		if t.Policy == nil {
			fail(w, 404, "no policy")
			return
		}
		reply(w, 200, t.Policy)
	case len(p) == 6 && p[5] == "policy" && r.Method == "PUT":
		if !perms["backups.manage"] {
			forbidden(w)
			return
		}
		var in policyInput
		if decode(w, r, &in) != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		policy, err := a.savePolicy(t, in)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		a.audit(r.Context(), uid, "backup_policy.update", t.Name, scopeWorkspace, ws.ID, policy)
		a.backupsChanged(ws.ID)
		reply(w, 200, policy)
	case len(p) == 6 && p[5] == "policy" && r.Method == "DELETE":
		if !perms["backups.manage"] {
			forbidden(w)
			return
		}
		a.store.DB.Exec("DELETE FROM backup_policies WHERE target_id=? AND workspace_id=?", t.ID, ws.ID)
		a.audit(r.Context(), uid, "backup_policy.delete", t.Name, scopeWorkspace, ws.ID, map[string]string{"target_id": t.ID})
		a.backupsChanged(ws.ID)
		reply(w, 200, map[string]bool{"ok": true})
	case len(p) == 6 && p[5] == "runs" && r.Method == "POST":
		if !perms["backups.manage"] {
			forbidden(w)
			return
		}
		var in struct {
			DestinationID string `json:"destination_id"`
		}
		if r.ContentLength != 0 && decode(w, r, &in) != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		key := ""
		if k := strings.TrimSpace(r.Header.Get("Idempotency-Key")); k != "" {
			if len(k) > 128 {
				fail(w, 400, "idempotency key is too long")
				return
			}
			key = "api:" + ws.ID + ":" + uid + ":" + t.ID + ":" + k
		}
		id, created, err := a.enqueueBackup(ws.ID, t.ID, in.DestinationID, "manual", uid, key, "")
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		if created {
			a.audit(r.Context(), uid, "backup.requested", t.Name, scopeWorkspace, ws.ID, map[string]string{"backup_id": id, "target_id": t.ID})
		}
		w.Header().Set("Location", "/api/workspaces/"+ws.ID+"/backup-runs/"+id)
		reply(w, 202, map[string]string{"id": id})
	default:
		fail(w, 405, "method not allowed")
	}
}

func (a *Server) backupRunsAPI(w http.ResponseWriter, r *http.Request, ws Record, p []string, uid string, perms map[string]bool) {
	if len(p) == 4 {
		if r.Method != "GET" {
			fail(w, 405, "method not allowed")
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit < 1 || limit > 200 {
			limit = 50
		}
		cursor, err := parseRunCursor(r.URL.Query().Get("cursor"))
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		runs, next, err := a.backupRuns(ws.ID, r.URL.Query().Get("target_id"), limit, cursor)
		if err != nil {
			fail(w, 500, "backup storage unavailable")
			return
		}
		reply(w, 200, map[string]any{"runs": runs, "next": next})
		return
	}
	run, err := a.backupRun(ws.ID, p[4])
	if err != nil {
		fail(w, 404, "not found")
		return
	}
	switch {
	case len(p) == 5 && r.Method == "GET":
		reply(w, 200, run)
	case len(p) == 5 && r.Method == "PATCH":
		if !perms["backups.manage"] {
			forbidden(w)
			return
		}
		var in struct {
			Pinned *bool `json:"pinned"`
		}
		if decode(w, r, &in) != nil || in.Pinned == nil {
			fail(w, 400, "pinned is required")
			return
		}
		a.store.DB.Exec("UPDATE backup_runs SET pinned=? WHERE id=?", *in.Pinned, run.ID)
		a.audit(r.Context(), uid, "backup.pin", run.Target.Name, scopeWorkspace, ws.ID, map[string]any{"backup_id": run.ID, "pinned": *in.Pinned})
		a.backupsChanged(ws.ID)
		run, _ = a.backupRun(ws.ID, run.ID)
		reply(w, 200, run)
	case len(p) == 5 && r.Method == "DELETE":
		if !perms["backups.manage"] {
			forbidden(w)
			return
		}
		var referenced bool
		a.store.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM restore_runs WHERE backup_id=? AND (state NOT IN ('completed','failed','unknown') OR old_volume_id IS NOT NULL))", run.ID).Scan(&referenced)
		if referenced {
			fail(w, 409, "a restore still uses this backup; confirm or roll it back first")
			return
		}
		if err := a.deleteBackupRun(ws.ID, run.ID); err != nil {
			fail(w, 409, err.Error())
			return
		}
		a.audit(r.Context(), uid, "backup.delete", run.Target.Name, scopeWorkspace, ws.ID, map[string]string{"backup_id": run.ID, "destination_id": run.DestinationID})
		reply(w, 202, map[string]bool{"ok": true})
	case len(p) == 6 && p[5] == "verify" && r.Method == "POST":
		if !perms["backups.manage"] {
			forbidden(w)
			return
		}
		if run.State != "completed" {
			fail(w, 409, "backup is not complete")
			return
		}
		if err := a.verifyBackupRun(run); err != nil {
			fail(w, 409, err.Error())
			return
		}
		a.audit(r.Context(), uid, "backup.verify", run.Target.Name, scopeWorkspace, ws.ID, map[string]string{"backup_id": run.ID})
		reply(w, 202, map[string]string{"id": run.ID})
	case len(p) == 6 && p[5] == "download" && r.Method == "GET":
		if !perms["backups.download"] {
			forbidden(w)
			return
		}
		if run.State != "completed" || run.Manifest == nil {
			fail(w, 409, "backup is not complete")
			return
		}
		st, prefix, err := a.runStore(run)
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		body, err := st.Get(ctx, backup.ArchiveKey(prefix, run.Manifest.BackupID))
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		defer body.Close()
		a.audit(r.Context(), uid, "backup.download", run.Target.Name, scopeWorkspace, ws.ID, map[string]string{"backup_id": run.ID})
		w.Header().Set("Content-Type", "application/x-tar")
		w.Header().Set("Content-Disposition", `attachment; filename="`+backup.BundleName(*run.Manifest)+`"`)
		backup.WriteBundle(w, *run.Manifest, body)
	default:
		fail(w, 405, "method not allowed")
	}
}

func (a *Server) restoresAPI(w http.ResponseWriter, r *http.Request, ws Record, p []string, uid string, perms map[string]bool) {
	if len(p) == 4 {
		switch r.Method {
		case "GET":
			list, err := a.restoreRuns(ws.ID, 50)
			if err != nil {
				fail(w, 500, "backup storage unavailable")
				return
			}
			reply(w, 200, map[string]any{"restores": list})
		case "POST":
			if !perms["backups.restore"] || !perms["services.manage"] {
				forbidden(w)
				return
			}
			var in struct {
				BackupID  string `json:"backup_id"`
				ServiceID string `json:"service_id"`
			}
			if decode(w, r, &in) != nil {
				fail(w, 400, "invalid JSON")
				return
			}
			res, status, err := a.startRestore(ws.ID, in.BackupID, in.ServiceID, uid)
			if err != nil {
				fail(w, status, err.Error())
				return
			}
			a.audit(r.Context(), uid, "restore.requested", res.Target.ServiceName, scopeWorkspace, ws.ID, map[string]string{"restore_id": res.ID, "backup_id": in.BackupID, "service_id": res.Target.ServiceID})
			w.Header().Set("Location", "/api/workspaces/"+ws.ID+"/restores/"+res.ID)
			reply(w, 202, res)
		default:
			fail(w, 405, "method not allowed")
		}
		return
	}
	x, err := a.restoreRun(ws.ID, p[4])
	if err != nil {
		fail(w, 404, "not found")
		return
	}
	if len(p) == 5 && r.Method == "GET" {
		reply(w, 200, x)
		return
	}
	if len(p) != 6 || r.Method != "POST" || p[5] != "confirm" && p[5] != "rollback" {
		fail(w, 405, "method not allowed")
		return
	}
	if !perms["backups.restore"] || !perms["services.manage"] {
		forbidden(w)
		return
	}
	var status int
	if p[5] == "confirm" {
		status, err = a.confirmRestore(x, uid)
	} else {
		status, err = a.rollbackRestore(x, uid)
	}
	if err != nil {
		fail(w, status, err.Error())
		return
	}
	reply(w, status, map[string]bool{"ok": true})
}
