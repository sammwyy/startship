package server

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/sammwyy/startship/internal/metrics"
	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) startObservability(ctx context.Context) <-chan struct{} {
	a.metricsExporter = newObservabilityExporter(a, ctx)
	a.metrics = metrics.New(observabilitySink{a}, 4096)
	_ = a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.ObservabilityPolicy("platform", "")
		if err == nil {
			a.metrics.SetEnabled(p.MinuteDays > 0 || p.HourDays > 0)
			a.metricsExporter.configure(p)
		}
		return err
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.metrics.Run(ctx, a.publishMetrics)
	}()
	go a.sampleHostMetrics(ctx)
	go a.sampleRuntimeLogs(ctx)
	go a.metricsExporter.run()
	return done
}

func (a *Server) publishMetrics() {
	a.live.publish(liveEvent{changeKey: "metrics"})
}

func trafficMetricScope(workspace, project, environment string) metrics.Scope {
	if environment != "" {
		return metrics.Scope{Kind: "environment", ID: environment, Workspace: workspace}
	}
	return metrics.Scope{Kind: "production", ID: project, Workspace: workspace}
}

func (a *Server) observeTraffic(t router.Traffic) {
	if t.WorkspaceID != "" {
		a.metrics.Offer(metrics.Observation{
			Scope: trafficMetricScope(t.WorkspaceID, t.ProjectID, t.EnvironmentID), At: t.Time.Unix(),
			Status: t.Status, Latency: float64(t.Duration) / float64(time.Millisecond),
		})
	}
}

func (a *Server) observeResources(scope metrics.Scope, stamp time.Time, cpu, memory float64) {
	a.metrics.Offer(metrics.Observation{Scope: scope, At: stamp.Unix(), Gauges: [3]*float64{&cpu, &memory, nil}})
}

