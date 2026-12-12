package server

import (
	"crypto/cipher"
	"database/sql"
	"maps"
	"net/http"
	"slices"

	"github.com/sammwyy/startship/internal/store"
)

type envGroupVariableView struct {
	Name       string `json:"name"`
	Scope      string `json:"scope"`
	GroupID    string `json:"group_id,omitempty"`
	Group      string `json:"group,omitempty"`
	Overridden bool   `json:"overridden"`
}

type environmentGroupView struct {
	Available []envGroup             `json:"available"`
	Linked    []envGroup             `json:"linked"`
	Variables []envGroupVariableView `json:"variables"`
	CanLink   bool                   `json:"can_link"`
}

type environmentVar struct {
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

type environmentDiffRow struct {
	Name   string          `json:"name"`
	Scope  string          `json:"scope"`
	Left   *environmentVar `json:"left"`
	Right  *environmentVar `json:"right"`
	Status string          `json:"status"`
}

func groupEnvironment(tx *store.Tx, x *access, project Record, id string) (store.Environment, error) {
	env, err := tx.GetEnvironment(project.ID, id)
	if err != nil {
		return env, err
	}
	if env.Kind != "persistent" || env.State == "archived" || env.State == "deleting" {
		return env, sql.ErrNoRows
	}
	if !x.environmentAllows(tx, project, env.ID, "project.environment") {
		return env, errEnvironmentDenied
	}
	return env, nil
}

func scopedExplicitValues(tx *store.Tx, project Record, env store.Environment) (map[string]map[string]string, error) {
	values, err := tx.EnvironmentInputs(env.ID)
	if err != nil {
		return nil, err
	}
	if env.Production {
		runtime := maps.Clone(project.Env)
		if runtime == nil {
			runtime = map[string]string{}
		}
		maps.Copy(runtime, values["runtime"])
		values["runtime"] = runtime
	}
	return values, nil
}

func (a *Server) environmentEnvGroupsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	read := len(path) == 2 && r.Method == http.MethodGet
	link := len(path) == 3 && r.Method == http.MethodPut
	unlink := len(path) == 3 && r.Method == http.MethodDelete
	uncopy := len(path) == 5 && path[2] == "copied" && r.Method == http.MethodDelete &&
		(path[3] == "build" || path[3] == "runtime") && environmentInputName.MatchString(path[4])
	if !read && !link && !unlink && !uncopy {
		fail(w, 405, "method not allowed")
		return
	}
	workspace := projectWorkspace(project)
	canLink := x.at(workspace, "")["workspace.manage"]
	if !x.can(project, "project.environment") || (link || unlink || uncopy) && !canLink {
		forbidden(w)
		return
	}
	view := environmentGroupView{Available: []envGroup{}, Variables: []envGroupVariableView{}, CanLink: canLink}
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := groupEnvironment(tx, x, project, path[0])
		if err != nil {
			return err
		}
		switch {
		case link || unlink:
			var group string
			if err := tx.QueryRow("SELECT id FROM workspace_env_groups WHERE workspace_id=? AND id=?", env.WorkspaceID, path[2]).Scan(&group); err != nil {
				return err
			}
			if link {
				_, err = tx.Exec(`INSERT INTO environment_env_groups(environment_id,group_id,workspace_id,position)
					VALUES(?,?,?,(SELECT coalesce(max(position),0)+1 FROM environment_env_groups WHERE environment_id=?))
					ON CONFLICT(environment_id,group_id) DO NOTHING`, env.ID, group, env.WorkspaceID, env.ID)
			} else {
				_, err = tx.Exec("DELETE FROM environment_env_groups WHERE environment_id=? AND group_id=?", env.ID, group)
			}
		case uncopy:
			_, err = tx.Exec("DELETE FROM environment_copied_env_values WHERE environment_id=? AND scope=? AND name=?", env.ID, path[3], path[4])
		}
		if err != nil {
			return err
		}
		if canLink {
			view.Available, err = envGroups(tx, env.WorkspaceID, "")
			if err != nil {
				return err
			}
		}
		view.Linked, err = envGroups(tx, env.WorkspaceID, env.ID)
		if err != nil {
			return err
		}
		inputs, err := groupInputs(tx, env.ID)
		if err != nil {
			return err
		}
		explicit, err := scopedExplicitValues(tx, project, env)
		if err != nil {
			return err
		}
		secrets, err := snapshotEnvironmentSecrets(tx, env.ID)
		if err != nil {
			return err
		}
		effective := resolveGroupInputs(inputs, explicit["build"], explicit["runtime"], secrets)
		for _, v := range inputs {
			for _, scope := range []string{"build", "runtime"} {
				if v.scope != "" && v.scope != scope {
					continue
				}
				winner, ok := effective[scope][v.name]
				view.Variables = append(view.Variables, envGroupVariableView{v.name, scope, v.groupID, v.groupName, !ok || winner.groupID != v.groupID})
			}
		}
		return nil
	})
	if envGroupResult(w, err) {
		if !read {
			a.live.publish(liveEvent{changeKey: "env-groups:" + workspace})
		}
		reply(w, 200, view)
	}
}

