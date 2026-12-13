package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	gitOpsDefaultInterval = 300
	gitOpsMinInterval     = 60
	gitOpsMaxInterval     = 86400
	gitOpsWorkers         = 4
	gitOpsSettingPrefix   = "gitops:"
)

type gitOpsConfig struct {
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode"`
	RepositoryURL   string `json:"repository_url"`
	IntegrationID   string `json:"integration_id"`
	RepositoryID    int64  `json:"repository_id"`
	Branch          string `json:"branch"`
	Path            string `json:"path"`
	IntervalSeconds int    `json:"interval_seconds"`
}

func (c *gitOpsConfig) defaults() {
	if c.Mode == "" {
		c.Mode = "detect"
	}
	if c.Branch == "" {
		c.Branch = "main"
	}
	if c.Path == "" {
		c.Path = "startship.yaml"
	}
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = gitOpsDefaultInterval
	}
}

type gitOpsDrift struct {
	Create    int `json:"create"`
	Update    int `json:"update"`
	Delete    int `json:"delete"`
	Conflicts int `json:"conflicts"`
}

type gitOpsStatus struct {
	LastCommit  string      `json:"last_commit,omitempty"`
	LastRun     string      `json:"last_run,omitempty"`
	LastSuccess string      `json:"last_success,omitempty"`
	Result      string      `json:"result,omitempty"`
	Drift       gitOpsDrift `json:"drift"`
	Error       string      `json:"error,omitempty"`
}

type gitOpsState struct {
	Config   gitOpsConfig `json:"config"`
	Status   gitOpsStatus `json:"status"`
	Actor    string       `json:"actor"`
	Revision string       `json:"revision"`
	NextRun  int64        `json:"next_run"`
	Failures int          `json:"failures"`
}

type gitOpsView struct {
	Config gitOpsConfig `json:"config"`
	Status gitOpsStatus `json:"status"`
}

func (s gitOpsState) view() gitOpsView { return gitOpsView{s.Config, s.Status} }

type gitOpsPersistence interface {
	get(string) (gitOpsState, error)
	put(string, gitOpsState) error
	due(int64) ([]string, error)
}

type gitOpsSettings struct{ db *sql.DB }

func (s gitOpsSettings) get(workspace string) (gitOpsState, error) {
	var state gitOpsState
	var data string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key=?", gitOpsSettingPrefix+workspace).Scan(&data)
	if err == nil {
		err = json.Unmarshal([]byte(data), &state)
	} else if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	state.Config.defaults()
	return state, err
}

func (s gitOpsSettings) put(workspace string, state gitOpsState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", gitOpsSettingPrefix+workspace, string(data))
	return err
}

