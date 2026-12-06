package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

type environmentPatch struct {
	Name       *string                  `json:"name"`
	SourceRef  *string                  `json:"source_ref"`
	RefKind    *string                  `json:"ref_kind"`
	AutoDeploy *bool                    `json:"auto_deploy"`
	State      *string                  `json:"state"`
	Limits     *store.EnvironmentLimits `json:"limits"`
	Version    int64                    `json:"version"`
}

func (p environmentPatch) apply(e *store.Environment) error {
	if p.Name != nil {
		e.Name = strings.TrimSpace(*p.Name)
	}
	if e.Name == "" || len(e.Name) > 80 || strings.ContainsAny(e.Name, "/\r\n\t\x00") {
		return fmt.Errorf("environment name must contain 1–80 characters and no slashes")
	}
	if p.State != nil {
		e.State = *p.State
	}
	if e.State != "enabled" && e.State != "disabled" {
		return fmt.Errorf("environment state must be enabled or disabled")
	}
	if p.RefKind != nil {
		e.RefKind = *p.RefKind
	}
	if p.SourceRef != nil {
		e.SourceRef = p.SourceRef
	}
	switch e.RefKind {
	case "default":
		e.SourceRef = nil
	case "branch", "tag":
		if e.SourceRef == nil || !validEnvironmentRef(*e.SourceRef) {
			return fmt.Errorf("enter a valid Git %s name", e.RefKind)
		}
	default:
		return fmt.Errorf("ref kind must be default, branch or tag")
	}
	if p.AutoDeploy != nil {
		e.AutoDeploy = *p.AutoDeploy
	}
	if e.AutoDeploy && e.RefKind == "tag" {
		return fmt.Errorf("auto deploy is only supported for branches")
	}
	if p.Limits != nil {
		l := *p.Limits
		if l.MemoryMB < 0 || l.MemoryMB > 1048576 || l.MemoryMB > 0 && l.MemoryMB < 6 ||
			l.CPUs < 0 || l.CPUs > 1024 || math.IsNaN(l.CPUs) {
			return fmt.Errorf("invalid environment resource limits")
		}
		body, err := json.Marshal(l)
		if err != nil {
			return err
		}
		e.Limits = string(body)
	}
	return nil
}

func validEnvironmentRef(ref string) bool {
	if ref == "" || ref == "@" || len(ref) > 255 || strings.HasPrefix(ref, "-") ||
		strings.ContainsAny(ref, " ~^:?*[\\") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") ||
		strings.HasSuffix(ref, ".") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	for _, char := range ref {
		if char < 32 || char == 127 {
			return false
		}
	}
	return true
}

