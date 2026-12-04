package metrics

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type countingSink struct{ saved atomic.Int64 }

func (s *countingSink) WriteBatch(_ time.Time, _ Producer, samples []Sample) error {
	s.saved.Add(int64(len(samples)))
	return nil
}
func (s *countingSink) Prune(time.Time) error { return nil }

func TestAggregatorDoesNotBlockAndDrainsBoundedQueue(t *testing.T) {
	s := &countingSink{}
	a := New(s, 4)
	o := Observation{Scope: Scope{Kind: "environment", ID: "env"}, Status: 200}
	for range 1000 {
		a.Offer(o)
	}
	if got := a.Dropped(); got != 996 {
		t.Fatalf("dropped %d", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.Run(ctx, nil)
	if got := s.saved.Load(); got != 8 {
		t.Fatalf("saved %d samples, want request and latency for four observations", got)
	}
	a.Offer(o)
	if a.Dropped() != 996 {
		t.Fatal("disabled collector should not enqueue")
	}
}
