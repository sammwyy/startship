package server

import (
	"testing"
	"testing/synctest"

	"github.com/sammwyy/startship/internal/server/deployment"
)

func TestDeploymentQueueRetiresDeletedApp(t *testing.T) {
	a := testServer(t)
	a.deployments = &deployment.Queue{}
	app := Record{ID: "deleted-app", Kind: "apps"}
	if err := a.store.Save(app); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		if !a.deployments.Enqueue(app.ID, "queued", func(id string) {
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
		ran := false
		if !a.deployments.Enqueue(app.ID, "replacement", func(string) { ran = true }) {
			t.Fatal("could not enqueue on the retired worker's key")
		}
		synctest.Wait()
		if !ran {
			t.Fatal("deleted app kept its worker")
		}
	})
}
