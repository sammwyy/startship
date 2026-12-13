package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/sammwyy/startship/internal/metrics"
)

const LocalNode = "local"

const allowedMetricSkew = 120

type ObservabilityPolicy struct {
	MinuteDays int             `json:"minute_days"`
	HourDays   int             `json:"hour_days"`
	LogDays    int             `json:"log_days"`
	LogBytes   int             `json:"log_bytes"`
	Version    int64           `json:"version"`
	Export     *ExportSettings `json:"export,omitempty"`
}

type ExportSettings struct {
	Endpoint      string   `json:"endpoint"`
	Workspaces    []string `json:"workspaces"`
	IncludeNode   bool     `json:"include_node"`
	IncludeLogs   bool     `json:"include_logs"`
	Enabled       bool     `json:"enabled"`
	HasCredential bool     `json:"has_credential"`
}

func (tx *Tx) ExportCredentialID() (string, error) {
	var id string
	err := tx.QueryRow(`SELECT COALESCE(export_secret_id,'') FROM observability_policies
		WHERE scope_kind='platform' AND scope_id=''`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return id, err
}

func DefaultObservabilityPolicy(kind string) ObservabilityPolicy {
	p := ObservabilityPolicy{MinuteDays: 7, HourDays: 30}
	if kind == "platform" {
		p.LogDays, p.LogBytes = 7, 16<<20
	}
	return p
}

func (p ObservabilityPolicy) Valid() bool {
	return p.MinuteDays >= 0 && p.MinuteDays <= 7 && p.HourDays >= 0 && p.HourDays <= 30 &&
		p.LogDays >= 0 && p.LogDays <= 7 && p.LogBytes >= 0 && p.LogBytes <= 16<<20 && p.Version >= 0
}

func (tx *Tx) ObservabilityPolicy(kind, id string) (ObservabilityPolicy, error) {
	p := DefaultObservabilityPolicy(kind)
	var body string
	var version int64
	err := tx.QueryRow("SELECT settings,version FROM observability_policies WHERE scope_kind=? AND scope_id=?", kind, id).Scan(&body, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	err = json.Unmarshal([]byte(body), &p)
	p.Version = version
	return p, err
}

func (tx *Tx) SetObservabilityPolicy(kind, id string, p ObservabilityPolicy) (ObservabilityPolicy, error) {
	old, err := tx.ObservabilityPolicy(kind, id)
	if err != nil {
		return p, err
	}
	if p.Version != old.Version {
		return p, ErrConflict
	}
	p.Version++
	body, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	_, err = tx.Exec(`INSERT INTO observability_policies(scope_kind,scope_id,settings,version) VALUES(?,?,?,?)
		ON CONFLICT(scope_kind,scope_id) DO UPDATE SET settings=excluded.settings,version=excluded.version`, kind, id, string(body), p.Version)
	return p, err
}

func (tx *Tx) EffectiveObservabilityPolicy(workspace string) (ObservabilityPolicy, error) {
	p, err := tx.ObservabilityPolicy("platform", "")
	if err != nil || workspace == "" {
		return p, err
	}
	w, err := tx.ObservabilityPolicy("workspace", workspace)
	if err != nil {
		return p, err
	}
	w.MinuteDays, w.HourDays = min(w.MinuteDays, p.MinuteDays), min(w.HourDays, p.HourDays)
	w.LogDays, w.LogBytes = min(w.LogDays, p.LogDays), min(w.LogBytes, p.LogBytes)
	return w, nil
}

// ResolveMetricScope resolves implicit Production traffic and checks the
// workspace captured when the producer observed the sample.
func (tx *Tx) ResolveMetricScope(s metrics.Scope) (metrics.Scope, error) {
	if s.Kind == "node" && s.ID == LocalNode && s.Workspace == "" {
		return s, nil
	}
	if s.Workspace == "" {
		return s, sql.ErrNoRows
	}
	switch s.Kind {
	case "production":
		s.Kind = "environment"
		err := tx.QueryRow(`SELECT e.id FROM environments e JOIN records p ON p.id=e.project_id
			WHERE e.project_id=? AND e.workspace_id=? AND e.production=1 AND e.state!='archived' AND p.kind='projects'`, s.ID, s.Workspace).Scan(&s.ID)
		return s, err
	case "environment":
		err := tx.QueryRow(`SELECT e.id FROM environments e JOIN records p ON p.id=e.project_id
			WHERE e.id=? AND e.workspace_id=? AND e.state!='archived' AND p.kind='projects'`, s.ID, s.Workspace).Scan(&s.ID)
		return s, err
	case "service":
		err := tx.QueryRow(`SELECT s.id FROM services s JOIN records w ON w.id=s.workspace_id
			WHERE s.id=? AND s.workspace_id=? AND w.kind='workspaces'`, s.ID, s.Workspace).Scan(&s.ID)
		return s, err
	default:
		return s, sql.ErrNoRows
	}
}

type seriesKey struct {
	metrics.Scope
	metric, label string
}

type bucketKey struct {
	seriesKey
	resolution int
	at         int64
}

func (s *Store) WriteBatch(now time.Time, producer metrics.Producer, batch []metrics.Sample) error {
	_, err := s.WriteMetrics(now, producer, batch, false)
	return err
}

func (s *Store) WriteMetrics(now time.Time, producer metrics.Producer, batch []metrics.Sample, collect bool) ([]metrics.Sample, error) {
	stamp := now.Unix()
	var recorded []metrics.Sample
	err := s.Tx(func(tx *Tx) error {
		if producer.ID != "" {
			if len(producer.ID) > 128 || producer.Generation < 1 || producer.Sequence < 1 {
				return errors.New("invalid metric producer")
			}
			result, err := tx.Exec(`INSERT INTO metric_watermarks VALUES(?,?,?,?)
				ON CONFLICT(producer_id,generation) DO UPDATE SET sequence=excluded.sequence,updated_at=excluded.updated_at
				WHERE excluded.sequence > metric_watermarks.sequence`, producer.ID, producer.Generation, producer.Sequence, stamp)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil || n == 0 {
				return err
			}
		}
		scopes := map[metrics.Scope]metrics.Scope{}
		policies := map[string]ObservabilityPolicy{}
		buckets := map[bucketKey]metrics.Aggregate{}
		for _, sample := range batch {
			if sample.At < stamp-allowedMetricSkew || sample.At > stamp+allowedMetricSkew {
				continue
			}
			scope, found := scopes[sample.Scope]
			if !found {
				var err error
				scope, err = tx.ResolveMetricScope(sample.Scope)
				if errors.Is(err, sql.ErrNoRows) {
					scope = metrics.Scope{}
				} else if err != nil {
					return err
				}
				scopes[sample.Scope] = scope
			}
			if scope.ID == "" {
				continue
			}
			sample.Scope = scope
			sample, ok := metrics.Normalize(sample)
			if !ok {
				continue
			}
			p, found := policies[scope.Workspace]
			if !found {
				var err error
				p, err = tx.EffectiveObservabilityPolicy(scope.Workspace)
				if err != nil {
					return err
				}
				policies[scope.Workspace] = p
			}
			if collect && (p.MinuteDays > 0 || p.HourDays > 0) {
				recorded = append(recorded, sample)
			}
			for _, step := range []int{metrics.Minute, metrics.Hour} {
				if step == metrics.Minute && p.MinuteDays == 0 || step == metrics.Hour && p.HourDays == 0 {
					continue
				}
				key := bucketKey{seriesKey{scope, sample.Metric, sample.Label}, step, metrics.Align(sample.At, step)}
				a := buckets[key]
				a.Add(sample.Metric, sample.Value)
				buckets[key] = a
			}
		}
		series := map[seriesKey]int64{}
		for key, a := range buckets {
			id, found := series[key.seriesKey]
			if !found {
				var err error
				id, err = tx.getMetricSeries(key.seriesKey, stamp)
				if err != nil {
					return err
				}
				series[key.seriesKey] = id
			}
			if err := tx.writeMetricBucket(id, key, a, stamp); err != nil {
				return err
			}
		}
		return nil
	})
	return recorded, err
}

func (tx *Tx) getMetricSeries(key seriesKey, stamp int64) (int64, error) {
	// A transfer must not move data collected in the previous tenant.
	if _, err := tx.Exec(`DELETE FROM metric_series WHERE scope_kind=? AND scope_id=? AND metric=? AND labels_key=?
		AND workspace_id IS NOT NULL AND workspace_id<>?`, key.Kind, key.ID, key.metric, key.label, key.Workspace); err != nil {
		return 0, err
	}
	labels := "{}"
	if key.label != "" {
		labels = `{"status_class":"` + key.label + `"}`
	}
	var id int64
	err := tx.QueryRow(`INSERT INTO metric_series(scope_kind,scope_id,workspace_id,metric,labels_key,labels,last_at)
		VALUES(?,?,NULLIF(?,''),?,?,?,?) ON CONFLICT(scope_kind,scope_id,metric,labels_key)
		DO UPDATE SET last_at=GREATEST(metric_series.last_at,excluded.last_at) RETURNING id`,
		key.Kind, key.ID, key.Workspace, key.metric, key.label, labels, stamp).Scan(&id)
	return id, err
}

func (tx *Tx) writeMetricBucket(id int64, key bucketKey, a metrics.Aggregate, stamp int64) error {
	var histogram []byte
	if a.Histogram != nil {
		var previous []byte
		err := tx.QueryRow(`SELECT histogram FROM metric_rollups WHERE series_id=? AND resolution_s=? AND start_at=?`, id, key.resolution, key.at).Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if len(previous) > 0 {
			var counts []int64
			if err := json.Unmarshal(previous, &counts); err != nil {
				return err
			}
			if len(counts) != len(a.Histogram) {
				return errors.New("invalid stored histogram")
			}
			for i, count := range counts {
				a.Histogram[i] += count
			}
		}
		histogram, _ = json.Marshal(a.Histogram)
	}
	completeBefore := metrics.Align(stamp-allowedMetricSkew, key.resolution)
	if _, err := tx.Exec(`INSERT INTO metric_rollups VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(series_id,resolution_s,start_at) DO UPDATE SET n=metric_rollups.n+excluded.n,sum=metric_rollups.sum+excluded.sum,
		min=LEAST(metric_rollups.min,excluded.min),max=GREATEST(metric_rollups.max,excluded.max),histogram=excluded.histogram,partial=excluded.partial`,
		id, key.resolution, key.at, a.N, a.Sum, a.Min, a.Max, histogram, key.at >= completeBefore); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO metric_rollup_progress VALUES(?,?,?) ON CONFLICT(series_id,resolution_s)
		DO UPDATE SET complete_before=GREATEST(metric_rollup_progress.complete_before,excluded.complete_before)`, id, key.resolution, completeBefore)
	return err
}

type MetricRange struct {
	From, To     int64
	Step         int
	Series       string
	CompleteOnly bool
}

type MetricPoint struct {
	At     int64           `json:"at"`
	Metric string          `json:"metric"`
	Labels json.RawMessage `json:"labels"`
	metrics.Aggregate
	Partial bool `json:"partial"`
}

func (tx *Tx) Metrics(scope metrics.Scope, q MetricRange, now int64) ([]MetricPoint, error) {
	p, err := tx.EffectiveObservabilityPolicy(scope.Workspace)
	if err != nil {
		return nil, err
	}
	days := p.HourDays
	if q.Step == metrics.Minute {
		days = p.MinuteDays
	}
	result := []MetricPoint{}
	if days == 0 {
		return result, nil
	}
	completeBefore := metrics.Align(now-allowedMetricSkew, q.Step)
	end := q.To
	if q.CompleteOnly {
		end = min(end, completeBefore)
	}
	rows, err := tx.Query(`SELECT r.start_at,s.metric,s.labels,r.n,r.sum,r.min,r.max,r.histogram
		FROM metric_series s JOIN metric_rollups r ON r.series_id=s.id
		WHERE s.scope_kind=? AND s.scope_id=? AND s.workspace_id IS NOT DISTINCT FROM NULLIF(?,'') AND r.resolution_s=?
		AND r.start_at>=? AND r.start_at<? AND (?='' OR s.metric=?)
		ORDER BY r.start_at,s.metric,s.labels_key LIMIT 15000`,
		scope.Kind, scope.ID, scope.Workspace, q.Step, max(q.From, metrics.Align(now-int64(days)*86400, q.Step)+int64(q.Step)), end, q.Series, q.Series)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var point MetricPoint
		var labels string
		var histogram []byte
		if err := rows.Scan(&point.At, &point.Metric, &labels, &point.N, &point.Sum, &point.Min, &point.Max, &histogram); err != nil {
			return nil, err
		}
		point.Partial = point.At >= completeBefore
		point.Labels = json.RawMessage(labels)
		if len(histogram) > 0 {
			if err := json.Unmarshal(histogram, &point.Histogram); err != nil {
				return nil, err
			}
		}
		result = append(result, point)
	}
	return result, rows.Err()
}

func (s *Store) Prune(now time.Time) error {
	return s.Tx(func(tx *Tx) error {
		stamp := now.Unix()
		for _, step := range []int{metrics.Minute, metrics.Hour} {
			key := "$.hour_days"
			defaultDays := 30
			if step == metrics.Minute {
				key, defaultDays = "$.minute_days", 7
			}
			if _, err := tx.Exec(`DELETE FROM metric_rollups WHERE (series_id,resolution_s,start_at) IN (
				SELECT r.series_id,r.resolution_s,r.start_at FROM metric_rollups r
				JOIN metric_series s ON s.id=r.series_id
				LEFT JOIN observability_policies w ON w.scope_kind='workspace' AND w.scope_id=s.workspace_id
				LEFT JOIN observability_policies p ON p.scope_kind='platform' AND p.scope_id=''
				WHERE r.resolution_s=? AND r.start_at<=?-LEAST(COALESCE(json_extract(w.settings,?)::numeric,?),COALESCE(json_extract(p.settings,?)::numeric,?))*86400
				ORDER BY r.start_at LIMIT 2048)`, step, stamp, key, defaultDays, key, defaultDays); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM metric_series WHERE id IN (SELECT id FROM metric_series s
			WHERE NOT EXISTS(SELECT 1 FROM metric_rollups r WHERE r.series_id=s.id) LIMIT 2048)`); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM metric_watermarks WHERE (producer_id,generation) IN
			(SELECT producer_id,generation FROM metric_watermarks WHERE updated_at<? LIMIT 2048)`, stamp-30*86400)
		if err != nil {
			return err
		}
		return tx.PruneRuntimeLogs(now)
	})
}
