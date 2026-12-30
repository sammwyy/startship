package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/sammwyy/startship/internal/compose"
	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/metrics"
	"github.com/sammwyy/startship/internal/server/environments"
	"github.com/sammwyy/startship/internal/store"
	"github.com/sammwyy/startship/internal/version"
)

type liveEvent struct {
	changeKey         string
	firewallWorkspace string
	firewallConfig    bool
	record            Record
	deleted           bool
	id, text          string
	subscription      *liveSub
	active            string
	end               int
	reset             bool
}
type liveHub struct {
	mu      sync.Mutex
	logMu   sync.Mutex
	clients map[*liveClient]bool
}
type liveClient struct {
	events  chan liveEvent
	pending map[string]liveEvent
	cancel  context.CancelFunc
}

func (a *Server) initLive() {
	a.live = &liveHub{clients: make(map[*liveClient]bool)}
	a.telemetry.root = config.Env("STARTSHIP_HOST_ROOT", "/")
	a.store.OnChange = func(r Record, deleted bool) { a.live.publish(liveEvent{record: r, deleted: deleted}) }
}
func (h *liveHub) publish(e liveEvent) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if e.changeKey != "" {
			c.pending[e.changeKey] = e
			continue
		}
		if e.firewallWorkspace != "" {
			key := "firewall:" + e.firewallWorkspace
			merged := e
			merged.firewallConfig = merged.firewallConfig || c.pending[key].firewallConfig
			c.pending[key] = merged
			continue
		}
		if e.record.ID != "" {
			c.pending[e.record.ID] = e
			continue
		}
		select {
		case c.events <- e:
		default:
			c.cancel()
		}
	}
}

type liveSub struct {
	Type          string `json:"type"`
	ID            string `json:"id"`
	Topic         string `json:"topic"`
	ProjectID     string `json:"project_id"`
	WorkspaceID   string `json:"workspace_id"`
	ReleaseID     string `json:"release_id"`
	EnvironmentID string `json:"environment_id"`
	ContainerID   string `json:"container_id"`
	RunID         string `json:"run_id"`
	DeploymentID  string `json:"deployment_id"`
	ServiceID     string `json:"service_id"`
	NodeID        string `json:"node_id"`
	Window        int    `json:"window"`
	last          map[string]json.RawMessage
	kinds         map[string]string
	update        string
	active        string
	cancel        context.CancelFunc
	next          time.Time
	logEnd        int
	firewallDirty bool
	identity      sessionIdentity
	requests      liveRequestState
	requestSeq    uint64
	request       *http.Request
}

func (s *liveSub) relevant(r Record) bool {
	switch s.Topic {
	case "build_bots":
		return r.Kind == buildBotProjectKind && r.WorkspaceID == s.WorkspaceID
	case "build_bot":
		return r.Kind == buildBotProjectKind && r.ID == s.ProjectID || r.Kind == buildBotRunKind && r.ProjectID == s.ProjectID
	case "build_bot_log":
		return r.Kind == buildBotRunKind && r.ID == s.RunID || r.Kind == buildBotProjectKind && r.ID == s.ProjectID
	case "uptime", "cron", "cron_run_log", "project_source":
		return r.ID == s.ProjectID
	case "status_page", "notifications":
		return r.ID == s.WorkspaceID
	case "domain_grants":
		return r.Kind == "projects" && r.WorkspaceID == s.WorkspaceID
	case "firewall":
		return r.ID == s.WorkspaceID
	case "project":
		return r.ID == s.ProjectID || r.ProjectID == s.ProjectID
	case "canary":
		return r.Kind == "releases" && r.ProjectID == s.ProjectID
	case "oom":
		return r.ID == s.ProjectID
	case "workspace":
		return r.ID == s.WorkspaceID || r.Kind == "projects" && r.WorkspaceID == s.WorkspaceID
	case "workspaces":
		return r.Kind == "workspaces"
	case "certificates":
		return r.Kind == "certificates" && r.WorkspaceID == s.WorkspaceID
	case "services", "volumes", "backup_runs", "restore_runs", "recipe_apps", "connections", "networks":
		return r.Kind == s.Topic && r.WorkspaceID == s.WorkspaceID
	case "release_log":
		return r.ID == s.ReleaseID
	case "container_log":
		return r.ID == s.ContainerID
	}
	return false
}

