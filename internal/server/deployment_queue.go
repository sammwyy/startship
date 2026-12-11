package server

const deploymentQueueCapacity = 100

func (a *Server) queueDeployment(key, id string, build func(string)) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	q := a.queues[key]
	if q == nil {
		q = make(chan string, deploymentQueueCapacity)
		a.queues[key] = q
		go a.runDeploymentQueue(key, q, build)
	}
	select {
	case q <- id:
		return true
	default:
		return false
	}
}

func (a *Server) runDeploymentQueue(key string, q <-chan string, build func(string)) {
	for {
		a.mu.Lock()
		select {
		case id := <-q:
			a.mu.Unlock()
			build(id)
		default:
			// No build is running or waiting. Retire under the enqueue lock so
			// the next enqueue either reaches this queue or starts a new worker.
			delete(a.queues, key)
			a.mu.Unlock()
			return
		}
	}
}
