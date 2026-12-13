package deployment

import (
	"errors"

	"github.com/sammwyy/startship/internal/store"
)

var ErrHookBlocked = errors.New("a deployment hook blocked activation; check hook runs before changing runtime or storage")

type HookResult struct {
	State, Code, Logs string
	Exit              *int
	Fenced            bool
}

type HookPhase struct {
	Start   func(store.HookRun) error
	Execute func(store.HookRun) HookResult
	Finish  func(store.HookRun, HookResult) error
}

func (p HookPhase) Run(phase string, runs []store.HookRun) error {
	for _, run := range runs {
		if run.Spec.Phase != phase || run.State == "succeeded" {
			continue
		}
		if run.State != "queued" {
			return ErrHookBlocked
		}
		if err := p.Start(run); err != nil {
			return err
		}
		result := p.Execute(run)
		if err := p.Finish(run, result); err != nil {
			return err
		}
		if result.State != "succeeded" {
			return ErrHookBlocked
		}
	}
	return nil
}
