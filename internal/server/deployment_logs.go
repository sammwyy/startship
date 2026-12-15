package server

import (
	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) newDeploymentLog(id, group, secret string) *deployment.LogWriter {
	return deployment.NewLogWriter(secret, func(text string) error {
		return a.appendDeploymentLogBatch(id, group, text)
	})
}

func appendDeploymentLog(r *Record, text string) bool {
	return deployment.AppendLog(&r.Log, &r.LogStart, text)
}

func (a *Server) appendDeploymentLogBatch(primary, group, text string) error {
	return a.appendDeploymentLogAt(primary, group, text, nil)
}

func (a *Server) appendDeploymentLogAt(primary, group, text string, start *int) error {
	if a.live != nil {
		a.live.logMu.Lock()
		defer a.live.logMu.Unlock()
	}
	var events [2]liveEvent
	err := a.store.Tx(func(tx *store.Tx) error {
		for i, id := range [2]string{primary, group} {
			if i == 1 && (id == "" || id == primary) {
				break
			}
			r, err := tx.Get(id)
			if err != nil {
				return err
			}
			if i == 0 && start != nil {
				*start = r.LogStart + len(r.Log)
			}
			reset := appendDeploymentLog(&r, text)
			event := liveEvent{id: id, text: text, end: r.LogStart + len(r.Log), reset: reset}
			if reset {
				event.text = r.Log
			}
			events[i] = event
			if err := tx.Save(r); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		for _, event := range events {
			if event.id != "" {
				a.live.publish(event)
			}
		}
	}
	return err
}
