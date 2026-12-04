package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"

	"github.com/sammwyy/startship/internal/store"
)

var bindingAlias = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

func (a *Server) environmentBindingsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	if !x.can(project, "project.environment") {
		forbidden(w)
		return
	}
	list := len(path) == 2 && r.Method == http.MethodGet
	add := len(path) == 2 && r.Method == http.MethodPost
	remove := len(path) == 3 && r.Method == http.MethodDelete
	if !list && !add && !remove {
		fail(w, 405, "method not allowed")
		return
	}
	if !list && !x.at(project.Parent, "")["services.manage"] {
		forbidden(w)
		return
	}
	var body struct {
		store.EnvironmentBinding
		Confirm bool `json:"confirm_shared_credentials"`
	}
	if add && (decode(w, r, &body) != nil || !body.Confirm || !bindingAlias.MatchString(body.Alias)) {
		fail(w, 400, "enter a lowercase DNS alias and confirm that this environment may use the service's shared credentials")
		return
	}
	var bindings []store.EnvironmentBinding
	var bad error
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, path[0])
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, env.ID, "project.environment") {
			return errEnvironmentDenied
		}
		if add {
			var serviceID string
			if err := tx.QueryRow("SELECT id FROM services WHERE id=? AND workspace_id=? AND COALESCE(json_extract(body,'$.node_id'),'')=''", body.ServiceID, env.WorkspaceID).Scan(&serviceID); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO environment_service_bindings(id,environment_id,workspace_id,service_id,alias) VALUES(?,?,?,?,?)",
				randomID(), env.ID, env.WorkspaceID, serviceID, body.Alias); err != nil {
				bad = fmt.Errorf("this alias is already in use")
				return err
			}
		}
		if remove {
			result, err := tx.Exec("DELETE FROM environment_service_bindings WHERE id=? AND environment_id=?", path[2], env.ID)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return sql.ErrNoRows
			}
		}
		if !list {
			if err := tx.UpdateEnvironment(env); err != nil {
				return err
			}
			if err := writeAudit(tx, requestSession(r.Context()), x.uid, "environment.binding.update", env.ID, "system",
				activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}, nil); err != nil {
				return err
			}
		}
		bindings, err = tx.EnvironmentBindings(env.ID)
		return err
	})
	if environmentWriteResult(w, err, bad) {
		if !list {
			a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
		}
		if bindings == nil {
			bindings = []store.EnvironmentBinding{}
		}
		reply(w, 200, bindings)
	}
}

func (a *Server) environmentRuntime(job Record) (map[string]string, []netJoin, error) {
	values, err := a.runtimeEnvironmentSecrets(job)
	if err != nil {
		return nil, nil, err
	}
	var joins []netJoin
	for _, binding := range job.EnvironmentBindings {
		var body, workspace string
		err := a.store.DB.QueryRow(`SELECT s.body,s.workspace_id FROM environment_service_bindings b JOIN services s
			ON s.id=b.service_id AND s.workspace_id=b.workspace_id WHERE b.id=? AND b.environment_id=? AND s.id=? AND b.alias=?`,
			binding.ID, job.EnvironmentTarget, binding.ServiceID, binding.Alias).Scan(&body, &workspace)
		var service Service
		if err != nil || json.Unmarshal([]byte(body), &service) != nil || service.WorkspaceID != workspace || service.NodeID != "" {
			return nil, nil, fmt.Errorf("service binding %s is no longer available", binding.Alias)
		}
		engine, ok := service.engineDefinition()
		if !ok {
			return nil, nil, fmt.Errorf("service binding %s has no supported engine", binding.Alias)
		}
		env := engine.Connection(binding.Alias, engine.Port, service.Config)
		for key := range env {
			if _, conflict := values[key]; conflict {
				return nil, nil, fmt.Errorf("service binding environment name %s conflicts", key)
			}
		}
		maps.Copy(values, env)
		network := "startship-binding-" + binding.ID
		if err := a.ensureBridge(network, "startship.environment="+job.EnvironmentTarget); err != nil {
			return nil, nil, err
		}
		if err := a.joinWorkload(workload{Container: serviceContainer(service.ID), Primary: true}, []netJoin{{Network: network, Label: "startship.environment=" + job.EnvironmentTarget, Names: []string{binding.Alias}}}); err != nil {
			return nil, nil, fmt.Errorf("could not connect service binding %s", binding.Alias)
		}
		joins = append(joins, netJoin{Network: network})
	}
	return values, joins, nil
}
