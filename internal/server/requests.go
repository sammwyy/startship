package server

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/store"
)

// Request inspection is in memory only: the router keeps a bounded, redacted
// ring per environment and this file exposes it with traffic.view access.
type requestRights struct{ manage, replay bool }

type requestsSnapshot struct {
	EnvironmentID string                  `json:"environment_id"`
	Enabled       bool                    `json:"enabled"`
	CaptureBodies bool                    `json:"capture_bodies"`
	Capacity      int                     `json:"capacity"`
	BodyLimit     int                     `json:"body_limit"`
	CanManage     bool                    `json:"can_manage"`
	CanReplay     bool                    `json:"can_replay"`
	Requests      []router.RequestSummary `json:"requests"`
}

type requestDetail struct {
	*router.CapturedRequest
	Curl          string `json:"curl"`
	ReplayBlocker string `json:"replay_blocker,omitempty"`
}

type requestsPatch struct {
	Enabled       *bool `json:"enabled"`
	CaptureBodies *bool `json:"capture_bodies"`
}

func (a *Server) requestRights(x *access, project Record, envID string) (requestRights, error) {
	var rights requestRights
	err := a.store.Tx(func(tx *store.Tx) error {
		if _, err := a.environmentObservabilityScope(tx, project, x, envID, "traffic.view", x.can(project, "traffic.view")); err != nil {
			return err
		}
		rights.manage = x.can(project, "environments.manage") && x.environmentAllows(tx, project, envID, "environments.manage")
		rights.replay = x.can(project, "deploy") && x.environmentAllows(tx, project, envID, "deploy")
		return nil
	})
	return rights, err
}

func (a *Server) requestsSnapshot(project, envID string, rights requestRights) (requestsSnapshot, router.InspectorView) {
	view := a.publicRouter().Inspector().View(project, envID)
	out := requestsSnapshot{
		EnvironmentID: envID, Enabled: view.Enabled, CaptureBodies: view.CaptureBodies,
		Capacity: view.Capacity, BodyLimit: view.BodyLimit, CanManage: rights.manage, CanReplay: rights.replay,
		Requests: make([]router.RequestSummary, 0, len(view.Requests)),
	}
	for _, e := range view.Requests {
		out.Requests = append(out.Requests, e.RequestSummary)
	}
	return out, view
}

// liveRequests returns the message for a requests subscription: a full
// snapshot when settings, rights or the ring generation changed, otherwise
// an append of the entries the subscriber has not seen yet.
func (a *Server) liveRequests(x *access, project Record, s *liveSub, force bool) (string, any) {
	rights, err := a.requestRights(x, project, s.EnvironmentID)
	if err != nil {
		return "", nil
	}
	snapshot, view := a.requestsSnapshot(project.ID, s.EnvironmentID, rights)
	var last uint64
	if n := len(view.Requests); n > 0 {
		last = view.Requests[n-1].Seq
	}
	state := liveRequestState{settings: view.InspectorSettings, generation: view.Generation, rights: rights}
	if force || state != s.requests {
		s.requests, s.requestSeq = state, last
		return "snapshot", snapshot
	}
	var fresh []router.RequestSummary
	for _, e := range view.Requests {
		if e.Seq > s.requestSeq {
			fresh = append(fresh, e.RequestSummary)
		}
	}
	if len(fresh) == 0 {
		return "", nil
	}
	s.requestSeq = last
	return "append", fresh
}

type liveRequestState struct {
	settings   router.InspectorSettings
	generation uint64
	rights     requestRights
}

func (a *Server) environmentRequestsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, path []string) {
	envID := path[0]
	rights, err := a.requestRights(x, project, envID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "environment not found")
		return
	case errors.Is(err, errObservabilityDenied):
		forbidden(w)
		return
	case err != nil:
		fail(w, 500, "request inspector unavailable")
		return
	}
	inspector := a.publicRouter().Inspector()
	scope := activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}
	switch {
	case len(path) == 2 && r.Method == http.MethodGet:
		snapshot, _ := a.requestsSnapshot(project.ID, envID, rights)
		reply(w, 200, snapshot)
	case len(path) == 2 && (r.Method == http.MethodPut || r.Method == http.MethodDelete):
		if !rights.manage {
			forbidden(w)
			return
		}
		if r.Method == http.MethodDelete {
			inspector.Clear(project.ID, envID)
			a.recordAudit(r.Context(), x.uid, "environment.requests.clear", envID, scope, nil)
		} else {
			var patch requestsPatch
			if decode(w, r, &patch) != nil {
				fail(w, 400, "invalid request inspector settings")
				return
			}
			settings := inspector.Settings(project.ID, envID)
			if patch.Enabled != nil {
				settings.Enabled = *patch.Enabled
			}
			if patch.CaptureBodies != nil {
				settings.CaptureBodies = *patch.CaptureBodies
			}
			inspector.Configure(project.ID, envID, settings)
			a.recordAudit(r.Context(), x.uid, "environment.requests.update", envID, scope, settings)
		}
		snapshot, _ := a.requestsSnapshot(project.ID, envID, rights)
		reply(w, 200, snapshot)
	case len(path) == 3 && r.Method == http.MethodGet:
		entry, ok := inspector.Get(project.ID, envID, path[2])
		if !ok {
			fail(w, 404, "request not found; it may have rotated out of the buffer")
			return
		}
		reply(w, 200, requestDetail{CapturedRequest: entry, Curl: router.Curl(entry), ReplayBlocker: router.ReplayBlocker(entry)})
	case len(path) == 4 && path[3] == "replay" && r.Method == http.MethodPost:
		if !rights.replay {
			forbidden(w)
			return
		}
		entry, ok := inspector.Get(project.ID, envID, path[2])
		if !ok {
			fail(w, 404, "request not found; it may have rotated out of the buffer")
			return
		}
		result, err := a.publicRouter().Replay(r.Context(), entry)
		if errors.Is(err, router.ErrNotReplayable) {
			fail(w, 409, router.ReplayBlocker(entry))
			return
		}
		if err != nil {
			fail(w, 500, "replay failed")
			return
		}
		a.recordAudit(r.Context(), x.uid, "environment.requests.replay", envID, scope, map[string]any{"method": entry.Method, "path": entry.Path, "status": result.Status})
		reply(w, 200, result)
	default:
		fail(w, 405, "method not allowed")
	}
}
