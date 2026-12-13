package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sammwyy/startship/internal/metrics"
	"github.com/sammwyy/startship/internal/store"
)

type logExport struct {
	target store.LogTarget
	entry  store.LogEntry
}

type exportBatch struct {
	version int64
	samples []metrics.Sample
	log     *logExport
}

type exportProbe struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

type observabilityExporter struct {
	a       *Server
	ctx     context.Context
	queue   chan exportBatch
	version atomic.Int64
	dropped atomic.Uint64
	http    *http.Client
	mu      sync.Mutex
	probe   exportProbe
}

func newObservabilityExporter(a *Server, ctx context.Context) *observabilityExporter {
	return &observabilityExporter{
		a: a, ctx: ctx, queue: make(chan exportBatch, 16),
		http: &http.Client{
			Timeout:       3 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				DialContext: dialPublicDestination, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
				MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second,
			},
		},
	}
}

func (e *observabilityExporter) configure(p store.ObservabilityPolicy) {
	if e == nil {
		return
	}
	if p.Export != nil && p.Export.Enabled {
		e.version.Store(p.Version)
	} else {
		e.version.Store(0)
	}
}

func (e *observabilityExporter) offer(batch exportBatch) {
	if e == nil || batch.version == 0 {
		return
	}
	select {
	case e.queue <- batch:
	default:
		e.dropped.Add(1)
	}
}

type observabilitySink struct{ a *Server }

func (s observabilitySink) WriteBatch(now time.Time, producer metrics.Producer, samples []metrics.Sample) error {
	e := s.a.metricsExporter
	version := e.version.Load()
	recorded, err := s.a.store.WriteMetrics(now, producer, samples, version != 0)
	if err == nil && len(recorded) != 0 {
		e.offer(exportBatch{version: version, samples: recorded})
	}
	return err
}

func (s observabilitySink) Prune(now time.Time) error { return s.a.store.Prune(now) }

func validOTLPEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return len(raw) <= 1024 && err == nil && u.Scheme == "https" && u.Hostname() != "" &&
		u.User == nil && u.Fragment == "" && u.RawQuery == "" && !u.ForceQuery && u.Opaque == ""
}

func (a *Server) updateExportSettings(tx *store.Tx, policy *store.ObservabilityPolicy, credential *string) error {
	oldID, err := tx.ExportCredentialID()
	if err != nil {
		return err
	}
	old, err := tx.ObservabilityPolicy(scopePlatform, "")
	if err != nil {
		return err
	}
	if policy.Export == nil && credential == nil {
		policy.Export = old.Export
		return nil
	}
	if policy.Export == nil || (policy.Export.Endpoint != "" && !validOTLPEndpoint(policy.Export.Endpoint)) ||
		(policy.Export.Enabled && (policy.Export.Endpoint == "" || !policy.Export.IncludeNode && len(policy.Export.Workspaces) == 0)) ||
		len(policy.Export.Workspaces) > 32 || credential != nil && (len(*credential) > 4096 || strings.IndexFunc(*credential, func(r rune) bool { return r < 33 || r > 126 }) >= 0) {
		return errInvalid
	}
	seen := map[string]bool{}
	for _, id := range policy.Export.Workspaces {
		ws, err := tx.Get(id)
		if err != nil || ws.Kind != "workspaces" || seen[id] {
			return errInvalid
		}
		seen[id] = true
	}
	id := oldID
	if credential != nil || old.Export != nil && old.Export.Endpoint != policy.Export.Endpoint {
		id = ""
		if credential != nil && *credential != "" {
			id, err = a.sealSecret(tx, nil, "observability.otlp.bearer", *credential)
			if err != nil {
				return err
			}
		}
	}
	policy.Export.HasCredential = id != ""
	if policy.Export.Enabled && id == "" {
		return errInvalid
	}
	// The policy row is installed by the caller before setting this reference.
	if _, err := tx.Exec(`INSERT INTO observability_policies(scope_kind,scope_id,settings,version)
		VALUES('platform','','{}',0) ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE observability_policies SET export_secret_id=NULLIF(?,'') WHERE scope_kind='platform' AND scope_id=''`, id); err != nil {
		return err
	}
	if oldID != "" && oldID != id {
		_, err = tx.Exec("DELETE FROM secret_versions WHERE id=?", oldID)
	}
	return err
}