func (a *Server) sampleHostMetrics(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	var last cpuTimes
	scope := metrics.Scope{Kind: "node", ID: store.LocalNode}
	for {
		p, next := readHostTelemetry(a.telemetry.root, last)
		last = next
		gauges := [3]*float64{p.CPU}
		if p.Memory != nil {
			n := float64(p.Memory.Used)
			gauges[1] = &n
		}
		if p.Disk != nil {
			n := float64(p.Disk.Used)
			gauges[2] = &n
		}
		a.metrics.Offer(metrics.Observation{Scope: scope, At: p.At.Unix(), Gauges: gauges})
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func parseMetricRange(r *http.Request, now int64) (store.MetricRange, bool) {
	v := r.URL.Query()
	q := store.MetricRange{Step: metrics.Minute, Series: v.Get("series")}
	switch q.Series {
	case "", metrics.Requests, metrics.Latency, metrics.CPU, metrics.Memory, metrics.Disk:
	default:
		return q, false
	}
	var err error
	if step := v.Get("step"); step != "" {
		q.Step, err = strconv.Atoi(step)
		if err != nil || q.Step != metrics.Minute && q.Step != metrics.Hour {
			return q, false
		}
	}
	q.To = metrics.Align(now, q.Step) + int64(q.Step)
	if v.Has("to") {
		q.To, err = strconv.ParseInt(v.Get("to"), 10, 64)
		if err != nil || q.To < 0 || q.To > now+int64(q.Step) {
			return q, false
		}
		if aligned := metrics.Align(q.To, q.Step); aligned != q.To {
			q.To = aligned + int64(q.Step)
		}
	}
	q.From = q.To - 60*int64(q.Step)
	if v.Has("from") {
		q.From, err = strconv.ParseInt(v.Get("from"), 10, 64)
		if err != nil || q.From < 0 || q.From >= q.To {
			return q, false
		}
		q.From = metrics.Align(q.From, q.Step)
	}
	maxRange := int64(24 * 60 * 60)
	if q.Step == metrics.Hour {
		maxRange *= 30
	}
	return q, q.From < q.To && q.To-q.From <= maxRange
}

type deploymentMetricMarker struct {
	ID    string `json:"deployment_id"`
	At    int64  `json:"at"`
	State string `json:"state"`
}

type metricHistory struct {
	From          int64                    `json:"from"`
	To            int64                    `json:"to"`
	Step          int                      `json:"step"`
	Points        []store.MetricPoint      `json:"points"`
	LatencyBounds []float64                `json:"latency_bounds_ms"`
	Markers       []deploymentMetricMarker `json:"deployments,omitempty"`
	Dropped       *uint64                  `json:"dropped_samples,omitempty"`
	ExportDropped *uint64                  `json:"dropped_export_batches,omitempty"`
}

var errObservabilityDenied = errors.New("observability permission denied")

func (a *Server) liveMetricScope(x *access, s *liveSub) (metrics.Scope, Record, string) {
	switch {
	case s.EnvironmentID != "" && s.ProjectID != "" && s.NodeID == "" && s.ServiceID == "":
		p, err := a.store.Get(s.ProjectID)
		if err != nil || p.Kind != "projects" || !x.visible(p) {
			return metrics.Scope{}, p, "not found"
		}
		return a.liveEnvironmentScope(x, s, p, "traffic.view")
	case s.ServiceID != "" && s.ProjectID == "" && s.EnvironmentID == "" && s.NodeID == "":
		svc, err := getResource[Service](a, "services", s.ServiceID)
		if err != nil || !x.memberOf(svc.WorkspaceID) {
			return metrics.Scope{}, Record{}, "not found"
		}
		if !x.at(svc.WorkspaceID, "")["services.metrics.view"] {
			return metrics.Scope{}, Record{}, "forbidden"
		}
		return metrics.Scope{Kind: "service", ID: svc.ID, Workspace: svc.WorkspaceID}, Record{}, ""
	case s.NodeID == store.LocalNode && s.ProjectID == "" && s.EnvironmentID == "" && s.ServiceID == "":
		if !x.platform("nodes.view") {
			return metrics.Scope{}, Record{}, "forbidden"
		}
		return metrics.Scope{Kind: "node", ID: s.NodeID}, Record{}, ""
	default:
		return metrics.Scope{}, Record{}, "invalid subscription"
	}
}

func (a *Server) liveEnvironmentScope(x *access, s *liveSub, p Record, permission string) (metrics.Scope, Record, string) {
	allowed := x.can(p, permission)
	var scope metrics.Scope
	err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		scope, err = a.environmentObservabilityScope(tx, p, x, s.EnvironmentID, permission, allowed)
		if err == nil && s.DeploymentID != "" {
			_, err = tx.GetDeployment(scope.ID, s.DeploymentID)
		}
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return scope, p, "not found"
	case errors.Is(err, errObservabilityDenied):
		return scope, p, "forbidden"
	case err != nil:
		return scope, p, "observability unavailable"
	default:
		return scope, p, ""
	}
}

func (a *Server) environmentObservabilityScope(tx *store.Tx, project Record, x *access, id, perm string, permitted bool) (metrics.Scope, error) {
	env, err := tx.GetEnvironment(project.ID, id)
	if err != nil {
		return metrics.Scope{}, err
	}
	if env.WorkspaceID != projectWorkspace(project) || !x.environmentAllows(tx, project, env.ID, "project.view") {
		return metrics.Scope{}, sql.ErrNoRows
	}
	if !permitted || !x.environmentAllows(tx, project, env.ID, perm) {
		return metrics.Scope{}, errObservabilityDenied
	}
	return metrics.Scope{Kind: "environment", ID: env.ID, Workspace: env.WorkspaceID}, nil
}

func (a *Server) metricHistory(tx *store.Tx, scope metrics.Scope, q store.MetricRange, now int64, reportDrops bool) (metricHistory, error) {
	h := metricHistory{From: q.From, To: q.To, Step: q.Step, LatencyBounds: metrics.HistogramBounds()}
	var err error
	h.Points, err = tx.Metrics(scope, q, now)
	if err != nil {
		return h, err
	}
	if reportDrops {
		n := a.metrics.Dropped()
		h.Dropped = &n
		if a.metricsExporter != nil {
			dropped := a.metricsExporter.dropped.Load()
			h.ExportDropped = &dropped
		}
	}
	if scope.Kind == "environment" {
		rows, err := tx.Query(`SELECT id,finished_at,state FROM environment_deployments
			WHERE environment_id=? AND finished_at>=? AND finished_at<? AND state IN ('running','superseded','failed')
			ORDER BY finished_at DESC,id LIMIT 100`, scope.ID, q.From, q.To)
		if err != nil {
			return h, err
		}
		defer rows.Close()
		for rows.Next() {
			var marker deploymentMetricMarker
			if err := rows.Scan(&marker.ID, &marker.At, &marker.State); err != nil {
				return h, err
			}
			h.Markers = append(h.Markers, marker)
		}
		err = rows.Err()
		return h, err
	}
	return h, nil
}

func (a *Server) observabilityAPI(w http.ResponseWriter, r *http.Request, p []string, x *access) bool {
	switch {
	case (len(p) == 5 || len(p) == 6) && p[1] == "system" && p[2] == "observability" && p[3] == "export" && p[4] == "test":
		if !x.platform("system.observability.manage") {
			forbidden(w)
		} else {
			id := ""
			if len(p) == 6 {
				id = p[5]
			}
			a.exportProbeAPI(w, r, x, id)
		}
	case len(p) == 3 && p[1] == "system" && p[2] == "observability":
		if !x.platform("system.observability.manage") {
			forbidden(w)
		} else {
			a.observabilityPolicyAPI(w, r, x, scopePlatform, "")
		}
	case len(p) == 4 && p[1] == "workspaces" && p[3] == "observability":
		ws, err := a.store.Get(p[2])
		if err != nil || ws.Kind != "workspaces" || !x.visible(ws) {
			fail(w, 404, "not found")
		} else if !x.at(ws.ID, "")["observability.manage"] {
			forbidden(w)
		} else {
			a.observabilityPolicyAPI(w, r, x, scopeWorkspace, ws.ID)
		}
	case len(p) == 4 && p[1] == "services" && p[3] == "metrics":
		s, err := getResource[Service](a, "services", p[2])
		if err != nil || !x.memberOf(s.WorkspaceID) {
			fail(w, 404, "not found")
		} else if !x.at(s.WorkspaceID, "")["services.metrics.view"] {
			forbidden(w)
		} else {
			a.queryMetrics(w, r, x, metrics.Scope{Kind: "service", ID: s.ID, Workspace: s.WorkspaceID}, Record{}, false)
		}
	case len(p) == 5 && p[1] == "system" && p[2] == "nodes" && p[4] == "metrics":
		if p[3] != store.LocalNode {
			fail(w, 404, "not found")
		} else if !x.platform("nodes.view") {
			forbidden(w)
		} else {
			a.queryMetrics(w, r, x, metrics.Scope{Kind: "node", ID: p[3]}, Record{}, false)
		}
	case (len(p) == 6 || len(p) == 7 && p[6] == "export") && p[1] == "projects" && p[3] == "environments" && p[5] == "metrics":
		project, err := a.store.Get(p[2])
		if err != nil || project.Kind != "projects" || !x.visible(project) {
			fail(w, 404, "not found")
		} else {
			a.queryMetrics(w, r, x, metrics.Scope{Kind: "environment", ID: p[4]}, project, len(p) == 7)
		}
	case (len(p) == 6 || len(p) == 8 && p[7] == "entries") && p[1] == "projects" && p[3] == "environments" && p[5] == "log-streams":
		project, err := a.store.Get(p[2])
		if err != nil || project.Kind != "projects" || !x.visible(project) {
			fail(w, 404, "not found")
		} else {
			stream := ""
			if len(p) == 8 {
				stream = p[6]
			}
			a.environmentLogsAPI(w, r, x, project, p[4], stream)
		}
	default:
		return false
	}
	return true
}

func (a *Server) queryMetrics(w http.ResponseWriter, r *http.Request, x *access, scope metrics.Scope, project Record, export bool) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	now := time.Now().Unix()
	q, valid := parseMetricRange(r, now)
	q.CompleteOnly = export
	format := r.URL.Query().Get("format")
	if !valid || (format != "" && (format != "json" && format != "csv" || !export)) {
		reply(w, 400, map[string]string{"error": "Invalid metric range, series, step or format", "code": "invalid_metric_query"})
		return
	}
	var h metricHistory
	allowed := project.ID == "" || x.can(project, "traffic.view")
	reportDrops := x.platform("system.observability.manage") && scope.Kind == "node"
	err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		if project.ID != "" {
			scope, err = a.environmentObservabilityScope(tx, project, x, scope.ID, "traffic.view", allowed)
		} else {
			scope, err = tx.ResolveMetricScope(scope)
		}
		if err != nil {
			return err
		}
		h, err = a.metricHistory(tx, scope, q, now, reportDrops)
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "not found")
	case errors.Is(err, errObservabilityDenied):
		forbidden(w)
	case err != nil:
		fail(w, 500, "metrics unavailable")
	case export && format == "csv":
		writeMetricCSV(w, h)
	default:
		if export {
			w.Header().Set("Content-Disposition", `attachment; filename="metrics.json"`)
		}
		reply(w, 200, h)
	}
}

