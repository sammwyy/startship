package store

import (
	"database/sql"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/metrics"
)

func TestMetricRollupsDurableBoundedAndDeduplicated(t *testing.T) {
	path := t.TempDir() + "/metrics.db"
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(func(tx *Tx) error {
		if err := tx.Save(Record{ID: "workspace", Kind: "workspaces"}); err != nil {
			return err
		}
		saveProjectEnv(t, tx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(metrics.Align(time.Now().Unix(), metrics.Hour)+31, 0)
	env := metrics.Scope{Kind: "environment", ID: "production", Workspace: "workspace"}
	other := metrics.Scope{Kind: env.Kind, ID: env.ID, Workspace: "other"}
	batch := []metrics.Sample{
		{Scope: env, Metric: metrics.Latency, At: now.Unix(), Value: 1},
		{Scope: env, Metric: metrics.Latency, At: now.Unix(), Value: 25000},
		{Scope: env, Metric: metrics.Latency, At: now.Unix() - 40, Value: 5},
		{Scope: env, Metric: metrics.CPU, At: now.Unix(), Value: 0},
		{Scope: other, Metric: metrics.Latency, At: now.Unix(), Value: 6000},
		{Scope: env, Metric: metrics.Memory, At: now.Unix() - 86400, Value: 6000},
	}
	for _, label := range []string{"1xx", "2xx", "3xx", "4xx", "5xx", "sensitive path", "user identifier"} {
		batch = append(batch, metrics.Sample{Scope: env, Metric: metrics.Requests, At: now.Unix(), Label: label, Value: 1})
	}
	p := metrics.Producer{ID: "producer", Generation: 1, Sequence: 1}
	if err := s.WriteBatch(now, p, batch); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	if err := s.WriteBatch(now, p, batch); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(func(tx *Tx) error {
		for _, step := range []int{metrics.Minute, metrics.Hour} {
			start := metrics.Align(now.Unix(), step)
			q := MetricRange{From: start - int64(step), To: start + int64(step), Step: step}
			points, err := tx.Metrics(env, q, now.Unix())
			if err != nil || len(points) != 9 {
				t.Fatalf("step %d: %+v, %v", step, points, err)
			}
			var count, n, overflow, small int64
			var sum float64
			for _, point := range points {
				if point.At%int64(step) != 0 || !point.Partial {
					t.Fatalf("unaligned/current point: %+v", point)
				}
				switch point.Metric {
				case metrics.Latency:
					n += point.N
					sum += point.Sum
					small += point.Histogram[0]
					overflow += point.Histogram[len(point.Histogram)-1]
				case metrics.Requests:
					count += point.N
				case metrics.CPU:
					if point.N != 1 || point.Min != 0 || point.Max != 0 {
						t.Fatalf("lost measured zero: %+v", point)
					}
				default:
					t.Fatalf("unexpected metric: %+v", point)
				}
			}
			if n != 3 || sum != 25006 || small != 1 || overflow != 1 || count != 7 {
				t.Fatalf("histogram/count mismatch: %d %f %d %d %d", n, sum, small, overflow, count)
			}
			if p, err := tx.Metrics(other, q, now.Unix()); err != nil || len(p) != 0 {
				t.Fatalf("wrong-tenant history: %+v %v", p, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(now.Add(8 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	var minutes, hours, marks, progress int
	if err := s.DB.QueryRow(`SELECT
		(SELECT COUNT(*) FROM metric_rollups WHERE resolution_s=60),
		(SELECT COUNT(*) FROM metric_rollups WHERE resolution_s=3600),
		(SELECT COUNT(*) FROM metric_watermarks),
		(SELECT COUNT(*) FROM metric_rollup_progress)`).Scan(&minutes, &hours, &marks, &progress); err != nil ||
		minutes != 0 || hours != 9 || marks != 1 || progress == 0 {
		t.Fatalf("pruning: minutes=%d hours=%d watermarks=%d progress=%d: %v", minutes, hours, marks, progress, err)
	}
}

func TestRetentionCapsAndWorkspaceDelete(t *testing.T) {
	s := testStore(t)
	now := time.Now()
	err := s.Tx(func(tx *Tx) error {
		if err := tx.Save(Record{ID: "ws", Kind: "workspaces"}); err != nil {
			return err
		}
		if _, err := tx.SetObservabilityPolicy("platform", "", ObservabilityPolicy{HourDays: 2, LogDays: 2, LogBytes: 2048}); err != nil {
			return err
		}
		if _, err := tx.SetObservabilityPolicy("workspace", "ws", ObservabilityPolicy{MinuteDays: 7, HourDays: 30, LogDays: 7, LogBytes: 4096}); err != nil {
			return err
		}
		p, err := tx.EffectiveObservabilityPolicy("ws")
		if err != nil || p.MinuteDays != 0 || p.HourDays != 2 || p.LogDays != 2 || p.LogBytes != 2048 {
			t.Fatalf("effective = %+v, %v", p, err)
		}
		return tx.Delete(Record{ID: "ws", Kind: "workspaces"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteBatch(now, metrics.Producer{}, []metrics.Sample{{Scope: metrics.Scope{Kind: "node", ID: LocalNode}, Metric: metrics.Memory, Value: 0, At: now.Unix()}}); err != nil {
		t.Fatal(err)
	}
	var resolution int
	if err := s.DB.QueryRow("SELECT resolution_s FROM metric_rollups").Scan(&resolution); err != nil || resolution != metrics.Hour {
		t.Fatalf("retained resolution %d: %v", resolution, err)
	}
	if err := s.DB.QueryRow("SELECT 1 FROM observability_policies WHERE scope_kind='workspace'").Scan(new(int)); err != sql.ErrNoRows {
		t.Fatalf("workspace policy survived deletion: %v", err)
	}
}