func (e *observabilityExporter) load() (store.ObservabilityPolicy, string, error) {
	var p store.ObservabilityPolicy
	var id string
	err := e.a.store.Tx(func(tx *store.Tx) error {
		var err error
		p, err = tx.ObservabilityPolicy(scopePlatform, "")
		if err != nil {
			return err
		}
		id, err = tx.ExportCredentialID()
		return err
	})
	return p, id, err
}

func (e *observabilityExporter) post(ctx context.Context, endpoint, signal, token string, body any) error {
	if !validOTLPEndpoint(endpoint) || token == "" {
		return errors.New("collector configuration unavailable")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/v1/"+signal, bytes.NewReader(data))
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	res, err := e.http.Do(r)
	if err != nil {
		return errors.New("collector connection failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("collector returned HTTP %d", res.StatusCode)
	}
	var result struct {
		Partial struct {
			RejectedDataPoints json.RawMessage `json:"rejectedDataPoints"`
			RejectedLogRecords json.RawMessage `json:"rejectedLogRecords"`
		} `json:"partialSuccess"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&result); err != nil && err != io.EOF {
		return errors.New("collector response invalid")
	}
	for _, n := range []json.RawMessage{result.Partial.RejectedDataPoints, result.Partial.RejectedLogRecords} {
		if len(n) != 0 && string(n) != "0" && string(n) != `"0"` {
			return errors.New("collector rejected telemetry")
		}
	}
	return nil
}

func (e *observabilityExporter) run() {
	for {
		select {
		case <-e.ctx.Done():
			return
		case b := <-e.queue:
			if err := e.send(b); err != nil {
				e.dropped.Add(1)
			}
		}
	}
}

func (e *observabilityExporter) send(b exportBatch) error {
	if b.version != e.version.Load() {
		return nil
	}
	p, id, err := e.load()
	if err != nil || p.Export == nil || !p.Export.Enabled || p.Version != b.version {
		return err
	}
	allowed := func(s metrics.Scope) bool {
		return s.Kind == "node" && p.Export.IncludeNode || slices.Contains(p.Export.Workspaces, s.Workspace)
	}
	signal := "metrics"
	var body any
	if b.log != nil {
		target, record := b.log.target, b.log.entry
		if !p.Export.IncludeLogs || !allowed(metrics.Scope{Kind: "environment", Workspace: target.Workspace}) {
			return nil
		}
		signal = "logs"
		body = map[string]any{"resourceLogs": []any{map[string]any{"scopeLogs": []any{map[string]any{
			"scope": map[string]string{"name": "startship"},
			"logRecords": []any{map[string]any{
				"timeUnixNano": strconv.FormatInt(record.At*int64(time.Millisecond), 10),
				"body":         map[string]string{"stringValue": record.Text},
				"attributes": []any{otlpAttribute("workspace.id", target.Workspace), otlpAttribute("environment.id", target.Environment),
					otlpAttribute("deployment.id", target.Deployment), otlpAttribute("log.source", "runtime"),
					otlpAttribute("log.truncated", strconv.FormatBool(record.Truncated))},
			}},
		}}}}}
	} else {
		data := map[string][]any{}
		for _, s := range b.samples {
			if !allowed(s.Scope) {
				continue
			}
			data[s.Metric] = append(data[s.Metric], otlpPoint(s))
		}
		if len(data) == 0 {
			return nil
		}
		series := []any{}
		for name, points := range data {
			m := map[string]any{"name": name}
			switch name {
			case metrics.Requests:
				m["sum"] = map[string]any{"aggregationTemporality": 1, "isMonotonic": true, "dataPoints": points}
			case metrics.Latency:
				m["unit"] = "ms"
				m["histogram"] = map[string]any{"aggregationTemporality": 1, "dataPoints": points}
			default:
				m["gauge"] = map[string]any{"dataPoints": points}
			}
			series = append(series, m)
		}
		body = map[string]any{"resourceMetrics": []any{map[string]any{"scopeMetrics": []any{map[string]any{
			"scope": map[string]string{"name": "startship"}, "metrics": series,
		}}}}}
	}
	token, err := e.a.openSecret(id)
	if err != nil {
		return err
	}
	return e.post(e.ctx, p.Export.Endpoint, signal, token, body)
}

func otlpAttribute(key, value string) map[string]any {
	return map[string]any{"key": key, "value": map[string]string{"stringValue": value}}
}

func otlpPoint(s metrics.Sample) map[string]any {
	attrs := []any{otlpAttribute(s.Scope.Kind+".id", s.Scope.ID)}
	if s.Scope.Workspace != "" {
		attrs = append(attrs, otlpAttribute("workspace.id", s.Scope.Workspace))
	}
	if s.Label != "" {
		attrs = append(attrs, otlpAttribute("http.status_class", s.Label))
	}
	start := strconv.FormatInt(s.At*int64(time.Second), 10)
	p := map[string]any{"attributes": attrs, "timeUnixNano": start, "asDouble": s.Value}
	if s.Metric == metrics.Requests || s.Metric == metrics.Latency {
		p["startTimeUnixNano"] = start
		p["timeUnixNano"] = strconv.FormatInt((s.At+1)*int64(time.Second), 10)
	}
	if s.Metric == metrics.Latency {
		var histogram metrics.Aggregate
		histogram.Add(s.Metric, s.Value)
		counts := make([]string, len(histogram.Histogram))
		for i, n := range histogram.Histogram {
			counts[i] = strconv.FormatInt(n, 10)
		}
		delete(p, "asDouble")
		p["sum"], p["count"] = s.Value, "1"
		p["explicitBounds"], p["bucketCounts"] = metrics.HistogramBounds(), counts
	}
	return p
}

func (a *Server) exportProbeAPI(w http.ResponseWriter, r *http.Request, x *access, id string) {
	e := a.metricsExporter
	if e == nil {
		fail(w, 503, "export worker unavailable")
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if id != "" && r.Method == http.MethodGet {
		if e.probe.ID != id {
			fail(w, 404, "not found")
		} else {
			reply(w, 200, e.probe)
		}
		return
	}
	if id != "" || r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	if e.probe.State == "pending" {
		fail(w, 409, "an export probe is already running")
		return
	}
	policy, credential, err := e.load()
	if err != nil || policy.Export == nil || policy.Export.Endpoint == "" || credential == "" {
		reply(w, 400, map[string]string{"error": "Save a collector endpoint and credential before testing", "code": "collector_not_configured"})
		return
	}
	probe := exportProbe{ID: randomID(), State: "pending"}
	session := requestSession(r.Context())
	scope := activityScope{kind: scopePlatform}
	if err := a.store.Tx(func(tx *store.Tx) error {
		return writeAudit(tx, session, x.uid, "observability.export.test.requested", probe.ID, "system", scope, nil)
	}); err != nil {
		fail(w, 500, "could not start export probe")
		return
	}
	e.probe = probe
	a.publishActivity(x.uid, scope)
	go func(probe exportProbe) {
		token, err := a.openSecret(credential)
		if err == nil {
			err = e.post(e.ctx, policy.Export.Endpoint, "metrics", token, map[string]any{"resourceMetrics": []any{}})
		}
		if err == nil {
			probe.State = "completed"
		} else {
			probe.State = "failed"
		}
		_ = a.store.Tx(func(tx *store.Tx) error {
			return writeAudit(tx, session, x.uid, "observability.export.test."+probe.State, probe.ID, "system", scope, nil)
		})
		a.publishActivity(x.uid, scope)
		e.mu.Lock()
		e.probe = probe
		e.mu.Unlock()
	}(probe)
	w.Header().Set("Location", "/api/system/observability/export/test/"+probe.ID)
	reply(w, 202, probe)
}
