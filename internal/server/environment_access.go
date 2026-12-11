package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/sammwyy/startship/internal/store"
)

type environmentDeny struct {
	SubjectType string `json:"subject_type"`
	SubjectID   string `json:"subject_id"`
	Permission  string `json:"permission"`
}

type environmentAccessPolicy struct {
	Version int64             `json:"version"`
	Denies  []environmentDeny `json:"denies"`
}

type environmentPolicyReader interface {
	QueryRow(string, ...any) *sql.Row
}

func (x *access) environmentAllows(db environmentPolicyReader, project Record, id, permission string) bool {
	if x.admin {
		return true
	}
	var denied bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM environments e JOIN environment_denies d ON d.environment_id=e.id
		WHERE e.project_id=? AND ((? != '' AND e.id=?) OR (? = '' AND e.production=1 AND e.state!='archived'))
		AND d.permission IN ('project.view',?)
		AND ((d.subject_type='user' AND d.subject_id=?) OR (d.subject_type='role' AND EXISTS(
			SELECT 1 FROM role_assignments a WHERE a.user_id=? AND a.role_id=d.subject_id
			AND (a.scope='platform' OR a.scope='workspace' AND a.scope_id=e.workspace_id OR a.scope='project' AND a.scope_id=e.project_id)))))`,
		project.ID, id, id, id, permission, x.uid, x.uid).Scan(&denied)
	return err == nil && !denied
}

func (x *access) productionAllows(project Record, permission string) bool {
	return x.environmentAllows(x.a.store.DB, project, "", permission)
}

func (x *access) canProduction(project Record, permission string) bool {
	return x.can(project, permission) && x.productionAllows(project, permission)
}

func recordEnvironmentID(r Record) string {
	if r.PreviewID != "" {
		return r.PreviewID
	}
	if r.Kind == "previews" {
		return r.ID
	}
	return r.EnvironmentID
}

func (x *access) recordEnvironmentAllows(r Record, project, permission string) bool {
	id := recordEnvironmentID(r)
	if id == "" && r.AppID != "" && r.Kind != "apps" {
		if app, err := x.a.store.Get(r.AppID); err == nil {
			id = recordEnvironmentID(app)
		}
	}
	return x.environmentAllows(x.a.store.DB, Record{ID: project}, id, permission)
}

func readEnvironmentDenies(tx *store.Tx, id string) ([]environmentDeny, error) {
	rows, err := tx.Query(`SELECT subject_type,subject_id,permission FROM environment_denies
		WHERE environment_id=? ORDER BY subject_type,subject_id,permission`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := []environmentDeny{}
	for rows.Next() {
		var rule environmentDeny
		if err := rows.Scan(&rule.SubjectType, &rule.SubjectID, &rule.Permission); err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

var errEnvironmentDenied = errors.New("environment access denied")

func (a *Server) environmentAccessAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, id string) {
	const permission = "environment.access.manage"
	if !x.can(project, permission) {
		forbidden(w)
		return
	}
	put := r.Method == http.MethodPut
	if !put && r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	var policy environmentAccessPolicy
	var bad error
	workspace := projectWorkspace(project)
	mine := x.at(workspace, project.ID)
	if put {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if dec.Decode(&policy) != nil || dec.Decode(new(any)) != io.EOF || policy.Version < 1 || policy.Denies == nil || len(policy.Denies) > 500 {
			fail(w, 400, "provide a version and up to 500 deny rules")
			return
		}
		seen := map[environmentDeny]bool{}
		for _, d := range policy.Denies {
			if (d.SubjectType != "role" && d.SubjectType != "user") || d.SubjectID == "" || permissionByKey[d.Permission].Scope != scopeProject || seen[d] {
				fail(w, 400, "invalid or duplicate environment deny rule")
				return
			}
			seen[d] = true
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
		if !x.environmentAllows(tx, project, id, permission) {
			return errEnvironmentDenied
		}
		old, err := readEnvironmentDenies(tx, id)
		if err != nil {
			return err
		}
		if !put {
			policy = environmentAccessPolicy{Version: env.Version, Denies: old}
			return nil
		}
		if env.Version != policy.Version {
			return store.ErrConflict
		}
		for _, rule := range old {
			if !slices.Contains(policy.Denies, rule) && (!mine[rule.Permission] || !x.environmentAllows(tx, project, id, rule.Permission)) {
				return errEnvironmentDenied
			}
		}
		for _, rule := range policy.Denies {
			if slices.Contains(old, rule) {
				continue
			}
			if !mine[rule.Permission] || !x.environmentAllows(tx, project, id, rule.Permission) {
				return errEnvironmentDenied
			}
			var assigned bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM role_assignments WHERE
				((?='role' AND role_id=?) OR (?='user' AND user_id=?))
				AND (scope='platform' OR scope='workspace' AND scope_id=? OR scope='project' AND scope_id=?))`,
				rule.SubjectType, rule.SubjectID, rule.SubjectType, rule.SubjectID, workspace, project.ID).Scan(&assigned); err != nil {
				return err
			}
			if !assigned {
				bad = errors.New("deny rules must target a user or role assigned to the project or an ancestor scope")
				return bad
			}
		}
		if _, err := tx.Exec("DELETE FROM environment_denies WHERE environment_id=?", id); err != nil {
			return err
		}
		for _, rule := range policy.Denies {
			if _, err := tx.Exec("INSERT INTO environment_denies VALUES(?,?,?,?)", id, rule.SubjectType, rule.SubjectID, rule.Permission); err != nil {
				return err
			}
		}
		if err := tx.UpdateEnvironment(env); err != nil {
			return err
		}
		policy.Version++
		return writeAudit(tx, requestSession(r.Context()), x.uid, "environment.access.update", id, "system",
			activityScope{kind: scopeProject, id: project.ID, workspace: workspace}, policy.Denies)
	})
	if environmentWriteResult(w, err, bad) {
		if put {
			a.live.publish(liveEvent{changeKey: "environments:" + project.ID, record: project})
			a.publishActivity(x.uid, activityScope{kind: scopeProject, id: project.ID, workspace: workspace})
		}
		reply(w, 200, policy)
	}
}
