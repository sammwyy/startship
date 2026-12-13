package deployment

import (
	"errors"
	"slices"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestHookPhasePersistsFailureBeforeBlocking(t *testing.T) {
	run := func(id, phase, state string) store.HookRun {
		return store.HookRun{ID: id, State: state, Spec: store.HookSpec{Phase: phase}}
	}
	runs := []store.HookRun{
		run("other-phase", "release", "queued"),
		run("done", "pre_deploy", "succeeded"),
		run("next", "pre_deploy", "queued"),
		run("later", "pre_deploy", "queued"),
	}
	var calls []string
	p := HookPhase{
		Start: func(run store.HookRun) error {
			calls = append(calls, "start:"+run.ID)
			return nil
		},
		Execute: func(run store.HookRun) HookResult {
			calls = append(calls, "execute:"+run.ID)
			return HookResult{State: "unknown"}
		},
		Finish: func(run store.HookRun, result HookResult) error {
			calls = append(calls, "finish:"+run.ID+":"+result.State)
			return nil
		},
	}
	if err := p.Run("pre_deploy", runs); !errors.Is(err, ErrHookBlocked) ||
		!slices.Equal(calls, []string{"start:next", "execute:next", "finish:next:unknown"}) {
		t.Fatalf("unexpected hook execution: %v (%v)", calls, err)
	}
}
