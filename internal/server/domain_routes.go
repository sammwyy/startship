package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"

	"github.com/sammwyy/startship/internal/store"
)

type previewRouteClaim struct {
	id, source, workspace, environment, host, prefix string
}

func bindPendingProjectRoutes(tx *store.Tx, project Record, containers []Record) error {
	routes, err := tx.List("routes", project.Owner)
	if err != nil {
		return err
	}
	for _, route := range routes {
		if route.ProjectID != project.ID || route.AppID != "" || route.RootDir == "" || route.EnvironmentID != "" {
			continue
		}
		for _, container := range containers {
			if filepath.Clean(container.RootDir) == filepath.Clean(route.RootDir) ||
				(route.RootDir == "." && len(containers) == 1) {
				route.AppID = container.ID
				if err := tx.Save(route); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func (a *Server) syncPreviewClaims(wanted []previewRouteClaim) (map[string]bool, error) {
	accepted := map[string]bool{}
	err := a.store.Tx(func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT r.id,r.source_route_id,e.workspace_id,r.environment_id,r.host,r.path_prefix
			FROM environment_routes r JOIN environments e ON e.id=r.environment_id WHERE r.id<>r.source_route_id`)
		if err != nil {
			return err
		}
		existing := map[string]previewRouteClaim{}
		for rows.Next() {
			var c previewRouteClaim
			if err := rows.Scan(&c.id, &c.source, &c.workspace, &c.environment, &c.host, &c.prefix); err != nil {
				rows.Close()
				return err
			}
			existing[c.id] = c
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		keep := map[string]previewRouteClaim{}
		for _, c := range wanted {
			if existing[c.id] == c {
				keep[c.id] = c
			}
		}
		for id, c := range existing {
			if keep[id] != c {
				if _, err := tx.Exec("DELETE FROM environment_routes WHERE id=?", id); err != nil {
					return err
				}
			}
		}
		for _, c := range wanted {
			var projectID string
			err := tx.QueryRow(`SELECT e.project_id FROM environments e JOIN environment_routes r ON r.id=?
				JOIN environments src ON src.id=r.environment_id AND src.project_id=e.project_id
				WHERE e.id=? AND e.kind='preview' AND r.path_prefix=?`, c.source, c.environment, c.prefix).Scan(&projectID)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return err
			}
			var routeID string
			err = tx.QueryRow("SELECT id FROM environment_routes WHERE host=? AND path_prefix=?", c.host, c.prefix).Scan(&routeID)
			if err == nil && routeID != c.id {
				continue
			}
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			acquired, err := a.claimHost(tx, c.workspace, targetEnvironment, c.environment, c.host, false)
			if err != nil {
				var problem domainError
				if errors.As(err, &problem) {
					if _, err := tx.Exec("DELETE FROM environment_routes WHERE id=?", c.id); err != nil {
						return err
					}
					continue
				}
				return err
			}
			if _, err := tx.Exec(`INSERT INTO environment_routes(id,source_route_id,environment_id,host,path_prefix) VALUES(?,?,?,?,?)
				ON CONFLICT(id) DO NOTHING`, c.id, c.source, c.environment, c.host, c.prefix); err != nil {
				return err
			}
			if acquired {
				scope := activityScope{kind: scopeProject, id: projectID, workspace: c.workspace}
				if err := writeAudit(tx, sessionIdentity{}, "", "route.claim", c.host, "system", scope, map[string]string{"environment_id": c.environment}); err != nil {
					return err
				}
			}
			accepted[c.id] = true
		}
		return nil
	})
	return accepted, err
}

func (a *Server) committedEnvironmentRoute(route Record) bool {
	var workspace, environment string
	var adminBypass bool
	err := a.store.DB.QueryRow(`SELECT h.workspace_id,e.id,h.admin_bypass FROM environment_routes r
		JOIN host_claims h ON h.host=r.host AND h.target_kind='environment' AND h.target_id=r.environment_id
		JOIN environments e ON e.id=r.environment_id AND e.workspace_id=h.workspace_id
		WHERE r.id=? AND r.host=? AND r.path_prefix=? AND e.project_id=?`, route.ID, route.Host, route.PathPrefix, route.ProjectID).Scan(&workspace, &environment, &adminBypass)
	if err != nil {
		return false
	}
	_, err = a.authorizeHost(a.store.DB, workspace, targetEnvironment, environment, route.Host, adminBypass)
	return err == nil
}

func (a *Server) committedRecipeRoute(app recipeApp, host string) bool {
	var adminBypass bool
	err := a.store.DB.QueryRow(`SELECT admin_bypass FROM host_claims
		WHERE host=? AND workspace_id=? AND target_kind='recipe_app' AND target_id=?`, host, app.WorkspaceID, app.ID).Scan(&adminBypass)
	if err != nil {
		return false
	}
	_, err = a.authorizeHost(a.store.DB, app.WorkspaceID, targetRecipeApp, app.ID, host, adminBypass)
	return err == nil
}

type eligibleDomain struct {
	Name     string        `json:"name"`
	Coverage string        `json:"coverage"`
	Policy   string        `json:"policy"`
	Grants   []domainGrant `json:"grants,omitempty"`
}

func eligibleDomains(q domainQuery, ws, project, environment string) ([]eligibleDomain, error) {
	domains, err := readDomains(q, ws)
	if err != nil {
		return nil, err
	}
	result := []eligibleDomain{}
	for _, d := range domains {
		grants, err := domainGrants(q, d.ID, project)
		if err != nil {
			return nil, err
		}
		for _, zone := range []string{coverageApex, coverageDescendants} {
			policy := d.policy(zone)
			if policy == "" {
				continue
			}
			entry := eligibleDomain{Name: d.Name, Coverage: zone, Policy: policy}
			for _, grant := range grants {
				if grant.Coverage == zone && (grant.EnvironmentID == "" || grant.EnvironmentID == environment) && grant.validate(d) {
					entry.Grants = append(entry.Grants, grant)
				}
			}
			if policy == policyAll || len(entry.Grants) > 0 {
				result = append(result, entry)
			}
		}
	}
	return result, nil
}

func (a *Server) eligibleDomainsAPI(w http.ResponseWriter, project Record, environment string) {
	var result []eligibleDomain
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(project.ID, environment)
		if environment == "" {
			env, err = tx.ProductionEnvironment(project.ID)
		}
		if err != nil || env.WorkspaceID != projectWorkspace(project) || env.State != "enabled" {
			return domainFailure(404, "environment not found")
		}
		result, err = eligibleDomains(tx, env.WorkspaceID, env.ProjectID, env.ID)
		return err
	})
	if err != nil {
		reportDomainError(w, err, "could not load eligible domains")
		return
	}
	reply(w, 200, result)
}

func (a *Server) saveEnvironmentRoute(ctx context.Context, tx *store.Tx, uid string, route Record, environment string, adminBypass bool) error {
	if environment == "" {
		err := tx.QueryRow("SELECT environment_id FROM environment_routes WHERE id=?", route.ID).Scan(&environment)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	env, err := tx.GetEnvironment(route.ProjectID, environment)
	if environment == "" {
		env, err = tx.ProductionEnvironment(route.ProjectID)
	}
	if err != nil || env.Kind != "persistent" {
		return domainFailure(403, "routes require a persistent project environment")
	}
	if route.EnvironmentID != env.ID && !(env.Production && route.EnvironmentID == "") {
		return domainFailure(400, "route container does not belong to the selected environment")
	}
	scope := activityScope{kind: scopeProject, id: env.ProjectID, workspace: env.WorkspaceID}
	var previous string
	err = tx.QueryRow("SELECT host FROM environment_routes WHERE id=? AND environment_id=?", route.ID, env.ID).Scan(&previous)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if previous != "" && previous != route.Host {
		if _, err := tx.Exec("DELETE FROM environment_routes WHERE id=?", route.ID); err != nil {
			return err
		}
		if err := auditRouteRelease(ctx, tx, uid, previous, scope); err != nil {
			return err
		}
	}
	acquired, err := a.claimHost(tx, env.WorkspaceID, targetEnvironment, env.ID, route.Host, adminBypass)
	if err != nil {
		return err
	}
	var existing string
	err = tx.QueryRow("SELECT id FROM environment_routes WHERE host=? AND path_prefix=?", route.Host, route.PathPrefix).Scan(&existing)
	if err == nil && existing != route.ID {
		return domainFailure(409, "a route already uses this hostname and path")
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err := tx.Save(route); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO environment_routes(id,source_route_id,environment_id,host,path_prefix) VALUES(?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET path_prefix=excluded.path_prefix`, route.ID, route.ID, env.ID, route.Host, route.PathPrefix); err != nil {
		return err
	}
	if acquired {
		return writeAudit(tx, requestSession(ctx), uid, "route.claim", route.Host, "system", scope, map[string]string{"environment_id": env.ID})
	}
	return nil
}

func auditRouteRelease(ctx context.Context, tx *store.Tx, uid, host string, scope activityScope) error {
	var claimed bool
	if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM host_claims WHERE host=?)", host).Scan(&claimed); err != nil || claimed {
		return err
	}
	return writeAudit(tx, requestSession(ctx), uid, "route.release", host, "system", scope, nil)
}

func (a *Server) productionEnvironment(projectID string) string {
	var id string
	a.store.DB.QueryRow("SELECT id FROM environments WHERE project_id=? AND production=1 AND state!='archived'", projectID).Scan(&id)
	return id
}
