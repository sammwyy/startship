package deployment

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

type intentTx struct {
	calls []string
	row   store.Record
	err   error
	code  string
	from  []string
}

func (tx *intentTx) SetDeploymentState(id string, from []string, to, errorCode string) error {
	tx.calls = append(tx.calls, "transition:"+id+":"+to)
	tx.from, tx.code = from, errorCode
	return tx.err
}

func (tx *intentTx) Get(id string) (store.Record, error) {
	tx.calls = append(tx.calls, "get:"+id)
	return tx.row, nil
}

func (tx *intentTx) Save(r store.Record) error {
	tx.calls = append(tx.calls, "save:"+r.ID)
	tx.row = r
	return nil
}

func TestTransitionIntentUpdatesReleaseOnlyAfterSuccess(t *testing.T) {
	tx := &intentTx{row: store.Record{ID: "release", Status: "queued"}}
	before := time.Now().UTC()
	if err := TransitionIntent(tx, "release", []string{"queued"}, "failed", "reason"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tx.calls, []string{"transition:release:failed", "get:release", "save:release"}) ||
		!reflect.DeepEqual(tx.from, []string{"queued"}) || tx.code != "reason" ||
		tx.row.Status != "failed" || tx.row.Finished == nil || tx.row.Finished.Before(before) {
		t.Fatalf("unexpected transition: %+v", tx)
	}
	tx.calls = nil
	tx.err = store.ErrConflict
	if err := TransitionIntent(tx, "release", []string{"queued"}, "starting", ""); !errors.Is(err, store.ErrConflict) ||
		!reflect.DeepEqual(tx.calls, []string{"transition:release:starting"}) {
		t.Fatalf("rejected transition returned %v with calls %v", err, tx.calls)
	}
}
