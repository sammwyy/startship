package deployment

import (
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestDeploymentQueueDrainsAndRetires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var a Queue
		key := "project:p:staging"
		unblock := make(chan struct{})
		var built []string
		build := func(id string) {
			if id == "first" {
				<-unblock
			}
			built = append(built, id)
		}
		enq := func(id string) bool { return a.Enqueue(key, id, build) }
		if !enq("first") {
			t.Fatal("empty queue was full")
		}
		synctest.Wait()
		for i := range queueCapacity {
			if !enq(strconv.Itoa(i)) {
				t.Fatalf("queue full at %d", i)
			}
		}
		if enq("overflow") {
			t.Fatal("queue accepted work beyond capacity")
		}
		close(unblock)
		synctest.Wait()
		if len(a.jobs) != 0 || len(built) != queueCapacity+1 || built[0] != "first" {
			t.Fatalf("queue did not drain and retire: %d queues, jobs %v", len(a.jobs), built)
		}
		for i, id := range built[1:] {
			if id != strconv.Itoa(i) {
				t.Fatalf("job %d ran out of order: %s", i, id)
			}
		}
		if !enq("after retirement") {
			t.Fatal("retired key could not be enqueued")
		}
		synctest.Wait()
		if len(a.jobs) != 0 || built[len(built)-1] != "after retirement" {
			t.Fatal("replacement worker did not run and retire")
		}
	})
}

func TestDeploymentQueueConcurrentEnqueueAndRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var a Queue
		const producers, jobs = 8, 100
		var active atomic.Int32
		seen := make(chan string, producers*jobs)
		build := func(id string) {
			if active.Add(1) != 1 {
				t.Error("builds for one key ran concurrently")
			}
			runtime.Gosched()
			active.Add(-1)
			seen <- id
		}
		var wg sync.WaitGroup
		for p := range producers {
			wg.Go(func() {
				for j := range jobs {
					id := strconv.Itoa(p*jobs + j)
					for !a.Enqueue("app", id, build) {
						runtime.Gosched()
					}
					runtime.Gosched()
				}
			})
		}
		wg.Wait()
		synctest.Wait()
		if len(a.jobs) != 0 {
			t.Fatal("idle worker was not retired")
		}
		close(seen)
		ids := make(map[string]bool)
		for id := range seen {
			if ids[id] {
				t.Errorf("job %s ran twice", id)
			}
			ids[id] = true
		}
		if len(ids) != producers*jobs {
			t.Fatalf("got %d jobs, want %d", len(ids), producers*jobs)
		}
	})
}

func TestDeploymentQueueRunsIndependentKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q Queue
		unblock := make(chan struct{})
		defer close(unblock)
		if !q.Enqueue("first-key", "blocked", func(string) { <-unblock }) {
			t.Fatal("could not enqueue blocked build")
		}
		var ran string
		if !q.Enqueue("other-key", "independent", func(id string) { ran = id }) {
			t.Fatal("could not enqueue independent build")
		}
		synctest.Wait()
		if ran != "independent" {
			t.Fatal("blocked build held up another key")
		}
	})
}
