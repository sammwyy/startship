package server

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
		a := &Server{queues: make(map[string]chan string)}
		key := "project:p:staging"
		unblock := make(chan struct{})
		var built []string
		build := func(id string) {
			if id == "first" {
				<-unblock
			}
			built = append(built, id)
		}
		enq := func(id string) bool { return a.queueDeployment(key, id, build) }
		if !enq("first") {
			t.Fatal("empty queue was full")
		}
		synctest.Wait()
		for i := range deploymentQueueCapacity {
			if !enq(strconv.Itoa(i)) {
				t.Fatalf("queue full at %d", i)
			}
		}
		if enq("overflow") {
			t.Fatal("queue accepted work beyond capacity")
		}
		close(unblock)
		synctest.Wait()
		if len(a.queues) != 0 || len(built) != deploymentQueueCapacity+1 || built[0] != "first" {
			t.Fatalf("queue did not drain and retire: %d queues, jobs %v", len(a.queues), built)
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
		if len(a.queues) != 0 || built[len(built)-1] != "after retirement" {
			t.Fatal("replacement worker did not run and retire")
		}
	})
}

func TestDeploymentQueueConcurrentEnqueueAndRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &Server{queues: make(map[string]chan string)}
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
					for !a.queueDeployment("app", id, build) {
						runtime.Gosched()
					}
					runtime.Gosched()
				}
			})
		}
		wg.Wait()
		synctest.Wait()
		if len(a.queues) != 0 {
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

func TestDeploymentQueueRetiresDeletedApp(t *testing.T) {
	a := testServer(t)
	app := Record{ID: "deleted-app", Kind: "apps"}
	if err := a.store.Save(app); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		if !a.queueDeployment(app.ID, "queued", func(id string) {
			<-unblock
			a.build(app.ID, id)
		}) {
			t.Fatal("worker did not start")
		}
		if err := a.store.Delete(app); err != nil {
			t.Error(err)
		}
		close(unblock)
		synctest.Wait()
		if len(a.queues) != 0 {
			t.Fatal("deleted app kept its worker")
		}
	})
}
