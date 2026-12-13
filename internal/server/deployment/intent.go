package deployment

import (
	"time"

	"github.com/sammwyy/startship/internal/store"
)

// IntentTx keeps deployment state and the legacy release status in one caller-owned transaction.
type IntentTx interface {
	SetDeploymentState(id string, from []string, to, errorCode string) error
	Get(id string) (store.Record, error)
	Save(store.Record) error
}

func TransitionIntent(tx IntentTx, id string, from []string, to, code string) error {
	if err := tx.SetDeploymentState(id, from, to, code); err != nil {
		return err
	}
	r, err := tx.Get(id)
	if err != nil {
		return err
	}
	r.Status = to
	if to == "failed" || to == "cancelled" {
		now := time.Now().UTC()
		r.Finished = &now
	}
	return tx.Save(r)
}
