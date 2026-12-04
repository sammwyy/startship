package metrics

import (
	"context"
	"math"
	"sync/atomic"
	"time"
)

const (
	Requests = "http.requests"
	Latency  = "http.latency_ms"
	CPU      = "cpu.percent"
	Memory   = "memory.bytes"
	Disk     = "disk.bytes"

	Minute        = 60
	Hour          = 3600
	histogramSize = 13
	batchSize     = 256
)

var latencyBounds = [histogramSize - 1]float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000}

type Scope struct {
	Kind      string
	ID        string
	Workspace string
}

type Sample struct {
	Scope  Scope
	Metric string
	Label  string
	At     int64
	Value  float64
}

type Producer struct {
	ID         string
	Generation int64
	Sequence   int64
}

type Observation struct {
	Scope   Scope
	At      int64
	Status  int
	Latency float64
	Gauges  [3]*float64
}

type Sink interface {
	WriteBatch(time.Time, Producer, []Sample) error
	Prune(time.Time) error
}

type Aggregator struct {
	sink    Sink
	queue   chan Observation
	dropped atomic.Uint64
	enabled atomic.Bool
}

func New(sink Sink, capacity int) *Aggregator {
	a := &Aggregator{sink: sink, queue: make(chan Observation, capacity)}
	a.enabled.Store(true)
	return a
}

func (a *Aggregator) SetEnabled(enabled bool) {
	if a != nil {
		a.enabled.Store(enabled)
	}
}

func (a *Aggregator) Offer(o Observation) {
	if a == nil || !a.enabled.Load() || o.Scope.ID == "" {
		return
	}
	select {
	case a.queue <- o:
	default:
		a.dropped.Add(1)
	}
}

func (a *Aggregator) Dropped() uint64 {
	if a == nil {
		return 0
	}
	return a.dropped.Load()
}

func (a *Aggregator) Run(ctx context.Context, committed func()) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	prune := time.NewTicker(time.Minute)
	defer prune.Stop()
	var batch []Observation
	flush := func(now time.Time) {
		if len(batch) == 0 {
			return
		}
		samples := make([]Sample, 0, len(batch)*3)
		for _, o := range batch {
			if o.Status != 0 {
				label := "other"
				if class := o.Status / 100; class >= 1 && class <= 5 {
					label = string("012345"[class]) + "xx"
				}
				samples = append(samples, Sample{o.Scope, Requests, label, o.At, 1}, Sample{o.Scope, Latency, "", o.At, o.Latency})
			}
			for i, v := range o.Gauges {
				if v != nil {
					samples = append(samples, Sample{o.Scope, [3]string{CPU, Memory, Disk}[i], "", o.At, *v})
				}
			}
		}
		if a.sink.WriteBatch(now, Producer{}, samples) != nil {
			a.dropped.Add(uint64(len(batch)))
		} else if committed != nil {
			committed()
		}
		clear(batch)
		batch = batch[:0]
	}
	for {
		select {
		case <-ctx.Done():
			a.SetEnabled(false)
			for range len(a.queue) {
				select {
				case o := <-a.queue:
					batch = append(batch, o)
					if len(batch) == batchSize {
						flush(time.Now())
					}
				default:
				}
			}
			flush(time.Now())
			return
		case o := <-a.queue:
			batch = append(batch, o)
			if len(batch) == batchSize {
				flush(time.Now())
			}
		case now := <-tick.C:
			flush(now)
		case now := <-prune.C:
			_ = a.sink.Prune(now)
		}
	}
}

func Normalize(s Sample) (Sample, bool) {
	if s.Value < 0 || math.IsNaN(s.Value) || math.IsInf(s.Value, 0) {
		return s, false
	}
	switch s.Metric {
	case Requests:
		if s.Scope.Kind != "environment" || s.Value != 1 {
			return s, false
		}
		switch s.Label {
		case "1xx", "2xx", "3xx", "4xx", "5xx":
		default:
			s.Label = "other"
		}
	case Latency:
		if s.Scope.Kind != "environment" {
			return s, false
		}
		s.Label = ""
	case Disk:
		if s.Scope.Kind != "node" {
			return s, false
		}
		s.Label = ""
	case CPU, Memory:
		s.Label = ""
	default:
		return s, false
	}
	return s, true
}

func Align(at int64, step int) int64 {
	width := int64(step)
	return at - (at%width+width)%width
}

type Aggregate struct {
	N         int64   `json:"count"`
	Sum       float64 `json:"sum"`
	Min       float64 `json:"min"`
	Max       float64 `json:"max"`
	Histogram []int64 `json:"histogram,omitempty"`
}

func (a *Aggregate) Add(metric string, value float64) {
	if a.N == 0 {
		a.Min, a.Max = value, value
	}
	a.N++
	a.Sum += value
	a.Min, a.Max = min(a.Min, value), max(a.Max, value)
	if metric == Latency {
		if a.Histogram == nil {
			a.Histogram = make([]int64, histogramSize)
		}
		i := 0
		for i < len(latencyBounds) && value > latencyBounds[i] {
			i++
		}
		a.Histogram[i]++
	}
}

func HistogramBounds() []float64 {
	return append([]float64(nil), latencyBounds[:]...)
}

func (a *Aggregate) Merge(other Aggregate) {
	if other.N == 0 {
		return
	}
	if a.N == 0 {
		*a = other
		return
	}
	a.N += other.N
	a.Sum += other.Sum
	a.Min, a.Max = min(a.Min, other.Min), max(a.Max, other.Max)
	for i, n := range other.Histogram {
		a.Histogram[i] += n
	}
}
