package server

import (
	"encoding/json"
	"io"
	"net/http"
)

func (a *Server) gitOpsAPI(w http.ResponseWriter, r *http.Request, p []string, x *access) bool {
	if len(p) < 4 || p[1] != "workspaces" || p[3] != "gitops" {
		return false
	}
	ws, err := a.store.Get(p[2])
	if err != nil || ws.Kind != "workspaces" || !x.visible(ws) {
		fail(w, 404, "workspace not found")
		return true
	}
	if !x.at(ws.ID, "")["workspace.manage"] {
		forbidden(w)
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case len(p) == 4 && r.Method == http.MethodGet:
		state, err := a.gitOpsState(ws.ID)
		if err != nil {
			fail(w, 500, "GitOps status unavailable")
		} else {
			reply(w, 200, state.view())
		}
	case len(p) == 4 && (r.Method == http.MethodPut || r.Method == http.MethodPatch):
		a.saveGitOpsAPI(w, r, ws, x)
	case len(p) == 5 && p[4] == "sync" && r.Method == http.MethodPost:
		a.gitops.mu.Lock()
		defer a.gitops.mu.Unlock()
		state, err := a.gitOpsState(ws.ID)
		switch {
		case err != nil:
			fail(w, 500, "GitOps status unavailable")
		case !state.Config.Enabled:
			fail(w, 409, "enable GitOps before requesting a sync")
		case a.gitops.running[ws.ID]:
			fail(w, 409, "GitOps is already reconciling this workspace")
		default:
			state.NextRun = 0
			if err := a.gitOpsStore().put(ws.ID, state); err != nil {
				fail(w, 500, "could not schedule a GitOps sync")
				break
			}
			reply(w, 202, state.view())
		}
	default:
		fail(w, 405, "method not allowed")
	}
	return true
}

func (a *Server) saveGitOpsAPI(w http.ResponseWriter, r *http.Request, ws Record, x *access) {
	var config gitOpsConfig
	patch := struct {
		Enabled *bool `json:"enabled"`
	}{}
	var body any = &config
	if r.Method == http.MethodPatch {
		body = &patch
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(body) != nil || decoder.Decode(new(any)) != io.EOF || r.Method == http.MethodPatch && patch.Enabled == nil {
		fail(w, 400, "invalid GitOps configuration")
		return
	}
	a.gitops.mu.Lock()
	defer a.gitops.mu.Unlock()
	old, err := a.gitOpsState(ws.ID)
	if err != nil {
		fail(w, 500, "GitOps status unavailable")
		return
	}
	if patch.Enabled != nil {
		config = old.Config
		config.Enabled = *patch.Enabled
	}
	config.defaults()
	actor := x.uid
	if patch.Enabled != nil && !config.Enabled {
		actor = old.Actor
	} else {
		if x.token != nil || !gitOpsAuthorized(x, ws, config) {
			forbidden(w)
			return
		}
		if err := a.validateGitOpsConfig(r.Context(), ws.ID, config); err != nil {
			fail(w, 400, err.Error())
			return
		}
	}
	state := gitOpsState{Config: config, Actor: actor, Revision: randomID()}
	previousConfig := old.Config
	previousConfig.Enabled = config.Enabled
	if config == previousConfig {
		state.Status = old.Status
	}
	if err := a.gitOpsStore().put(ws.ID, state); err != nil {
		fail(w, 500, "could not save GitOps configuration")
		return
	}
	a.audit(r.Context(), x.uid, "gitops.configure", "GitOps", scopeWorkspace, ws.ID, nil)
	a.publishGitOps(ws.ID)
	reply(w, 200, state.view())
}