func (a *Server) mutateEnvironmentAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	if len(path) >= 2 && path[1] == "deployments" && r.Method == http.MethodPost {
		a.environmentDeployAPI(w, r, x, project, path)
		return
	}
	create := len(path) == 0 && r.Method == http.MethodPost
	edit := len(path) == 1 && r.Method == http.MethodPatch
	archive := len(path) == 1 && r.Method == http.MethodDelete
	if !create && !edit && !archive {
		fail(w, 405, "method not allowed")
		return
	}
	if !x.can(project, "environments.manage") {
		forbidden(w)
		return
	}
	var patch environmentPatch
	if !archive && decode(w, r, &patch) != nil {
		fail(w, 400, "invalid environment settings")
		return
	}
	var env store.Environment
	var bad error
	err := a.store.Tx(func(tx *store.Tx) error {
		verb := "environment.update"
		if create {
			verb = "environment.create"
			env = store.Environment{ID: randomID(), ProjectID: project.ID, WorkspaceID: project.Parent, Kind: "persistent", RefKind: "default", State: "enabled", Version: 1}
		} else {
			var err error
			env, err = tx.GetEnvironment(project.ID, path[0])
			if err != nil {
				return err
			}
			if env.Kind != "persistent" || env.State == "archived" {
				return sql.ErrNoRows
			}
			if !x.environmentAllows(tx, project, env.ID, "environments.manage") {
				return errEnvironmentDenied
			}
			if edit && patch.Version != env.Version {
				return store.ErrConflict
			}
		}
		if archive {
			verb = "environment.archive"
			var occupied bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM environment_deployments
				WHERE environment_id=? AND state IN ('queued','building','testing','pre_deploy','release','starting','activating','running','unknown'))`, env.ID).Scan(&occupied); err != nil {
				return err
			}
			if env.Production || occupied {
				bad = fmt.Errorf("Production and environments with active or pending deployments cannot be archived")
				return bad
			}
			env.State = "archived"
		} else if err := patch.apply(&env); err != nil {
			bad = err
			return err
		}
		if create {
			if err := tx.CreateEnvironment(env); err != nil {
				return err
			}
		} else if err := tx.UpdateEnvironment(env); err != nil {
			return err
		}
		if env.Production && project.AutoDeploy != env.AutoDeploy {
			project.AutoDeploy = env.AutoDeploy
			if err := tx.Save(project); err != nil {
				return err
			}
		}
		var err error
		env, err = tx.GetEnvironment(project.ID, env.ID)
		if err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), x.uid, verb, env.ID, "system",
			activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}, nil)
	})
	if !environmentWriteResult(w, err, bad) {
		return
	}
	a.publishActivity(x.uid, activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent})
	a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
	reply(w, 200, readEnvironment(env,
		x.can(project, "traffic.view") && x.environmentAllows(a.store.DB, project, env.ID, "traffic.view"),
		x.can(project, "environments.manage") && x.environmentAllows(a.store.DB, project, env.ID, "environments.manage")))
}

func environmentWriteResult(w http.ResponseWriter, err, bad error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "environment or deployment not found")
	case errors.Is(err, errEnvironmentDenied):
		forbidden(w)
	case errors.Is(err, store.ErrConflict):
		fail(w, 409, "environment name or version conflicts, or a deployment is already in progress")
	case bad != nil:
		fail(w, 400, bad.Error())
	default:
		fail(w, 500, "could not update environment")
	}
	return false
}

var environmentInputName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (a *Server) environmentInputsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, id string) {
	if !x.can(project, "project.environment") {
		forbidden(w)
		return
	}
	type inputSettings struct {
		Version int64             `json:"version"`
		Build   map[string]string `json:"build"`
		Runtime map[string]string `json:"runtime"`
	}
	var body inputSettings
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		fail(w, 405, "method not allowed")
		return
	}
	if r.Method == http.MethodPut {
		if decode(w, r, &body) != nil {
			fail(w, 400, "invalid environment inputs")
			return
		}
		for _, values := range []map[string]string{body.Build, body.Runtime} {
			for name, value := range values {
				if !environmentInputName.MatchString(name) || strings.ContainsRune(value, 0) {
					fail(w, 400, "invalid environment variable name or value")
					return
				}
			}
		}
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, id)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, env.ID, "project.environment") {
			return errEnvironmentDenied
		}
		if r.Method == http.MethodPut {
			if env.Version != body.Version {
				return store.ErrConflict
			}
			if err := tx.UpdateEnvironment(env); err != nil {
				return err
			}
			if err := tx.ReplaceEnvironmentInputs(id, map[string]map[string]string{"build": body.Build, "runtime": body.Runtime}); err != nil {
				return err
			}
			env.Version++
		}
		values, err := tx.EnvironmentInputs(id)
		if err != nil {
			return err
		}
		body = inputSettings{Version: env.Version, Build: values["build"], Runtime: values["runtime"]}
		return nil
	})
	if environmentWriteResult(w, err, nil) {
		if r.Method == http.MethodPut {
			a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
		}
		reply(w, 200, body)
	}
}

func (a *Server) environmentDeployAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	rollback := len(path) == 4 && path[3] == "rollback"
	if len(path) != 2 && !rollback {
		fail(w, 404, "not found")
		return
	}
	if !x.can(project, "deploy") {
		forbidden(w)
		return
	}
	var options struct {
		NoCache bool `json:"no_cache"`
		Confirm bool `json:"confirm_compatibility"`
	}
	if err := decode(w, r, &options); err != nil && err != io.EOF {
		fail(w, 400, "invalid deployment options")
		return
	}
	if rollback && !options.Confirm {
		fail(w, 400, "confirm application and storage compatibility before rolling back")
		return
	}
	job := Record{EnvironmentID: path[0], NoCache: options.NoCache}
	trigger := "manual"
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, job.EnvironmentID)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, env.ID, "deploy") {
			return errEnvironmentDenied
		}
		if env.State != "enabled" {
			return store.ErrConflict
		}
		if rollback {
			trigger = "rollback"
			d, err := tx.GetDeployment(env.ID, path[2])
			if err != nil {
				return err
			}
			job.RedeployOf = d.ID
		}
		return nil
	})
	if !environmentWriteResult(w, err, nil) {
		return
	}
	job, err = a.enqueueProjectWith(r.Context(), project, job, projectDispatch{actor: x.uid, trigger: trigger})
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	reply(w, 202, publicRecord(job))
}