func (s *liveSub) message(t string) map[string]any {
	return map[string]any{"type": t, "id": s.ID, "topic": s.Topic}
}
func liveKind(r Record) string {
	switch r.Kind {
	case "apps":
		return "container"
	case "deployments", "releases":
		return "release"
	case "projects":
		return "project"
	case "previews":
		return "preview"
	case "routes":
		return "route"
	}
	return ""
}
func (a *Server) liveAccess(uid string, s *liveSub) (*access, Record, string) {
	x := a.access(uid)
	if s.identity.token != nil {
		if s.Topic != "log_tail" {
			return x, Record{}, "forbidden"
		}
		x = a.accessFor(s.identity)
	}
	id, kind, perm := "", "", ""
	switch s.Topic {
	case "build_bots", "build_bot", "build_bot_log":
		id, kind = s.WorkspaceID, "workspaces"
		if !x.at(id, "")["project.view"] {
			return x, Record{}, "forbidden"
		}
	case "metrics":
		_, r, why := a.liveMetricScope(x, s)
		return x, r, why
	case "log_tail", "requests":
		p, err := a.store.Get(s.ProjectID)
		if err != nil || p.Kind != "projects" || !x.visible(p) {
			return x, p, "not found"
		}
		permission := "logs.view"
		if s.Topic == "requests" {
			permission = "traffic.view"
		}
		_, r, why := a.liveEnvironmentScope(x, s, p, permission)
		return x, r, why
	case "project", "project_source", "environments", "routing_rules", "canary", "oom", "deployment_hooks", "hook_log", "traffic", "project_activity", "uptime", "cron", "cron_run_log":
		id, kind = s.ProjectID, "projects"
		if s.Topic == "routing_rules" {
			perm = "project.view"
		}
		if s.Topic == "hook_log" {
			perm = "logs.view"
		}
		if s.Topic == "cron_run_log" {
			if s.RunID == "" {
				return x, Record{}, "invalid subscription"
			}
			perm = "logs.view"
		}
		if s.Topic == "project_activity" {
			perm = "activity.view"
		}
		if s.Topic == "traffic" {
			perm = "traffic.view"
			if s.Window == 0 {
				s.Window = 300
			}
			if s.Window != 300 && s.Window != 900 && s.Window != 3600 {
				return x, Record{}, "invalid subscription"
			}
		}
	case "workspace", "domain_grants", "certificates", "services", "volumes", "firewall", "backup_runs", "restore_runs", "workspace_activity", "status_page", "notifications", "recipe_apps", "connections", "networks", "integrations", "placements", "gitops":
		id, kind = s.WorkspaceID, "workspaces"
		if s.Topic == "integrations" && !x.at(s.WorkspaceID, "")["integrations.view"] {
			return x, Record{}, "forbidden"
		}
		if s.Topic == "status_page" || s.Topic == "notifications" || s.Topic == "gitops" {
			perm = "workspace.manage"
		}
		if s.Topic == "workspace_activity" {
			perm = "activity.view"
		}
		if s.Topic == "firewall" {
			perm = "firewall.view"
		}
		if s.Topic == "backup_runs" || s.Topic == "restore_runs" {
			perm = "backups.view"
		}
		if s.Topic == "certificates" {
			perm = "workspace.domains"
		}
	case "release_log":
		id, perm = s.ReleaseID, "logs.view"
	case "container_log":
		id, kind, perm = s.ContainerID, "apps", "logs.view"
	case "audit_activity":
		if !x.platform("audit.view") {
			return x, Record{}, "forbidden"
		}
		return x, Record{}, ""
	case "nodes":
		if !x.platform("nodes.view") {
			return x, Record{}, "forbidden"
		}
		return x, Record{}, ""
	case "system_migrations", "system_telemetry":
		if !x.admin {
			return x, Record{}, "forbidden"
		}
		return x, Record{}, ""
	case "system_dashboard", "system_policies", "system_router", "system_update", "account_activity", "account_sessions", "account_tokens", "account_preferences", "workspaces", "recipes_catalog", "services_catalog":
		return x, Record{}, ""
	default:
		return x, Record{}, "invalid subscription"
	}
	if id == "" {
		return x, Record{}, "invalid subscription"
	}
	r, err := a.store.Get(id)
	if err != nil || kind != "" && r.Kind != kind || s.Topic == "release_log" && r.Kind != "releases" && r.Kind != "deployments" {
		return x, r, "not found"
	}
	if !x.visible(r) || perm != "" && !x.can(r, perm) {
		return x, r, "forbidden"
	}
	if s.Topic == "build_bot" || s.Topic == "build_bot_log" {
		project, err := a.getBuildBot(r.ID, s.ProjectID)
		if err != nil {
			return x, r, "not found"
		}
		if s.Topic == "build_bot" {
			return x, project, ""
		}
		run, err := a.store.Get(s.RunID)
		if err != nil || run.Kind != buildBotRunKind || run.Parent != project.ID {
			return x, r, "not found"
		}
		return x, run, ""
	}
	if s.Topic == "deployment_hooks" || s.Topic == "hook_log" {
		err := a.store.Tx(func(tx *store.Tx) error {
			env, err := tx.GetEnvironment(r.ID, s.EnvironmentID)
			if err != nil {
				return err
			}
			if !x.environmentAllows(tx, r, env.ID, "project.view") ||
				s.Topic == "hook_log" && !x.environmentAllows(tx, r, env.ID, "logs.view") {
				return errEnvironmentDenied
			}
			if _, err := tx.GetDeployment(env.ID, s.ReleaseID); err != nil {
				return err
			}
			if s.Topic == "hook_log" {
				_, err := tx.HookRun(s.ReleaseID, s.RunID)
				return err
			}
			return nil
		})
		if err != nil {
			if err == errEnvironmentDenied {
				return x, r, "forbidden"
			}
			return x, r, "not found"
		}
	}
	if s.Topic == "traffic" && !x.productionAllows(r, "traffic.view") ||
		(s.Topic == "uptime" || s.Topic == "cron") && !x.productionAllows(r, "project.view") ||
		s.Topic == "cron_run_log" && !x.productionAllows(r, "logs.view") {
		return x, r, "forbidden"
	}
	return x, r, ""
}
func (a *Server) liveData(ctx context.Context, uid string, s *liveSub) (any, map[string]apiRecord, Record, string) {
	x, r, why := a.liveAccess(uid, s)
	if why != "" {
		return nil, nil, r, why
	}
	if s.Topic == "system_update" {
		return a.updater().info(ctx, false), nil, r, ""
	}
	if s.Topic == "requests" {
		_, data := a.liveRequests(x, r, s, true)
		if data == nil {
			return nil, nil, r, "forbidden"
		}
		return data, nil, r, ""
	}
	if s.Topic == "oom" {
		data, err := a.oomView(x, r)
		if err != nil {
			return nil, nil, r, "OOM events unavailable"
		}
		return data, nil, r, ""
	}
	if s.Topic == "canary" {
		data, err := a.canaryView(x, r, s.EnvironmentID)
		if err != nil {
			return nil, nil, r, "canary status unavailable"
		}
		return data, nil, r, ""
	}
	records := map[string]apiRecord{}
	convert := func(v Record) apiRecord {
		v.Log = ""
		out := x.publicRecord(v)
		if v.Kind == "apps" {
			out = a.containerRecord(v)
		}
		records[v.ID] = out
		return out
	}
	switch s.Topic {
	case "build_bots":
		items, err := a.store.BuildBotRecords(buildBotProjectKind, r.ID)
		if err != nil {
			return nil, nil, r, "Build Bot projects unavailable"
		}
		for i, item := range items {
			items[i] = buildBotProjectView(item, false)
		}
		return items, nil, r, ""
	case "build_bot":
		runs, err := a.buildBotRuns(r)
		if err != nil {
			return nil, nil, r, "Build Bot runs unavailable"
		}
		versions, err := a.buildBotVersions(r)
		if err != nil {
			return nil, nil, r, "Build Bot artifacts unavailable"
		}
		return map[string]any{"project": buildBotProjectView(r, x.at(r.WorkspaceID, "")["workspace.manage"]), "runs": runs, "versions": versions}, nil, r, ""
	case "build_bot_log":
		return r, nil, r, ""
	case "log_tail":
		var entries []store.TailEntry
		err := a.store.Tx(func(tx *store.Tx) error {
			env, err := a.environmentObservabilityScope(tx, r, x, s.EnvironmentID, "logs.view", true)
			if err != nil {
				return err
			}
			entries, err = tx.LogTail(env.Workspace, env.ID, s.DeploymentID, time.Now())
			return err
		})
		if err != nil {
			return nil, nil, r, "retained logs unavailable"
		}
		return entries, nil, r, ""
	case "metrics":
		scope, _, why := a.liveMetricScope(x, s)
		if why != "" {
			return nil, nil, r, why
		}
		now := time.Now().Unix()
		step := metrics.Minute
		q := store.MetricRange{From: metrics.Align(now, step) - 9*int64(step), To: metrics.Align(now, step) + int64(step), Step: step}
		var h metricHistory
		err := a.store.Tx(func(tx *store.Tx) error {
			var err error
			if scope.Kind == "environment" {
				scope, err = a.environmentObservabilityScope(tx, r, x, scope.ID, "traffic.view", true)
			} else {
				scope, err = tx.ResolveMetricScope(scope)
			}
			if err != nil {
				return err
			}
			h, err = a.metricHistory(tx, scope, q, now, scope.Kind == "node" && x.platform("system.observability.manage"))
			return err
		})
		if err != nil {
			return nil, nil, r, "metrics unavailable"
		}
		return h, nil, r, ""
	case "deployment_hooks", "hook_log":
		var data any
		err := a.store.Tx(func(tx *store.Tx) error {
			if s.Topic == "hook_log" {
				log, err := tx.HookLogs(s.ReleaseID, s.RunID)
				data = map[string]string{"log": log}
				return err
			}
			runs, err := hookReadRuns(tx, s.ReleaseID)
			data = runs
			return err
		})
		if err != nil {
			return nil, nil, r, "hook data unavailable"
		}
		return data, nil, r, ""
	case "routing_rules":
		var view routingRulesView
		err := a.store.Tx(func(tx *store.Tx) error {
			var err error
			view, err = routingRulesForEnvironment(tx, x, r, s.EnvironmentID)
			return err
		})
		if err != nil {
			return nil, nil, r, "routing rules unavailable"
		}
		return view, nil, r, ""
	case "environments":
		views := []environmentRead{}
		traffic := x.can(r, "traffic.view")
		manage := x.can(r, "environments.manage")
		err := a.store.Tx(func(tx *store.Tx) error {
			envs, err := tx.EnvironmentsForProject(r.ID)
			if err != nil {
				return err
			}
			for _, env := range envs {
				if x.environmentAllows(tx, r, env.ID, "project.view") {
					views = append(views, environments.Read(env, traffic && x.environmentAllows(tx, r, env.ID, "traffic.view"), manage && x.environmentAllows(tx, r, env.ID, "environments.manage")))
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, r, "environments unavailable"
		}
		return views, nil, r, ""
	case "domain_grants":
		data, err := a.workspaceDomains(r, x, true)
		if err != nil {
			return nil, nil, r, "workspace domains unavailable"
		}
		return data, nil, r, ""
	case "system_telemetry":
		return a.telemetry.snapshot(), nil, r, ""
	case "nodes":
		data, err := a.nodePage("")
		if err != nil {
			return nil, nil, r, "node inventory unavailable"
		}
		return data, nil, r, ""
	case "placements":
		options, err := a.placementOptions(r.ID)
		if err != nil {
			return nil, nil, r, "placement options unavailable"
		}
		return options, nil, r, ""
	case "recipes_catalog", "services_catalog":
		a.ensureCatalog(s.Topic)
		entries, meta := a.catalogData(s.Topic)
		return map[string]any{"entries": entries, "metadata": meta}, nil, r, ""
	case "integrations":
		data, err := a.integrationsLive(x, r)
		if err != nil {
			return nil, nil, r, "integrations unavailable"
		}
		return data, nil, r, ""
	case "gitops":
		data, err := a.gitOpsState(r.ID)
		if err != nil {
			return nil, nil, r, "GitOps status unavailable"
		}
		return data.view(), nil, r, ""
	case "system_dashboard":
		return a.dashboardConfig(), nil, r, ""
	case "system_policies":
		return a.platformPolicies(), nil, r, ""
	case "system_router":
		return a.routerConfig(), nil, r, ""
	case "system_migrations":
		return map[string]any{"jobs": a.listMigrationJobs()}, nil, r, ""
	case "workspaces":
		out := []apiRecord{}
		for _, v := range a.store.List("workspaces", "") {
			if x.visible(v) {
				out = append(out, x.publicRecord(v))
			}
		}
		return out, nil, r, ""
	case "account_preferences":
		data, err := a.userPreferences(uid)
		if err != nil {
			return nil, nil, r, "preferences unavailable"
		}
		return data, nil, r, ""
	case "account_sessions", "account_activity", "account_tokens", "workspace_activity", "project_activity", "audit_activity":
		data, err := a.activityLive(uid, s)
		if err != nil {
			return nil, nil, r, "activity unavailable"
		}
		return data, nil, r, ""
	case "firewall":
		policy, lists, err := a.firewallConfig(r.ID)
		if err != nil {
			return nil, nil, r, "firewall storage unavailable"
		}
		events, stats := a.firewallData(r.ID, time.Now())
		if len(events) > 100 {
			events = events[:100]
		}
		return map[string]any{"policy": policy, "lists": lists, "events": events, "stats": stats, "can_manage": x.can(r, "firewall.manage")}, nil, r, ""
	case "services":
		return map[string]any{"services": a.publicServices(s.WorkspaceID, x)}, nil, r, ""
	case "connections":
		return map[string]any{"connections": a.connectionViews(s.WorkspaceID, x)}, nil, r, ""
	case "networks":
		return map[string]any{"networks": a.networks(s.WorkspaceID)}, nil, r, ""
	case "recipe_apps":
		return a.recipeApps(s.WorkspaceID, x.at(s.WorkspaceID, "")["apps.manage"]), nil, r, ""
	case "volumes":
		a.refreshVolumeSizes(s.WorkspaceID)
		return map[string]any{"volumes": listResources[Volume](a, "volumes", s.WorkspaceID)}, nil, r, ""
	case "backup_runs":
		data, err := a.backupsLive(s.WorkspaceID)
		if err != nil {
			return nil, nil, r, "backups unavailable"
		}
		return data, nil, r, ""
	case "restore_runs":
		list, err := a.restoreRuns(s.WorkspaceID, 50)
		if err != nil {
			return nil, nil, r, "restores unavailable"
		}
		return map[string]any{"restores": list}, nil, r, ""
	case "certificates":
		return map[string]any{"certificates": a.certificates(s.WorkspaceID)}, nil, r, ""
	case "project_source":
		return a.projectSourceView(s.request, x, r), nil, r, ""
	case "uptime":
		data, err := a.summarizeUptime(r, time.Now(), 30, true)
		if err != nil {
			return nil, nil, r, "uptime unavailable"
		}
		return data, nil, r, ""
	case "cron":
		data, err := a.cronSnapshot(r, x)
		if err != nil {
			return nil, nil, r, "cron unavailable"
		}
		return data, nil, r, ""
	case "cron_run_log":
		run, err := a.getCronRun(r.ID, s.RunID, true)
		if err != nil {
			return nil, nil, r, "not found"
		}
		return run, nil, r, ""
	case "status_page":
		data, err := a.statusConfig(r.ID)
		if err != nil {
			return nil, nil, r, "status page unavailable"
		}
		return data, nil, r, ""
	case "notifications":
		data, err := a.notificationsData(r.ID)
		if err != nil {
			return nil, nil, r, "notifications unavailable"
		}
		return data, nil, r, ""
	case "traffic":
		return a.trafficData(r, s.Window), nil, r, ""
	case "container_log":
		if s.last != nil && s.active == r.Active {
			return nil, nil, r, ""
		}
		text, e := a.containerLogText(ctx, r)
		if e != nil {
			return nil, nil, r, "not found"
		}
		return map[string]string{"log": text}, nil, r, ""
	case "release_log":
		full := x.publicRecord(r)
		if r.Status == "running" || r.Status == "superseded" {
			if r.Kind == "releases" && r.PreviewID == "" {
				full.Redeployable = a.projectReleaseAvailable(r) == nil
			} else if r.Kind != "releases" && r.PreviewID == "" {
				full.Redeployable = releaseAvailable(r) == nil
			}
		}
		convert(r)
		upsert := full
		upsert.Log = ""
		records[r.ID] = upsert
		return full, records, r, ""
	case "workspace":
		projects := []apiRecord{}
		for _, v := range a.store.List("projects", "") {
			if v.WorkspaceID == s.WorkspaceID && x.visible(v) {
				projects = append(projects, convert(v))
			}
		}
		return map[string]any{"projects": projects}, records, r, ""
	default:
		data := map[string]any{"project": convert(r)}
		for _, k := range []string{"apps", "releases", "routes", "previews"} {
			out := []apiRecord{}
			for _, v := range a.store.List(k, "") {
				if v.ProjectID == s.ProjectID && x.visible(v) {
					out = append(out, convert(v))
				}
			}
			key := k
			if k == "apps" {
				key = "containers"
			}
			data[key] = out
		}
		return data, records, r, ""
	}
}
func (a *Server) liveHandler(w http.ResponseWriter, r *http.Request, uid string) {
	origin := r.Header.Get("Origin")
	if origin != "" && origin != "http://"+r.Host && origin != "https://"+r.Host {
		fail(w, 403, "forbidden")
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	if uid == "" {
		// Browsers can see a WebSocket close code but not a handshake's HTTP 401.
		conn.Close(websocket.StatusCode(4401), "reauthentication required")
		return
	}
	conn.SetReadLimit(8192)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &liveClient{events: make(chan liveEvent, 1024), pending: map[string]liveEvent{}, cancel: cancel}
	a.live.mu.Lock()
	a.live.clients[c] = true
	a.live.mu.Unlock()
	defer func() { a.live.mu.Lock(); delete(a.live.clients, c); a.live.mu.Unlock() }()
	send := func(v any) bool {
		b, e := json.Marshal(v)
		if e != nil {
			return false
		}
		writeCtx, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		return conn.Write(writeCtx, websocket.MessageText, b) == nil
	}
	if !send(map[string]any{"type": "ready", "user_id": uid, "version": version.Version, "commit": version.Commit, "unavailable_engines": unavailableEngines(), "compose": compose.Probe(ctx)}) {
		return
	}
	input := make(chan liveSub, 16)
	go func() {
		defer cancel()
		for {
			_, b, e := conn.Read(ctx)
			if e != nil {
				return
			}
			var s liveSub
			if json.Unmarshal(b, &s) != nil {
				s.Type = "invalid"
			}
			select {
			case input <- s:
			case <-ctx.Done():
				return
			}
		}
	}()
	subs := map[string]*liveSub{}
	defer func() {
		for _, s := range subs {
			if s.cancel != nil {
				s.cancel()
			}
		}
	}()
	drop := func(s *liveSub, why string) {
		m := s.message("error")
		m["error"] = why
		send(m)
		if s.cancel != nil {
			s.cancel()
		}
		delete(subs, s.ID)
	}
	remember := func(s *liveSub, records map[string]apiRecord) {
		s.last = map[string]json.RawMessage{}
		s.kinds = map[string]string{}
		for id, v := range records {
			s.last[id], _ = json.Marshal(v)
			s.kinds[id] = liveKind(v.Record)
		}
	}
	startStream := func(s *liveSub, r Record) {
		if s.cancel != nil {
			s.cancel()
		}
		streamCtx, stop := context.WithCancel(ctx)
		s.cancel = stop
		s.active = r.Active
		d, e := a.store.Get(r.Active)
		if e != nil || d.Container == "" || d.StaticDir != "" {
			return
		}
		if a.protectedRuntimeLogs(d) {
			return
		}
		go func() {
			cmd := exec.CommandContext(streamCtx, "docker", "logs", "--tail", "0", "-f", d.Container)
			cmd.Stdout = liveLogOutput{func(b []byte) {
				select {
				case c.events <- liveEvent{subscription: s, active: r.Active, text: string(b)}:
				case <-streamCtx.Done():
				default:
					cancel()
				}
			}}
			cmd.Stderr = cmd.Stdout
			_ = cmd.Run()
		}()
	}
	flush := time.NewTicker(150 * time.Millisecond)
	defer flush.Stop()
	interval := a.liveSessionInterval
	if interval == 0 {
		interval = 30 * time.Second
	}
	session := time.NewTicker(interval)
	defer session.Stop()
	identity := requestSession(r.Context())
	var expires <-chan time.Time
	if !identity.local {
		timer := time.NewTimer(time.Until(time.Unix(identity.expires, 0)))
		defer timer.Stop()
		expires = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-expires:
			conn.Close(websocket.StatusCode(4408), "access token expired")
			return
		case <-session.C:
			if a.user(r) != uid {
				conn.Close(websocket.StatusCode(a.liveSessionClose(identity)), "reauthentication required")
				return
			}
			for _, s := range subs {
				if _, _, why := a.liveAccess(uid, s); why != "" {
					drop(s, why)
				}
			}
			go func() {
				pingCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				defer stop()
				if conn.Ping(pingCtx) != nil {
					cancel()
				}
			}()
		case req := <-input:
			if a.user(r) != uid {
				conn.Close(websocket.StatusCode(a.liveSessionClose(identity)), "reauthentication required")
				return
			}
			req.identity = identity
			req.request = r
			a.touchSession(identity)
			if old := subs[req.ID]; old != nil {
				if old.cancel != nil {
					old.cancel()
				}
				delete(subs, req.ID)
			}
			if req.Type == "unsubscribe" {
				continue
			}
			if req.Type != "subscribe" || req.ID == "" || len(subs) >= 64 {
				drop(&req, "invalid subscription")
				continue
			}
			data, records, record, why := a.liveData(ctx, uid, &req)
			if why != "" {
				drop(&req, why)
				continue
			}
			s := &req
			s.logEnd = record.LogStart + len(record.Log)
			if run, ok := data.(CronRun); ok {
				s.logEnd = len(run.Log)
			}
			subs[s.ID] = s
			if s.Topic == "system_telemetry" {
				s.cancel = a.subscribeTelemetry()
			}
			remember(s, records)
			m := s.message("snapshot")
			m["data"] = data
			if !send(m) {
				return
			}
			delay := 5 * time.Second
			if s.Topic == "firewall" {
				delay = time.Second
			}
			if s.Topic == "system_update" {
				delay = 2 * time.Second
			}
			s.next = time.Now().Add(delay)
			b, _ := json.Marshal(data)
			s.update = string(b)
			if s.Topic == "container_log" {
				startStream(s, record)
			}
		case event := <-c.events:
			if event.id == "system_update" {
				for _, s := range subs {
					if s.Topic == "system_update" {
						s.next = time.Time{}
					}
				}
				continue
			}
			for _, s := range subs {
				isReleaseLog := s.Topic == "release_log" && s.ReleaseID == event.id
				isCronLog := s.Topic == "cron_run_log" && "cron_run:"+s.RunID == event.id
				if isReleaseLog || isCronLog || (s.Topic == "container_log" && s == event.subscription && s.active == event.active) {
					if a.user(r) != uid {
						conn.Close(websocket.StatusCode(a.liveSessionClose(identity)), "reauthentication required")
						return
					}
					if _, _, why := a.liveAccess(uid, s); why != "" {
						drop(s, why)
						continue
					}
					if (isReleaseLog || isCronLog) && event.end <= s.logEnd {
						continue
					}
					text := event.text
					if isReleaseLog || isCronLog {
						if overlap := s.logEnd - (event.end - len(text)); !event.reset && overlap > 0 {
							text = text[overlap:]
						}
						s.logEnd = event.end
					}
					m := s.message("log")
					m["data"], m["reset"] = text, event.reset
					if !send(m) {
						return
					}
				}
			}
		case now := <-flush.C:
			a.live.mu.Lock()
			pending := c.pending
			c.pending = map[string]liveEvent{}
			a.live.mu.Unlock()
			if len(pending) != 0 && a.user(r) != uid {
				conn.Close(websocket.StatusCode(a.liveSessionClose(identity)), "reauthentication required")
				return
			}
			for _, event := range pending {
				if event.deleted {
					for _, s := range subs {
						if s.Topic == "project" && s.ProjectID == event.record.ID {
							m := s.message("delete")
							m["kind"], m["record_id"] = "project", event.record.ID
							if !send(m) {
								return
							}
							delete(subs, s.ID)
						}
					}
				}
			}
			for _, s := range subs {
				if s.Topic == "requests" {
					_, changed := pending["requests:"+s.ProjectID+":"+s.EnvironmentID]
					_, policyChanged := pending["environments:"+s.ProjectID]
					_, rolesChanged := pending["workspaces"]
					_, projectChanged := pending[s.ProjectID]
					if !changed && !policyChanged && !rolesChanged && !projectChanged {
						continue
					}
					x, project, why := a.liveAccess(uid, s)
					if why != "" {
						drop(s, why)
						continue
					}
					if kind, data := a.liveRequests(x, project, s, false); kind != "" {
						m := s.message(kind)
						m["data"] = data
						if !send(m) {
							return
						}
					}
					continue
				}
				if s.Topic == "firewall" {
					e, has := pending["firewall:"+s.WorkspaceID]
					s.firewallDirty = s.firewallDirty || has
					if has && e.firewallConfig {
						s.next = time.Time{}
					}
				}
				periodic := s.Topic == "system_update" && now.After(s.next) || s.Topic == "traffic" && now.After(s.next)
				periodic = periodic || s.Topic == "firewall" && s.firewallDirty && !now.Before(s.next)
				key := s.activityKey(uid)
				switch s.Topic {
				case "log_tail":
					key = "log_tail:" + s.EnvironmentID
				case "workspaces", "system_dashboard", "system_policies", "system_router", "system_migrations", "system_telemetry", "recipes_catalog", "services_catalog", "metrics", "nodes":
					key = s.Topic
				case "placements":
					key = "nodes"
				case "environments":
					key = "environments:" + s.ProjectID
				case "routing_rules":
					key = "routing_rules:" + s.ProjectID + ":" + s.EnvironmentID
				case "canary":
					key = "canary:" + s.ProjectID
				case "oom":
					key = "oom:" + s.ProjectID
				case "deployment_hooks", "hook_log":
					key = "deployment_hooks:" + s.EnvironmentID
				case "project_source":
					key = "project_source:" + s.ProjectID
				case "uptime":
					key = "uptime:" + s.ProjectID
				case "cron":
					key = "cron:" + s.ProjectID
				case "cron_run_log":
					key = "cron_run:" + s.RunID
				case "status_page", "notifications", "integrations", "domain_grants", "gitops":
					key = s.Topic + ":" + s.WorkspaceID
				case "build_bots", "build_bot", "build_bot_log":
					key = "workspaces"
				}
				_, relevant := pending[key]
				if s.Topic == "project_source" {
					_, dashboardChanged := pending["system_dashboard"]
					relevant = relevant || dashboardChanged
				}
				_, protectionChanged := pending["deployment_protection:"+s.ProjectID]
				protectionChanged = protectionChanged && s.Topic == "environments"
				relevant = relevant || protectionChanged
				if s.Topic == "canary" {
					_, policyChanged := pending["environments:"+s.ProjectID]
					_, projectChanged := pending[s.ProjectID]
					relevant = relevant || policyChanged || projectChanged
				}
				if s.Topic == "deployment_hooks" || s.Topic == "hook_log" || s.Topic == "routing_rules" {
					_, policyChanged := pending["environments:"+s.ProjectID]
					_, rolesChanged := pending["workspaces"]
					relevant = relevant || policyChanged || rolesChanged
				}
				for _, e := range pending {
					if e.record.Kind == "projects" && (s.Topic == "release_log" || s.Topic == "container_log") {
						if _, _, why := a.liveAccess(uid, s); why != "" {
							drop(s, why)
							break
						}
					}
					if s.relevant(e.record) || s.Topic == "status_page" && e.deleted && e.record.Kind == "projects" && e.record.WorkspaceID == s.WorkspaceID {
						relevant = true
						break
					}
				}
				if !relevant && !periodic {
					continue
				}
				if periodic && a.user(r) != uid {
					conn.Close(websocket.StatusCode(a.liveSessionClose(identity)), "reauthentication required")
					return
				}
				if (s.Topic == "traffic" || s.Topic == "system_update") && !periodic {
					continue
				}
				data, records, r, why := a.liveData(ctx, uid, s)
				if why != "" {
					drop(s, why)
					continue
				}
				if key != "" || periodic || s.Topic == "certificates" || s.Topic == "services" || s.Topic == "volumes" || s.Topic == "firewall" || s.Topic == "backup_runs" || s.Topic == "restore_runs" || s.Topic == "recipe_apps" || s.Topic == "connections" || s.Topic == "networks" {
					if run, ok := data.(CronRun); ok {
						s.logEnd = len(run.Log)
					}
					b, _ := json.Marshal(data)
					if s.Topic == "traffic" || protectionChanged || string(b) != s.update {
						m := s.message("snapshot")
						m["data"] = data
						if !send(m) {
							return
						}
						s.update = string(b)
					}
					delay := 5 * time.Second
					if s.Topic == "firewall" {
						delay = time.Second
						s.firewallDirty = false
					}
					if s.Topic == "system_update" {
						delay = 2 * time.Second
					}
					s.next = now.Add(delay)
					if s.Topic == "firewall" {
						s.next = time.Now().Add(delay)
					}
					continue
				}
				if s.Topic == "container_log" {
					if r.Active != s.active {
						startStream(s, r)
						m := s.message("log")
						m["reset"] = true
						m["data"] = data.(map[string]string)["log"]
						if !send(m) {
							return
						}
					}
					continue
				}
				for id, v := range records {
					b, _ := json.Marshal(v)
					if string(b) != string(s.last[id]) {
						m := s.message("upsert")
						m["kind"], m["record"] = liveKind(v.Record), v
						if !send(m) {
							return
						}
					}
				}
				for id := range s.last {
					if _, ok := records[id]; !ok {
						m := s.message("delete")
						m["kind"], m["record_id"] = s.kinds[id], id
						if !send(m) {
							return
						}
					}
				}
				remember(s, records)
			}
		}
	}
}

type liveLogOutput struct{ write func([]byte) }

func (w liveLogOutput) Write(b []byte) (int, error) { w.write(b); return len(b), nil }
