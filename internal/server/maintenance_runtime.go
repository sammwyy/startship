package server

import (
	"errors"
	"fmt"
	"log"
	"os"
	"sort"

	"github.com/sammwyy/startship/internal/store"
)

var errMaintenanceStopped = errors.New("environment is in maintenance mode with its containers stopped")

func environmentOwnsDeployment(env store.Environment, environmentID, previewID string) bool {
	if previewID != "" {
		return false
	}
	return environmentID == env.ID || env.Production && environmentID == ""
}

// maintenanceDeployments lists the active local container deployments of env.
func (a *Server) maintenanceDeployments(env store.Environment) []Record {
	var out []Record
	for _, app := range a.store.List("apps", "") {
		if app.ProjectID != env.ProjectID || app.Active == "" || !environmentOwnsDeployment(env, app.EnvironmentID, app.PreviewID) {
			continue
		}
		d, err := a.store.Get(app.Active)
		if err != nil || d.Kind != "deployments" || d.Status != "running" || d.Container == "" || d.RemoteRuntime != "" || d.StaticDir != "" {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// maintenanceStoppedDeployments lists env deployments stopped by maintenance mode.
func (a *Server) maintenanceStoppedDeployments(env store.Environment) []Record {
	var out []Record
	for _, d := range a.store.List("deployments", "") {
		if d.MaintenanceStopped && d.ProjectID == env.ProjectID && environmentOwnsDeployment(env, d.EnvironmentID, d.PreviewID) {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (a *Server) productionMaintenance(projectID string) store.MaintenanceConfig {
	var cfg store.MaintenanceConfig
	_ = a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.ProductionEnvironment(projectID)
		if err == nil {
			cfg = env.MaintenanceConfig()
		}
		return nil
	})
	return cfg
}

// cronPausedByMaintenance reports whether the project's scheduled jobs are paused.
// Scheduled jobs always run against the Production environment.
func (a *Server) cronPausedByMaintenance(projectID string) bool {
	return a.productionMaintenance(projectID).PausesCron()
}

// reconcileMaintenance stops or restarts the environment's containers so they
// match its maintenance settings. It is idempotent and returns how many
// containers remain stopped by maintenance mode.
func (a *Server) reconcileMaintenance(projectID, environmentID string) (int, error) {
	s := a.projectSleepState(projectID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var env store.Environment
	if err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		env, err = tx.GetEnvironment(projectID, environmentID)
		return err
	}); err != nil {
		return 0, err
	}
	a.clearStaleMaintenanceMarkers(env)
	var err error
	if env.Kind == "persistent" && env.State != "archived" && env.MaintenanceConfig().StopsContainers() {
		err = a.stopMaintenanceContainers(env)
	} else {
		err = a.resumeMaintenanceContainers(env)
	}
	stopped := len(a.maintenanceStoppedDeployments(env))
	a.refresh()
	a.live.publish(liveEvent{changeKey: "environments:" + projectID})
	return stopped, err
}

// clearStaleMaintenanceMarkers drops markers left on deployments that are no longer active.
func (a *Server) clearStaleMaintenanceMarkers(env store.Environment) {
	for _, d := range a.maintenanceStoppedDeployments(env) {
		if app, err := a.store.Get(d.AppID); err == nil && app.Active == d.ID && d.Status == "running" {
			continue
		}
		_ = a.store.Update(d.ID, func(r *Record) { r.MaintenanceStopped = false })
	}
}

// maintenanceAfterActivate keeps containers of a release activated during
// maintenance stopped when the environment asks for it.
func (a *Server) maintenanceAfterActivate(projectID, environmentID string) {
	var env store.Environment
	if err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		if environmentID == "" {
			env, err = tx.ProductionEnvironment(projectID)
		} else {
			env, err = tx.GetEnvironment(projectID, environmentID)
		}
		return err
	}); err != nil {
		return
	}
	if !env.MaintenanceConfig().StopsContainers() && len(a.maintenanceStoppedDeployments(env)) == 0 {
		return
	}
	if _, err := a.reconcileMaintenance(projectID, env.ID); err != nil {
		log.Printf("Maintenance after activation %s: %v", env.ID, err)
	}
}

func (a *Server) stopMaintenanceContainers(env store.Environment) error {
	if env.Production {
		if p, err := a.store.Get(env.ProjectID); err == nil && p.Sleeping {
			return nil
		}
	}
	var errs []error
	for _, d := range a.maintenanceDeployments(env) {
		if err := a.store.Update(d.ID, func(r *Record) { r.MaintenanceStopped = true }); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := command("", os.Stderr, "docker", "stop", d.Container); err != nil {
			_ = a.store.Update(d.ID, func(r *Record) { r.MaintenanceStopped = false })
			errs = append(errs, fmt.Errorf("stop %s: %w", d.Container, err))
			continue
		}
		log.Printf("Maintenance: stopped container %s (environment %s)", d.Container, env.ID)
	}
	return errors.Join(errs...)
}

func (a *Server) resumeMaintenanceContainers(env store.Environment) error {
	stopped := a.maintenanceStoppedDeployments(env)
	if len(stopped) == 0 {
		return nil
	}
	sleeping := false
	if env.Production {
		if p, err := a.store.Get(env.ProjectID); err == nil {
			sleeping = p.Sleeping
		}
	}
	var errs []error
	for _, d := range stopped {
		clear := func() error { return a.store.Update(d.ID, func(r *Record) { r.MaintenanceStopped = false }) }
		app, err := a.store.Get(d.AppID)
		if sleeping || err != nil || app.Active != d.ID || d.Status != "running" {
			errs = append(errs, clear())
			continue
		}
		if err := command("", os.Stderr, "docker", "start", d.Container); err != nil {
			errs = append(errs, fmt.Errorf("start %s: %w", d.Container, err), clear(), a.updateProjectRuntime(d.ID, "", "missing"))
			continue
		}
		errs = append(errs, clear())
		if err := a.reconnectRelease(d); err != nil {
			errs = append(errs, fmt.Errorf("probe %s: %w", d.Container, err))
			continue
		}
		log.Printf("Maintenance: restarted container %s (environment %s)", d.Container, env.ID)
	}
	return errors.Join(errs...)
}

// reconcileAllMaintenance re-applies maintenance container state after a daemon restart.
func (a *Server) reconcileAllMaintenance() {
	envs, err := a.store.ActiveEnvironments()
	if err != nil {
		log.Printf("Maintenance reconcile: %v", err)
		return
	}
	for _, env := range envs {
		cfg := env.MaintenanceConfig()
		if !cfg.StopsContainers() && len(a.maintenanceStoppedDeployments(env)) == 0 {
			continue
		}
		if _, err := a.reconcileMaintenance(env.ProjectID, env.ID); err != nil {
			log.Printf("Maintenance reconcile %s: %v", env.ID, err)
		}
	}
}
