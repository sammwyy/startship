package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/sammwyy/startship/internal/store"
)

var errProjectDeploying = errors.New("wait for deployments to finish")

func projectMutationFields(body []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		field := token.(string)
		if _, exists := fields[field]; exists {
			return nil, errors.New("duplicate project field")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		fields[field] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("expected one JSON object")
	}
	return fields, nil
}

func (a *Server) saveProject(ctx context.Context, uid string, p Record, create, updateUptime bool) error {
	scope := activityScope{kind: scopeProject, id: p.ID, workspace: p.Parent}
	verb := "project.update"
	if create {
		verb = "project.create"
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		var previous Record
		if !create {
			var err error
			previous, err = tx.Get(p.ID)
			if err != nil {
				return err
			}
		}
		if err := tx.Save(p); err != nil {
			return err
		}
		if create {
			if err := store.CreateProductionEnvironment(tx, p); err != nil {
				return err
			}
		} else if previous.AutoDeploy != p.AutoDeploy {
			if _, err := tx.Exec(`UPDATE environments SET auto_deploy=?,version=version+1
				WHERE project_id=? AND production=1 AND state!='archived' AND auto_deploy!=?`,
				p.AutoDeploy, p.ID, p.AutoDeploy); err != nil {
				return err
			}
		}
		if updateUptime {
			if err := closeUptimeIncident(tx, p.ID, p.UptimeSince); err != nil {
				return err
			}
		}
		return writeAudit(tx, requestSession(ctx), uid, verb, p.Name, "system", scope, map[string]string{"id": p.ID})
	})
	if err == nil {
		a.publishActivity(uid, scope)
	}
	return err
}

func (a *Server) deleteProject(ctx context.Context, uid string, p Record) error {
	scope := activityScope{kind: scopeProject, id: p.ID, workspace: p.Parent}
	var retired []Record
	err := a.store.Tx(func(tx *store.Tx) error {
		var locked bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM execution_locks l JOIN environments e ON e.id=l.resource_id
			WHERE l.resource_kind='environment' AND e.project_id=?)`, p.ID).Scan(&locked); err != nil {
			return err
		}
		if locked {
			return errProjectDeploying
		}
		routes, err := tx.List("routes", "")
		if err != nil {
			return err
		}
		for _, route := range routes {
			if route.ProjectID != p.ID {
				continue
			}
			if err := tx.Delete(route); err != nil {
				return err
			}
			if err := auditRouteRelease(ctx, tx, uid, route.Host, scope); err != nil {
				return err
			}
		}
		apps, err := tx.List("apps", "")
		if err != nil {
			return err
		}
		appIDs := make(map[string]bool)
		for _, app := range apps {
			if app.Parent != p.ID && app.ProjectID != p.ID {
				continue
			}
			appIDs[app.ID] = true
			if err := tx.Delete(app); err != nil {
				return err
			}
		}
		for _, kind := range []string{"deployments", "releases"} {
			records, err := tx.List(kind, "")
			if err != nil {
				return err
			}
			for _, record := range records {
				if record.PreviewID != "" || (record.ProjectID != p.ID && !appIDs[record.AppID] && !appIDs[record.Parent]) {
					continue
				}
				switch record.Status {
				case "queued", "building", "testing", "pre_deploy", "release", "starting", "activating", "unknown":
					return errProjectDeploying
				}
				if err := tx.Delete(record); err != nil {
					return err
				}
				retired = append(retired, record)
			}
		}
		if err := tx.DeleteProjectTargets(p.ID); err != nil {
			return err
		}
		if err := tx.Delete(p); err != nil {
			return err
		}
		return writeAudit(tx, requestSession(ctx), uid, "project.delete", p.Name, "system", scope, map[string]string{"id": p.ID})
	})
	if err == nil {
		for _, record := range retired {
			if record.Kind == "releases" {
				a.retireRemoteDeployment(record.ID)
			}
			if record.Container != "" {
				command("", nil, "docker", "rm", "-f", record.Container)
			}
		}
		a.publishActivity(uid, scope)
	}
	return err
}
