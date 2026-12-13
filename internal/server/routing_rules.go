package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/store"
)

type routingRulesView struct {
	Rules     []router.RoutingRule `json:"rules"`
	Version   string               `json:"version"`
	CanManage bool                 `json:"can_manage"`
}

func decodeRoutingRules(raw string) (routingRulesView, error) {
	view := routingRulesView{Version: fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))}
	err := json.Unmarshal([]byte(raw), &view.Rules)
	return view, err
}

func routingRulesForEnvironment(tx *store.Tx, x *access, project Record, id string) (routingRulesView, error) {
	env, err := tx.GetEnvironment(project.ID, id)
	if err != nil {
		return routingRulesView{}, err
	}
	if env.State == "archived" || env.State == "deleting" || !x.environmentAllows(tx, project, env.ID, "project.view") {
		return routingRulesView{}, sql.ErrNoRows
	}
	raw, err := tx.EnvironmentRoutingRules(env.ID)
	if err != nil {
		return routingRulesView{}, err
	}
	view, err := decodeRoutingRules(raw)
	view.CanManage = x.can(project, "environments.manage") && x.environmentAllows(tx, project, env.ID, "environments.manage")
	return view, err
}

func (a *Server) environmentRoutingRulesAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	test := len(path) == 3 && path[2] == "test"
	if len(path) != 2 && !test {
		fail(w, 404, "not found")
		return
	}
	put := !test && r.Method == http.MethodPut
	if test && r.Method != http.MethodPost || !test && !put && r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	var update struct {
		Rules   *[]router.RoutingRule `json:"rules"`
		Version *string               `json:"version"`
	}
	var input struct {
		Path   string `json:"path"`
		Method string `json:"method"`
	}
	var compiled *router.RoutingRules
	if put {
		if !x.can(project, "environments.manage") {
			forbidden(w)
			return
		}
		if decode(w, r, &update) != nil || update.Rules == nil {
			fail(w, 400, "rules must be an array")
			return
		}
		var err error
		compiled, err = router.CompileRoutingRules(*update.Rules)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		a.routerRefresh.Lock()
		defer a.routerRefresh.Unlock()
	}
	if test && decode(w, r, &input) != nil {
		fail(w, 400, "invalid routing test")
		return
	}
	id := path[0]
	scope := activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}
	var view routingRulesView
	err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		view, err = routingRulesForEnvironment(tx, x, project, id)
		if err != nil || !put {
			return err
		}
		if !view.CanManage {
			return errEnvironmentDenied
		}
		if update.Version != nil && *update.Version != view.Version {
			return store.ErrConflict
		}
		body, err := json.Marshal(*update.Rules)
		if err != nil {
			return err
		}
		if err := tx.SetEnvironmentRoutingRules(id, string(body)); err != nil {
			return err
		}
		view, err = decodeRoutingRules(string(body))
		if err != nil {
			return err
		}
		view.CanManage = true
		return writeAudit(tx, requestSession(r.Context()), x.uid, "environment.routing_rules.update", id, "system", scope, nil)
	})
	if errors.Is(err, store.ErrConflict) {
		fail(w, 409, "routing rules changed; reload before saving")
		return
	}
	if !environmentWriteResult(w, err, nil) {
		return
	}
	if test {
		compiled, err := router.CompileRoutingRules(view.Rules)
		if err != nil {
			fail(w, 500, "could not load routing rules")
			return
		}
		result, err := router.TestRoutingRules(compiled, input.Path, input.Method)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		reply(w, 200, result)
		return
	}
	if put {
		a.publicRouter().UpdateEnvironmentRoutingRules(id, compiled)
		a.publishActivity(x.uid, scope)
		a.live.publish(liveEvent{changeKey: "routing_rules:" + project.ID + ":" + id})
	}
	reply(w, 200, view)
}