func (a *Server) effectiveDiffValues(tx *store.Tx, project Record, env store.Environment) (map[string]map[string]environmentVar, error) {
	explicit, err := scopedExplicitValues(tx, project, env)
	if err != nil {
		return nil, err
	}
	secrets, err := snapshotEnvironmentSecrets(tx, env.ID)
	if err != nil {
		return nil, err
	}
	inputs, err := groupInputs(tx, env.ID)
	if err != nil {
		return nil, err
	}
	var box cipher.AEAD
	if len(secrets)+len(inputs) > 0 {
		box, err = a.environmentCipher(false)
		if err != nil {
			return nil, err
		}
	}
	out := map[string]map[string]environmentVar{"build": {}, "runtime": {}}
	for scope, vars := range explicit {
		for name, value := range vars {
			out[scope][name] = environmentVar{Value: value}
		}
	}
	for scope, vars := range resolveGroupInputs(inputs, explicit["build"], explicit["runtime"], secrets) {
		for name, v := range vars {
			plain, err := groupOpen(box, v.aad(env.ID), v.ciphertext)
			if err != nil {
				return nil, err
			}
			out[scope][name] = environmentVar{Value: string(plain), Secret: true}
		}
	}
	for name, id := range secrets {
		var sealed []byte
		if err := tx.QueryRow("SELECT ciphertext FROM environment_secret_versions WHERE id=?", id).Scan(&sealed); err != nil {
			return nil, err
		}
		plain, err := groupOpen(box, string(environmentSecretAAD(env.ID, name, id)), sealed)
		if err != nil {
			return nil, err
		}
		out["runtime"][name] = environmentVar{Value: string(plain), Secret: true}
	}
	return out, nil
}

func maskDiffSide(v environmentVar, ok, secret bool) *environmentVar {
	if !ok {
		return nil
	}
	if secret {
		v.Value, v.Secret = "", true
	}
	return &v
}

func compareEnvironmentValues(left, right map[string]map[string]environmentVar) []environmentDiffRow {
	out := []environmentDiffRow{}
	for _, scope := range []string{"build", "runtime"} {
		keys := map[string]bool{}
		for k := range left[scope] {
			keys[k] = true
		}
		for k := range right[scope] {
			keys[k] = true
		}
		for _, name := range slices.Sorted(maps.Keys(keys)) {
			l, lok := left[scope][name]
			r, rok := right[scope][name]
			status := "different"
			switch {
			case !lok:
				status = "missing_left"
			case !rok:
				status = "missing_right"
			case l.Value == r.Value:
				continue
			}
			secret := l.Secret || r.Secret
			out = append(out, environmentDiffRow{name, scope, maskDiffSide(l, lok, secret), maskDiffSide(r, rok, secret), status})
		}
	}
	return out
}

func (a *Server) environmentDiffAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	syncMissing := r.Method == http.MethodPost && len(path) == 3 && path[2] == "sync"
	if !syncMissing && !(r.Method == http.MethodGet && len(path) == 2) {
		fail(w, 405, "method not allowed")
		return
	}
	if !x.can(project, "project.environment") {
		forbidden(w)
		return
	}
	target := r.URL.Query().Get("target")
	if target == "" || target == path[0] {
		fail(w, 400, "select two different environments")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	canCopySecrets := x.at(projectWorkspace(project), "")["workspace.manage"] && x.can(project, "environment.secrets.manage")
	var diff []environmentDiffRow
	err := a.store.Tx(func(tx *store.Tx) error {
		left, err := groupEnvironment(tx, x, project, path[0])
		if err != nil {
			return err
		}
		right, err := groupEnvironment(tx, x, project, target)
		if err != nil {
			return err
		}
		l, err := a.effectiveDiffValues(tx, project, left)
		if err != nil {
			return err
		}
		r, err := a.effectiveDiffValues(tx, project, right)
		if err != nil {
			return err
		}
		diff = compareEnvironmentValues(l, r)
		if !syncMissing {
			return nil
		}
		if err := a.copyMissingEnvironmentVars(tx, x, project, left, right, l, r, canCopySecrets); err != nil {
			return err
		}
		for scope, values := range l {
			for key, value := range values {
				if _, exists := r[scope][key]; !exists {
					r[scope][key] = value
				}
			}
		}
		diff = compareEnvironmentValues(l, r)
		return nil
	})
	if envGroupResult(w, err) {
		if syncMissing {
			a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
			a.live.publish(liveEvent{changeKey: "env-groups:" + projectWorkspace(project)})
		}
		reply(w, 200, diff)
	}
}

func (a *Server) copyMissingEnvironmentVars(tx *store.Tx, x *access, project Record, left, right store.Environment, source, target map[string]map[string]environmentVar, canCopySecrets bool) error {
	inputs, err := tx.EnvironmentInputs(right.ID)
	if err != nil {
		return err
	}
	var box cipher.AEAD
	changed := false
	for scope, vars := range source {
		for name, v := range vars {
			if _, exists := target[scope][name]; exists {
				continue
			}
			changed = true
			if !v.Secret {
				inputs[scope][name] = v.Value
				continue
			}
			if !canCopySecrets ||
				!x.environmentAllows(tx, project, left.ID, "environment.secrets.manage") ||
				!x.environmentAllows(tx, project, right.ID, "environment.secrets.manage") {
				return errEnvironmentDenied
			}
			if box == nil {
				box, err = a.environmentCipher(false)
				if err != nil {
					return err
				}
			}
			sealed := groupSeal(box, (groupInput{scope: scope, name: name}).aad(right.ID), []byte(v.Value))
			if _, err := tx.Exec("INSERT INTO environment_copied_env_values(environment_id,scope,name,ciphertext) VALUES(?,?,?,?)", right.ID, scope, name, sealed); err != nil {
				return err
			}
		}
	}
	if !changed {
		return nil
	}
	if err := tx.UpdateEnvironment(right); err != nil {
		return err
	}
	return tx.ReplaceEnvironmentInputs(right.ID, inputs)
}
