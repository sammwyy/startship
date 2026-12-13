package server

import "github.com/sammwyy/startship/internal/server/deployment"

type testDeploymentScheduler struct {
	queue    deployment.Queue
	channels map[string]chan string
}

func newTestDeploymentScheduler() *testDeploymentScheduler {
	return &testDeploymentScheduler{channels: make(map[string]chan string)}
}

func (s *testDeploymentScheduler) Enqueue(key, id string, build func(string)) bool {
	if ch := s.channels[key]; ch != nil {
		select {
		case ch <- id:
			return true
		default:
			return false
		}
	}
	return s.queue.Enqueue(key, id, build)
}

func deploymentChannels(a *Server) map[string]chan string {
	return a.deployments.(*testDeploymentScheduler).channels
}