func (s gitOpsSettings) due(now int64) ([]string, error) {
	rows, err := s.db.Query("SELECT r.id,s.value FROM settings s JOIN records r ON s.key=?||r.id AND r.kind='workspaces' WHERE s.key LIKE 'gitops:%'", gitOpsSettingPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	next := map[string]int64{}
	var workspaces []string
	for rows.Next() {
		var workspace, data string
		if err := rows.Scan(&workspace, &data); err != nil {
			return nil, err
		}
		var state gitOpsState
		if json.Unmarshal([]byte(data), &state) == nil && state.Config.Enabled && state.NextRun <= now {
			next[workspace] = state.NextRun
			workspaces = append(workspaces, workspace)
		}
	}
	sort.Slice(workspaces, func(i, j int) bool { return next[workspaces[i]] < next[workspaces[j]] })
	return workspaces, rows.Err()
}

type gitOpsRuntime struct {
	mu      sync.Mutex
	running map[string]bool
}

func (a *Server) gitOpsStore() gitOpsPersistence { return gitOpsSettings{a.store.DB} }

func (a *Server) gitOpsState(workspace string) (gitOpsState, error) {
	return a.gitOpsStore().get(workspace)
}

func (a *Server) publishGitOps(workspace string) {
	a.live.publish(liveEvent{changeKey: "gitops:" + workspace})
}

func (a *Server) watchGitOps(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	for ctx.Err() == nil {
		a.dispatchGitOps(ctx, &workers, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *Server) dispatchGitOps(ctx context.Context, workers *sync.WaitGroup, now time.Time) {
	workspaces, err := a.gitOpsStore().due(now.Unix())
	if err != nil {
		return
	}
	a.gitops.mu.Lock()
	defer a.gitops.mu.Unlock()
	if a.gitops.running == nil {
		a.gitops.running = map[string]bool{}
	}
	for _, workspace := range workspaces {
		if len(a.gitops.running) >= gitOpsWorkers || ctx.Err() != nil {
			return
		}
		if a.gitops.running[workspace] {
			continue
		}
		state, err := a.gitOpsState(workspace)
		if err != nil || !state.Config.Enabled || state.NextRun > now.Unix() {
			continue
		}
		a.gitops.running[workspace] = true
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() {
				a.gitops.mu.Lock()
				delete(a.gitops.running, workspace)
				a.gitops.mu.Unlock()
			}()
			a.runGitOps(ctx, workspace, state, now)
		}()
	}
}

func (a *Server) runGitOps(ctx context.Context, workspace string, state gitOpsState, started time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	config := state.Config
	ws, err := a.store.Get(workspace)
	if err != nil || ws.Kind != "workspaces" {
		return
	}
	x := a.access(state.Actor)
	var commit string
	var manifest stackBlueprint
	var problem string
	if !gitOpsAuthorized(x, ws, config) {
		problem = "The configuring user no longer has access to this workspace or repository."
	} else {
		commit, manifest, problem = a.fetchGitOpsBlueprint(ctx, ws, config)
	}
	a.gitops.mu.Lock()
	defer a.gitops.mu.Unlock()
	current, err := a.gitOpsState(workspace)
	if err != nil || current.Revision != state.Revision || !current.Config.Enabled {
		return
	}
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return
	}
	status := gitOpsStatus{LastCommit: state.Status.LastCommit, LastRun: started.UTC().Format(time.RFC3339), LastSuccess: state.Status.LastSuccess}
	if commit != "" {
		status.LastCommit = commit
	}
	if problem == "" {
		x = a.access(state.Actor)
		if !gitOpsAuthorized(x, ws, config) {
			problem = "The configuring user no longer has access to this workspace or repository."
		} else {
			preview, err := a.reconcileBlueprint(ctx, ws, x, x.at(ws.ID, ""), manifest, blueprintRequest{Mode: "sync"}, config.Mode == "apply", true)
			for _, c := range preview.Changes {
				switch c.Action {
				case "create":
					status.Drift.Create++
				case "update":
					status.Drift.Update++
				case "delete":
					status.Drift.Delete++
				case "conflict":
					status.Drift.Conflicts++
				}
			}
			switch {
			case errors.Is(err, errBlueprintForbidden):
				problem = "The configuring user no longer has the permissions required by the manifest."
			case errors.Is(err, errInvalidBlueprint):
				problem = "The blueprint contains invalid resource configuration."
			case errors.Is(err, errBlueprintNotReady) || err == nil && !preview.CanApply:
				status.Result = "blocked"
				problem = "The blueprint has conflicts or requires secret values that cannot be reused."
			case err != nil:
				problem = "Could not reconcile the blueprint."
			case !blueprintHasChanges(preview):
				status.Result = "in_sync"
			case config.Mode == "apply":
				status.Result = "applied"
			default:
				status.Result = "drift"
			}
		}
	}
	now := time.Now()
	wait := time.Duration(config.IntervalSeconds) * time.Second
	if problem == "" {
		status.LastSuccess = now.UTC().Format(time.RFC3339)
		state.Failures = 0
	} else {
		if status.Result == "" {
			status.Result = "error"
		}
		status.Error = problem
		state.Failures = min(state.Failures+1, 6)
		wait = min(wait*(1<<state.Failures), max(wait, time.Hour))
	}
	state.Status, state.NextRun = status, now.Add(wait).Unix()
	if a.gitOpsStore().put(workspace, state) == nil {
		a.publishGitOps(workspace)
	}
}

func gitOpsAuthorized(x *access, workspace Record, config gitOpsConfig) bool {
	perms := x.at(workspace.ID, "")
	return x.uid != "" && perms["workspace.manage"] && (config.IntegrationID == "" || perms["integrations.view"])
}

func validGitOpsPath(p string) bool {
	return p != "." && p != ".." && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\:\x00\r\n\t") &&
		!path.IsAbs(p) && path.Clean(p) == p && len(p) <= 255
}