func writeMetricCSV(w http.ResponseWriter, h metricHistory) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="metrics.csv"`)
	writer := csv.NewWriter(w)
	_ = writer.Write([]string{"start_utc", "step_seconds", "metric", "labels", "count", "sum", "min", "max", "histogram", "partial"})
	number := func(n float64) string { return strconv.FormatFloat(n, 'g', -1, 64) }
	for _, p := range h.Points {
		histogram, _ := json.Marshal(p.Histogram)
		_ = writer.Write([]string{time.Unix(p.At, 0).UTC().Format(time.RFC3339), strconv.Itoa(h.Step), p.Metric, string(p.Labels),
			strconv.FormatInt(p.N, 10), number(p.Sum), number(p.Min), number(p.Max), string(histogram), strconv.FormatBool(p.Partial)})
	}
	writer.Flush()
}

func (a *Server) observabilityPolicyAPI(w http.ResponseWriter, r *http.Request, x *access, kind, id string) {
	put := r.Method == http.MethodPut
	if !put && r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	var policy store.ObservabilityPolicy
	var credential *string
	if put {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		var input *struct {
			store.ObservabilityPolicy
			Credential *string `json:"export_credential"`
		}
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || input == nil || !input.Valid() ||
			kind != scopePlatform && (input.Export != nil || input.Credential != nil) {
			reply(w, 400, map[string]string{"error": "Invalid observability policy", "code": "invalid_observability_policy"})
			return
		}
		policy, credential = input.ObservabilityPolicy, input.Credential
	}
	activity := activityScope{kind: kind, id: id, workspace: id}
	var effective store.ObservabilityPolicy
	err := a.store.Tx(func(tx *store.Tx) error {
		if kind == scopeWorkspace {
			record, err := tx.Get(id)
			if err != nil || record.Kind != "workspaces" {
				return sql.ErrNoRows
			}
		}
		var err error
		if put {
			if kind == scopePlatform {
				if err := a.updateExportSettings(tx, &policy, credential); err != nil {
					return err
				}
			}
			policy, err = tx.SetObservabilityPolicy(kind, id, policy)
			if err == nil {
				delta := map[string]any{"minute_days": policy.MinuteDays, "hour_days": policy.HourDays, "log_days": policy.LogDays,
					"log_bytes": policy.LogBytes, "version": policy.Version}
				if policy.Export != nil {
					delta["export_enabled"], delta["export_logs"], delta["export_nodes"] = policy.Export.Enabled, policy.Export.IncludeLogs, policy.Export.IncludeNode
				}
				err = writeAudit(tx, requestSession(r.Context()), x.uid, "observability.policy.update", fmt.Sprintf("%s retention", kind), "system", activity, delta)
			}
		} else {
			policy, err = tx.ObservabilityPolicy(kind, id)
		}
		if err == nil {
			effective, err = tx.EffectiveObservabilityPolicy(id)
		}
		return err
	})
	switch {
	case errors.Is(err, errInvalid):
		reply(w, 400, map[string]string{"error": "Invalid collector configuration or workspace allowlist", "code": "invalid_observability_export"})
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "not found")
	case errors.Is(err, store.ErrConflict):
		fail(w, 409, "observability policy changed; reload before saving")
	case err != nil:
		fail(w, 500, "observability policy unavailable")
	default:
		if put {
			if kind == scopePlatform {
				a.metrics.SetEnabled(policy.MinuteDays > 0 || policy.HourDays > 0)
				a.metricsExporter.configure(policy)
			}
			a.publishMetrics()
			a.publishActivity(x.uid, activity)
		}
		reply(w, 200, struct {
			store.ObservabilityPolicy
			Effective store.ObservabilityPolicy `json:"effective"`
		}{policy, effective})
	}
}
