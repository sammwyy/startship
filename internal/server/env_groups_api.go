package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/sammwyy/startship/internal/migrate"
	"github.com/sammwyy/startship/internal/server/environments"
	"github.com/sammwyy/startship/internal/store"
)

type envGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type envGroupUse struct {
	ProjectID     string `json:"project_id"`
	Project       string `json:"project"`
	EnvironmentID string `json:"environment_id"`
	Environment   string `json:"environment"`
}

type envGroupDetails struct {
	envGroup
	Keys     []string      `json:"keys"`
	Affected []envGroupUse `json:"affected"`
}

func envGroups(tx *store.Tx, workspace, environment string) ([]envGroup, error) {
	query := "SELECT id,name FROM workspace_env_groups WHERE workspace_id=? ORDER BY name,id"
	args := []any{workspace}
	if environment != "" {
		query = `SELECT g.id,g.name FROM workspace_env_groups g JOIN environment_env_groups l ON g.id=l.group_id
			WHERE g.workspace_id=? AND l.environment_id=? ORDER BY l.position`
		args = append(args, environment)
	}
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []envGroup{}
	for rows.Next() {
		var group envGroup
		if err := rows.Scan(&group.ID, &group.Name); err != nil {
			return nil, err
		}
		result = append(result, group)
	}
	return result, rows.Err()
}

func envGroupDetail(tx *store.Tx, x *access, group envGroup, visible map[string]bool) (envGroupDetails, error) {
	out := envGroupDetails{envGroup: group, Keys: []string{}, Affected: []envGroupUse{}}
	rows, err := tx.Query("SELECT name FROM workspace_env_group_values WHERE group_id=? ORDER BY name", group.ID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return out, err
		}
		out.Keys = append(out.Keys, key)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, err
	}
	rows, err = tx.Query(`SELECT l.environment_id,e.name,e.project_id FROM environment_env_groups l
		JOIN environments e ON e.id=l.environment_id WHERE l.group_id=? AND e.state NOT IN ('archived','deleting')
		ORDER BY e.project_id,e.name`, group.ID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item envGroupUse
		if err := rows.Scan(&item.EnvironmentID, &item.Environment, &item.ProjectID); err != nil {
			return out, err
		}
		if !visible[item.ProjectID] {
			continue
		}
		project, err := tx.Get(item.ProjectID)
		if err != nil {
			return out, err
		}
		if x.environmentAllows(tx, project, item.EnvironmentID, "project.view") {
			item.Project = project.Name
			out.Affected = append(out.Affected, item)
		}
	}
	return out, rows.Err()
}

func envGroupResult(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "environment or env group not found")
	case errors.Is(err, errEnvironmentDenied):
		forbidden(w)
	case errors.Is(err, store.ErrConflict):
		fail(w, 409, "an env group already has that name")
	default:
		fail(w, 500, "could not complete env group operation")
	}
	return false
}

