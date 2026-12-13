package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

var errCanaryInProgress = errors.New("resolve the canary rollout before deploying to this environment")
var errCanaryNotReady = errors.New("the canary release is not ready or has changed")
var errCanaryUnavailable = errors.New("canary requires a healthy local standard release in an enabled persistent environment")

type canaryPolicy struct {
	Weight         int              `json:"weight"`
	Sticky         bool             `json:"sticky"`
	HeaderOverride bool             `json:"header_override"`
	Guardrail      *canaryGuardrail `json:"guardrail"`
}

type canaryGuardrail struct {
	ErrorRate   float64 `json:"error_rate"`
	MinRequests int64   `json:"min_requests"`
}

type canaryRollout struct {
	ID     string       `json:"deployment_id"`
	Policy canaryPolicy `json:"policy"`
	State  string       `json:"state"`
}

type canaryStatus struct {
	StableID    string            `json:"stable_deployment_id,omitempty"`
	Rollout     *canaryRollout    `json:"rollout"`
	Metrics     *canaryComparison `json:"metrics"`
	CanManage   bool              `json:"can_manage"`
	LastOutcome string            `json:"last_outcome,omitempty"`
}

func readCanary(q environmentPolicyReader, envID string) (canaryRollout, error) {
	var c canaryRollout
	var policy string
	err := q.QueryRow(`SELECT c.deployment_id,c.policy,d.state FROM environment_canaries c
		JOIN environment_deployments d ON d.id=c.deployment_id WHERE c.environment_id=?`, envID).Scan(&c.ID, &policy, &c.State)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(policy), &c.Policy)
}

func (p canaryPolicy) valid() bool {
	return p.Weight >= 0 && p.Weight <= 100 && (p.Guardrail == nil ||
		p.Guardrail.ErrorRate >= 0 && p.Guardrail.ErrorRate <= 100 && p.Guardrail.MinRequests > 0)
}

