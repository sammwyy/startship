package server

import (
	"context"

	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) saveProject(ctx context.Context, uid string, p Record, create, updateUptime bool) error {
	scope := activityScope{kind: scopeProject, id: p.ID, workspace: p.Parent}
	verb := "project.update"
	if create {
		verb = "project.create"
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		if err := tx.Save(p); err != nil {
			return err
		}
		if create {
			if err := store.CreateProductionEnvironment(tx, p); err != nil {
				return err
			}
		} else {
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
	err := a.store.Tx(func(tx *store.Tx) error {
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
		if err := tx.DeleteProjectTargets(p.ID); err != nil {
			return err
		}
		if err := tx.Delete(p); err != nil {
			return err
		}
		return writeAudit(tx, requestSession(ctx), uid, "project.delete", p.Name, "system", scope, map[string]string{"id": p.ID})
	})
	if err == nil {
		a.publishActivity(uid, scope)
	}
	return err
}