func (a *Server) workspaceEnvGroupsAPI(w http.ResponseWriter, r *http.Request, x *access, workspace string, path []string) {
	ws, err := a.store.Get(workspace)
	if err != nil || ws.Kind != "workspaces" || !x.visible(ws) {
		fail(w, 404, "workspace not found")
		return
	}
	if !x.can(ws, "workspace.manage") {
		forbidden(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	method := r.Method
	var name string
	var values map[string]string
	switch {
	case len(path) == 0 && method == http.MethodGet,
		len(path) == 1 && (method == http.MethodGet || method == http.MethodDelete):
	case len(path) == 0 && method == http.MethodPost, len(path) == 1 && method == http.MethodPatch:
		var body struct{ Name string }
		if decode(w, r, &body) != nil || len(strings.TrimSpace(body.Name)) == 0 || len(body.Name) > 120 || strings.ContainsAny(body.Name, "\r\n\x00") {
			fail(w, 400, "enter a group name up to 120 characters")
			return
		}
		name = strings.TrimSpace(body.Name)
	case len(path) == 2 && path[1] == "import" && method == http.MethodPost:
		var body struct{ Content string }
		if decode(w, r, &body) != nil {
			fail(w, 400, "invalid .env import")
			return
		}
		values = migrate.ParseDotEnv(body.Content)
		if len(values) == 0 {
			fail(w, 400, "enter at least one KEY=value assignment")
			return
		}
	case len(path) == 3 && path[1] == "variables" && (method == http.MethodDelete || method == http.MethodPut || method == http.MethodGet):
		if !environmentInputName.MatchString(path[2]) {
			fail(w, 400, "invalid variable name")
			return
		}
		if method == http.MethodPut {
			var body struct{ Value *string }
			if decode(w, r, &body) != nil || body.Value == nil {
				fail(w, 400, "provide a variable value")
				return
			}
			values = map[string]string{path[2]: *body.Value}
		}
	default:
		fail(w, 405, "method not allowed")
		return
	}
	for key, value := range values {
		if !environmentInputName.MatchString(key) || strings.ContainsRune(value, 0) {
			fail(w, 400, "invalid variable name or value")
			return
		}
	}

	var result any
	status := 200
	visible := map[string]bool{}
	if len(path) > 0 && !(method == http.MethodGet && len(path) == 3) {
		for _, project := range a.store.List("projects", "") {
			if projectWorkspace(project) == workspace && x.can(project, "project.view") {
				visible[project.ID] = true
			}
		}
	}
	err = a.store.Tx(func(tx *store.Tx) error {
		if len(path) == 0 && method == http.MethodGet {
			var err error
			result, err = envGroups(tx, workspace, "")
			return err
		}
		group := envGroup{ID: randomID(), Name: name}
		if len(path) > 0 {
			group.ID = path[0]
			if err := tx.QueryRow("SELECT name FROM workspace_env_groups WHERE workspace_id=? AND id=?", workspace, group.ID).Scan(&group.Name); err != nil {
				return err
			}
		}
		switch {
		case name != "":
			var res sql.Result
			var err error
			if len(path) == 0 {
				res, err = tx.Exec("INSERT INTO workspace_env_groups(id,workspace_id,name) VALUES(?,?,?) ON CONFLICT(workspace_id,name) DO NOTHING", group.ID, workspace, name)
				status = 201
			} else {
				res, err = tx.Exec("UPDATE workspace_env_groups SET name=? WHERE id=?", name, group.ID)
				if store.IsUniqueViolation(err) {
					return store.ErrConflict
				}
			}
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				if err != nil {
					return err
				}
				return store.ErrConflict
			}
			group.Name = name
		case method == http.MethodDelete && len(path) == 1:
			result = map[string]string{"id": group.ID}
			_, err := tx.Exec("DELETE FROM workspace_env_groups WHERE id=?", group.ID)
			return err
		case method == http.MethodGet && len(path) == 3:
			var sealed []byte
			if err := tx.QueryRow("SELECT ciphertext FROM workspace_env_group_values WHERE group_id=? AND name=?", group.ID, path[2]).Scan(&sealed); err != nil {
				return err
			}
			box, err := a.environmentCipher(false)
			if err != nil {
				return err
			}
			plain, err := environments.OpenValue(box, (environments.GroupInput{GroupID: group.ID, Name: path[2]}).AAD(""), sealed)
			result = map[string]string{"value": string(plain)}
			return err
		case method == http.MethodDelete && len(path) == 3:
			if _, err := tx.Exec("DELETE FROM workspace_env_group_values WHERE group_id=? AND name=?", group.ID, path[2]); err != nil {
				return err
			}
		case len(values) > 0:
			box, err := a.environmentCipher(true)
			if err != nil {
				return err
			}
			for key, value := range values {
				sealed := environments.SealValue(box, (environments.GroupInput{GroupID: group.ID, Name: key}).AAD(""), []byte(value))
				if _, err := tx.Exec(`INSERT INTO workspace_env_group_values(group_id,name,ciphertext) VALUES(?,?,?)
					ON CONFLICT(group_id,name) DO UPDATE SET ciphertext=excluded.ciphertext`, group.ID, key, sealed); err != nil {
					return err
				}
			}
		}
		var err error
		result, err = envGroupDetail(tx, x, group, visible)
		return err
	})
	if envGroupResult(w, err) {
		if method != http.MethodGet {
			a.live.publish(liveEvent{changeKey: "env-groups:" + workspace})
		}
		reply(w, status, result)
	}
}