func canaryBusy(tx *store.Tx, envID, except string) (bool, error) {
	var busy bool
	err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM execution_locks WHERE resource_kind='environment' AND resource_id=?)
		OR EXISTS (SELECT 1 FROM environment_deployments WHERE environment_id=? AND id!=?
			AND state IN ('queued','building','testing','pre_deploy','release','starting','activating','unknown'))`,
		envID, envID, except).Scan(&busy)
	return busy, err
}

func (a *Server) reserveCanary(tx *store.Tx, env store.Environment, job Record, policy canaryPolicy) error {
	if env.Kind != "persistent" || env.MaintenanceConfig().StopsContainers() || len(job.ComposeConfig) != 0 {
		return errCanaryUnavailable
	}
	busy, err := canaryBusy(tx, env.ID, job.ID)
	if err != nil {
		return err
	}
	if busy {
		return store.ErrConflict
	}
	active, err := tx.ActiveDeployment(env.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return errCanaryUnavailable
	}
	if err != nil {
		return err
	}
	stable, err := tx.Get(active.ID)
	if err != nil {
		return err
	}
	if active.ArtifactID == nil || active.Snapshot.Strategy != "standard" || active.State != "running" || len(stable.ContainerReleases) == 0 {
		return errCanaryUnavailable
	}
	if env.Production {
		project, err := tx.Get(job.ProjectID)
		if err != nil || project.Sleeping {
			return errCanaryUnavailable
		}
	}
	for _, id := range stable.ContainerReleases {
		d, err := tx.Get(id)
		if err != nil || d.RemoteRuntime != "" || d.Status != "running" {
			return errCanaryUnavailable
		}
	}
	body, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO environment_canaries(environment_id,deployment_id,policy) VALUES(?,?,?)", env.ID, job.ID, string(body))
	return err
}

func (a *Server) stageCanary(job Record, revisions []string) error {
	state := a.projectSleepState(job.ProjectID)
	state.mu.Lock()
	defer state.mu.Unlock()
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := projectEnvironment(tx, job)
		if err != nil {
			return err
		}
		if env.State != "enabled" || env.MaintenanceConfig().StopsContainers() {
			return errCanaryUnavailable
		}
		if env.Production {
			p, err := tx.Get(job.ProjectID)
			if err != nil || p.Sleeping {
				return errCanaryUnavailable
			}
		}
		c, err := readCanary(tx, env.ID)
		if err != nil || c.ID != job.ID {
			return errCanaryNotReady
		}
		active, err := tx.ActiveDeployment(env.ID)
		if err != nil {
			return err
		}
		stable, err := tx.Get(active.ID)
		if err != nil {
			return err
		}
		apps := make(map[string]bool)
		for _, id := range stable.ContainerReleases {
			d, err := tx.Get(id)
			if err != nil {
				return err
			}
			apps[d.AppID] = true
		}
		now := time.Now().UTC()
		for _, id := range revisions {
			d, err := tx.Get(id)
			if err != nil {
				return err
			}
			if !apps[d.AppID] || d.Status != "ready" || d.ReleaseID != job.ID {
				return errors.New("canary and stable must have matching application outputs")
			}
			delete(apps, d.AppID)
			d.Status, d.Finished = "running", &now
			if err := tx.Save(d); err != nil {
				return err
			}
		}
		if len(apps) != 0 {
			return errors.New("canary and stable must have matching application outputs")
		}
		if err := tx.SetDeploymentState(job.ID, []string{"activating"}, "running", ""); err != nil {
			return err
		}
		release, err := tx.Get(job.ID)
		if err != nil {
			return err
		}
		release.Status, release.Finished = "running", &now
		return tx.Save(release)
	})
	if err == nil {
		a.canaryChanged(job.ProjectID)
	}
	return err
}

func (a *Server) prepareCanaryPromotion(tx *store.Tx, job Record, actor string) error {
	env, err := projectEnvironment(tx, job)
	if err != nil {
		return err
	}
	c, err := readCanary(tx, env.ID)
	if err != nil || c.ID != job.ID || c.State != "running" || job.Status != "running" {
		return errCanaryNotReady
	}
	if env.State != "enabled" || env.MaintenanceConfig().StopsContainers() {
		return errCanaryUnavailable
	}
	busy, err := canaryBusy(tx, env.ID, job.ID)
	if err != nil {
		return err
	}
	if busy {
		return store.ErrConflict
	}
	if err := tx.SetDeploymentState(job.ID, []string{"running"}, "activating", ""); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM environment_canaries WHERE environment_id=?", env.ID); err != nil {
		return err
	}
	return writeAudit(tx, sessionIdentity{}, actor, "project.canary.promoted", job.ID, "system",
		activityScope{kind: scopeProject, id: job.ProjectID, workspace: env.WorkspaceID}, map[string]string{"environment_id": env.ID})
}

func (a *Server) promoteCanary(projectID, envID, id, actor string) error {
	c, err := readCanary(a.store.DB, envID)
	if err != nil || c.ID != id || c.State != "running" {
		return errCanaryNotReady
	}
	job, err := a.store.Get(id)
	if err != nil {
		return err
	}
	var containers []Record
	for _, revision := range job.ContainerReleases {
		d, err := a.store.Get(revision)
		if err != nil {
			return err
		}
		containers = append(containers, Record{ID: d.AppID})
	}
	err = a.activateProjectRelease(projectID, id, containers, job.ContainerReleases, actor)
	if err == nil {
		a.live.publish(liveEvent{changeKey: "canary:" + projectID})
	}
	return err
}

func (a *Server) abortCanary(projectID, envID, id, actor string, auto bool) error {
	state := a.projectSleepState(projectID)
	state.mu.Lock()
	defer state.mu.Unlock()
	var retired []Record
	reason := "canary_aborted"
	if auto {
		reason = "canary_guardrail"
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(projectID, envID)
		if err != nil {
			return err
		}
		c, err := readCanary(tx, envID)
		if err != nil || c.ID != id || c.State != "running" {
			return errCanaryNotReady
		}
		if auto && !a.canary.tripped(id, c.Policy.Guardrail) {
			return errCanaryNotReady
		}
		busy, err := canaryBusy(tx, env.ID, id)
		if err != nil {
			return err
		}
		if busy {
			return store.ErrConflict
		}
		job, err := tx.Get(id)
		if err != nil {
			return err
		}
		if err := deployment.TransitionIntent(tx, id, []string{"running"}, "cancelled", reason); err != nil {
			return err
		}
		for _, rid := range job.ContainerReleases {
			d, err := tx.Get(rid)
			if err != nil {
				return err
			}
			d.Status, d.MaintenanceStopped = "cancelled", false
			if err := tx.Save(d); err != nil {
				return err
			}
			retired = append(retired, d)
		}
		if _, err := tx.Exec("UPDATE deployment_outputs SET health='stopped' WHERE deployment_id=?", id); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM environment_canaries WHERE environment_id=?", envID); err != nil {
			return err
		}
		return writeAudit(tx, sessionIdentity{}, actor, "project.canary.aborted", id, "system",
			activityScope{kind: scopeProject, id: projectID, workspace: env.WorkspaceID},
			map[string]string{"environment_id": envID, "reason": reason})
	})
	if err != nil {
		return err
	}
	a.canaryChanged(projectID)
	for _, d := range retired {
		if d.Container != "" {
			if err := command("", os.Stderr, "docker", "rm", "-f", d.Container); err != nil {
				return fmt.Errorf("traffic returned to stable, but a canary container could not be removed: %w", err)
			}
		}
	}
	return nil
}

func (a *Server) canaryChanged(projectID string) {
	a.refresh()
	a.live.publish(liveEvent{changeKey: "canary:" + projectID})
}

func (a *Server) canaryRoutes(targets []Target, protection map[string]router.ProtectionScope) (map[string]router.CanaryRoute, error) {
	routes := make(map[string]router.CanaryRoute)
	err := a.store.Tx(func(tx *store.Tx) error {
		loaded := make(map[string]bool)
		policies := make(map[string]canaryPolicy)
		outputs := make(map[string]map[string]Record)
		for _, t := range targets {
			scope := protection[t.Route.ID]
			if scope.Environment == "" || scope.Preview || t.Deployment.Status != "running" {
				continue
			}
			if !loaded[scope.Environment] {
				loaded[scope.Environment] = true
				c, err := readCanary(tx, scope.Environment)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				if c.State != "running" {
					continue
				}
				release, err := tx.Get(c.ID)
				if err != nil || release.Status != "running" {
					continue
				}
				byApp := make(map[string]Record)
				for _, id := range release.ContainerReleases {
					d, err := tx.Get(id)
					if err != nil || d.Status != "running" || d.MaintenanceStopped {
						byApp = nil
						break
					}
					byApp[d.AppID] = d
				}
				outputs[scope.Environment], policies[scope.Environment] = byApp, c.Policy
			}
			if d := outputs[scope.Environment][t.Deployment.AppID]; d.ID != "" {
				p := policies[scope.Environment]
				port := t.Port
				if t.Port == t.Deployment.Port {
					port = d.Port
				}
				routes[t.Route.ID] = router.CanaryRoute{Deployment: d, EnvironmentID: scope.Environment,
					Port: port, Weight: p.Weight, Sticky: p.Sticky, HeaderOverride: p.HeaderOverride}
			}
		}
		a.canary.configure(policies, outputs)
		return nil
	})
	return routes, err
}

func (a *Server) canaryView(x *access, project Record, envID string) (result canaryStatus, err error) {
	err = a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, envID)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" || !x.environmentAllows(tx, project, envID, "project.view") {
			return sql.ErrNoRows
		}
		result.CanManage = x.can(project, "deploy") && x.environmentAllows(tx, project, envID, "deploy")
		stable, err := tx.ActiveDeployment(envID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		result.StableID = stable.ID
		c, err := readCanary(tx, envID)
		if errors.Is(err, sql.ErrNoRows) {
			if stable.ID == "" {
				return nil
			}
			err := tx.QueryRow(`SELECT coalesce(error_code,'') FROM environment_deployments
				WHERE environment_id=? AND trigger='canary' AND generation>? ORDER BY generation DESC LIMIT 1`,
				envID, stable.Generation).Scan(&result.LastOutcome)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if err != nil {
			return err
		}
		result.Rollout = &c
		if x.can(project, "traffic.view") && x.environmentAllows(tx, project, envID, "traffic.view") {
			result.Metrics = a.canary.summary(c.ID)
		}
		return nil
	})
	return
}

func (a *Server) canaryAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	envID := path[0]
	status, err := a.canaryView(x, project, envID)
	if !environmentWriteResult(w, err, nil) {
		return
	}
	if r.Method == http.MethodGet && len(path) == 2 {
		reply(w, 200, status)
		return
	}
	if !status.CanManage {
		forbidden(w)
		return
	}
	var input struct {
		ID       string       `json:"deployment_id"`
		SourceID string       `json:"source_deployment_id"`
		Policy   canaryPolicy `json:"policy"`
	}
	if decode(w, r, &input) != nil || !input.Policy.valid() {
		fail(w, 400, "invalid canary options")
		return
	}
	switch {
	case r.Method == http.MethodPost && len(path) == 2:
		next := Record{EnvironmentID: envID, RedeployOf: input.SourceID}
		job, err := a.enqueueProjectWith(r.Context(), project, next, projectDispatch{actor: x.uid, trigger: "canary", canary: &input.Policy})
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		a.live.publish(liveEvent{changeKey: "canary:" + project.ID})
		reply(w, 202, publicRecord(job))
		return
	case r.Method == http.MethodPut && len(path) == 2:
		body, _ := json.Marshal(input.Policy)
		res, writeErr := a.store.DB.Exec("UPDATE environment_canaries SET policy=? WHERE environment_id=? AND deployment_id=?", string(body), envID, input.ID)
		err = writeErr
		if err == nil {
			if rows, _ := res.RowsAffected(); rows != 1 {
				err = errCanaryNotReady
			} else {
				a.canaryChanged(project.ID)
			}
		}
	case r.Method == http.MethodPost && len(path) == 3 && path[2] == "promote":
		err = a.promoteCanary(project.ID, envID, input.ID, x.uid)
	case r.Method == http.MethodPost && len(path) == 3 && path[2] == "abort":
		err = a.abortCanary(project.ID, envID, input.ID, x.uid, false)
	default:
		fail(w, 405, "method not allowed")
		return
	}
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	status, err = a.canaryView(x, project, envID)
	if environmentWriteResult(w, err, nil) {
		reply(w, 200, status)
	}
}
