package server

import (
	"log"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/metrics"
	"github.com/sammwyy/startship/internal/router"
)

var canaryLatencyBounds = metrics.HistogramBounds()

type canarySample struct {
	Requests  int64    `json:"requests"`
	Errors    int64    `json:"errors"`
	ErrorRate float64  `json:"error_rate"`
	P95       *float64 `json:"p95_ms"`
}

type canaryComparison struct {
	Stable canarySample `json:"stable"`
	Canary canarySample `json:"canary"`
}

type canaryCounter struct {
	latency metrics.Aggregate
	errors  int64
}

func (c canaryCounter) sample() canarySample {
	sample := canarySample{Requests: c.latency.N, Errors: c.errors}
	if sample.Requests > 0 {
		sample.ErrorRate = 100 * float64(c.errors) / float64(sample.Requests)
		rank := sample.Requests - sample.Requests/20
		for i, count := range c.latency.Histogram {
			rank -= count
			if rank <= 0 {
				value := c.latency.Max
				if i < len(canaryLatencyBounds) {
					value = min(value, canaryLatencyBounds[i])
				}
				sample.P95 = &value
				break
			}
		}
	}
	return sample
}

func (c canaryCounter) tripped(guard *canaryGuardrail) bool {
	return guard != nil && c.latency.N >= guard.MinRequests && 100*float64(c.errors)/float64(c.latency.N) > guard.ErrorRate
}

type canaryStats struct {
	stable, candidate canaryCounter
	guard             *canaryGuardrail
	checking          bool
}

type canaryMetrics struct {
	mu       sync.Mutex
	releases map[string]*canaryStats
}

func (m *canaryMetrics) configure(policies map[string]canaryPolicy, outputs map[string]map[string]Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := make(map[string]*canaryStats)
	for envID, apps := range outputs {
		for _, d := range apps {
			id := d.ReleaseID
			c := m.releases[id]
			if c == nil {
				c = &canaryStats{}
			}
			c.guard = policies[envID].Guardrail
			next[id] = c
			break
		}
	}
	m.releases = next
}

func (m *canaryMetrics) summary(id string) *canaryComparison {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.releases[id]; c != nil {
		return &canaryComparison{Stable: c.stable.sample(), Canary: c.candidate.sample()}
	}
	return &canaryComparison{}
}

func (m *canaryMetrics) tripped(id string, guard *canaryGuardrail) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.releases[id]
	return c != nil && c.candidate.tripped(guard)
}

func (a *Server) observeCanary(t router.Traffic) {
	if t.CanaryRollout == "" {
		return
	}
	m := &a.canary
	m.mu.Lock()
	c := m.releases[t.CanaryRollout]
	if c == nil {
		m.mu.Unlock()
		return
	}
	counter := &c.stable
	if t.CanaryVariant {
		counter = &c.candidate
	}
	counter.latency.Add(metrics.Latency, float64(t.Duration)/float64(time.Millisecond))
	if t.Status >= 500 && t.Status < 600 {
		counter.errors++
	}
	check := t.CanaryVariant && !c.checking && counter.tripped(c.guard)
	c.checking = c.checking || check
	m.mu.Unlock()
	a.live.publish(liveEvent{changeKey: "canary:" + t.ProjectID})
	if check {
		go func() {
			if err := a.abortCanary(t.ProjectID, t.CanaryEnvironment, t.CanaryRollout, "", true); err != nil {
				log.Printf("Canary guardrail: %v", err)
			}
			m.mu.Lock()
			c.checking = false
			m.mu.Unlock()
		}()
	}
}
