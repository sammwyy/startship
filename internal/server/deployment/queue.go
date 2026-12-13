package deployment

import "sync"

const queueCapacity = 100

// Queue runs builds serially for each key. Its zero value is ready to use.
type Queue struct {
	mu   sync.Mutex
	jobs map[string]chan string
}

func (a *Queue) Enqueue(key, id string, build func(string)) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	q := a.jobs[key]
	if q == nil {
		q = make(chan string, queueCapacity)
		if a.jobs == nil {
			a.jobs = make(map[string]chan string)
		}
		a.jobs[key] = q
		go a.run(key, q, build)
	}
	select {
	case q <- id:
		return true
	default:
		return false
	}
}

func (a *Queue) run(key string, q <-chan string, build func(string)) {
	for {
		a.mu.Lock()
		select {
		case id := <-q:
			a.mu.Unlock()
			build(id)
		default:
			// No build is running or waiting. Retire under the enqueue lock so
			// the next enqueue either reaches this queue or starts a new worker.
			delete(a.jobs, key)
			a.mu.Unlock()
			return
		}
	}
}
