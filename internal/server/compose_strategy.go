package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/compose"
	"github.com/sammwyy/startship/internal/store"
)

type composeStrategy struct {
	compose.Config
	Service string `json:"ingress_service,omitempty"`
	Port    int    `json:"ingress_port,omitempty"`
}

func (c composeStrategy) validate() error {
	if err := c.Config.Validate(); err != nil {
		return err
	}
	for _, name := range []string{c.Directory, c.File} {
		if !safeRoot(name) || strings.ContainsAny(name, "\\$:\x00") {
			return fmt.Errorf("Compose paths must be checkout-relative")
		}
	}
	if (c.Service == "") != (c.Port == 0) || c.Port < 0 || c.Port > 65535 {
		return fmt.Errorf("specify both an ingress service and container port, or neither")
	}
	return nil
}

type projectStrategy struct {
	Kind    string          `json:"kind"`
	Config  composeStrategy `json:"config"`
	Version int64           `json:"version"`
}

func readStrategy(tx *store.Tx, project string) (projectStrategy, error) {
	var s projectStrategy
	var config string
	err := tx.QueryRow("SELECT kind,config,version FROM project_deploy_strategies WHERE project_id=?", project).
		Scan(&s.Kind, &config, &s.Version)
	if err == nil {
		err = json.Unmarshal([]byte(config), &s.Config)
	}
	return s, err
}

func (a *Server) projectStrategyAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	if !x.can(project, "project.view") {
		forbidden(w)
		return
	}
	if len(path) == 2 && path[0] == "compose" && path[1] == "validate" && r.Method == http.MethodPost {
		if !x.can(project, "project.settings") {
			forbidden(w)
			return
		}
		a.composeValidateAPI(w, r, x, project)
		return
	}
	if len(path) != 0 || r.Method != http.MethodGet && r.Method != http.MethodPut {
		fail(w, 405, "method not allowed")
		return
	}
	var proposed projectStrategy
	if r.Method == http.MethodPut {
		if !x.can(project, "project.settings") {
			forbidden(w)
			return
		}
		if decode(w, r, &proposed) != nil || proposed.Kind != "standard" && proposed.Kind != "compose" {
			fail(w, 400, "strategy must be standard or compose")
			return
		}
		if proposed.Kind == "standard" {
			proposed.Config = composeStrategy{}
		}
		if err := proposed.Config.validate(); err != nil {
			fail(w, 400, err.Error())
			return
		}
	}
	var result projectStrategy
	err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		result, err = readStrategy(tx, project.ID)
		if err != nil || r.Method == http.MethodGet {
			return err
		}
		targets, err := tx.EnvironmentsForProject(project.ID)
		if err != nil {
			return err
		}
		for _, target := range targets {
			if target.Kind == "persistent" && !x.environmentAllows(tx, project, target.ID, "project.settings") {
				return errEnvironmentDenied
			}
		}
		if proposed.Version != result.Version {
			return store.ErrConflict
		}
		if result.Kind != proposed.Kind {
			var busy bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM environment_deployments WHERE project_id=? AND
				state IN ('queued','building','testing','pre_deploy','release','starting','activating','running','unknown'))`, project.ID).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return store.ErrConflict
			}
		}
		config, err := json.Marshal(proposed.Config)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE project_deploy_strategies SET kind=?,config=?,version=version+1 WHERE project_id=?",
			proposed.Kind, string(config), project.ID); err != nil {
			return err
		}
		result, err = readStrategy(tx, project.ID)
		if err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), x.uid, "project.strategy.update", project.ID, "system",
			activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}, map[string]string{"strategy": result.Kind})
	})
	if environmentWriteResult(w, err, nil) {
		reply(w, 200, result)
	}
}

func (a *Server) composeValidateAPI(w http.ResponseWriter, r *http.Request, x *access, project Record) {
	var req struct {
		Config      composeStrategy `json:"config"`
		Environment string          `json:"environment_id"`
	}
	if err := decode(w, r, &req); err != nil && err != io.EOF {
		fail(w, 400, "invalid Compose validation settings")
		return
	}
	if err := req.Config.validate(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	var inputs map[string]map[string]string
	err := a.store.Tx(func(tx *store.Tx) error {
		var env store.Environment
		var err error
		project.ProjectID = project.ID
		project.EnvironmentID = req.Environment
		env, err = projectEnvironment(tx, project)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, Record{ID: project.ID}, env.ID, "project.settings") {
			return errEnvironmentDenied
		}
		if env.SourceRef != nil {
			project.Branch = *env.SourceRef
		}
		inputs, err = tx.EnvironmentInputs(env.ID)
		return err
	})
	if !environmentWriteResult(w, err, nil) {
		return
	}
	if !compose.Probe(r.Context()).Available {
		fail(w, 503, compose.Unavailable)
		return
	}
	if project.Branch == "" {
		project.Branch = "main"
	}
	dir, err := os.MkdirTemp(a.data, "compose-validation-")
	if err != nil {
		fail(w, 500, "could not create Compose validation directory")
		return
	}
	defer os.RemoveAll(dir)
	checkout := filepath.Join(dir, "source")
	if err := a.clone(project, checkout, io.Discard); err != nil {
		fail(w, 400, "could not check out the configured project source")
		return
	}
	if err := os.RemoveAll(filepath.Join(checkout, ".git")); err != nil {
		fail(w, 500, "could not prepare Compose source")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	model, err := compose.Render(ctx, checkout, "startship-validation", req.Config.Config, inputs["build"])
	if err == nil {
		err = checkComposeIngress(model, req.Config)
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	names := func(key string) []string {
		items, _ := model[key].(map[string]any)
		out := make([]string, 0, len(items))
		for k := range items {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	reply(w, 200, map[string]any{"services": names("services"), "volumes": names("volumes"), "networks": names("networks")})
}

func checkComposeIngress(model compose.Model, config composeStrategy) error {
	if config.Service == "" {
		return nil
	}
	service, ok := model.Services()[config.Service].(map[string]any)
	if !ok {
		return errors.New("ingress service is not enabled in the selected Compose profiles")
	}
	expose, _ := service["expose"].([]any)
	for _, v := range expose {
		if v == fmt.Sprint(config.Port) || v == fmt.Sprintf("%d/tcp", config.Port) {
			return nil
		}
	}
	return fmt.Errorf("ingress service %s must declare container port %d under expose", config.Service, config.Port)
}
