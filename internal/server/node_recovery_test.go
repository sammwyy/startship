package server

import (
	"errors"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

func TestAgentDisconnectDuringDeployment(t *testing.T) {
	a := testServer(t)
	now := time.Now()
	cmd := agent.Command{ID: "command", Deadline: now.Add(20 * time.Minute).Unix()}
	err := a.store.Tx(func(tx *store.Tx) error {
		if _, err := tx.Exec("INSERT INTO nodes(id,name,kind,state,last_seen_at) VALUES('worker','worker','agent','stale',?)",
			now.Add(-nodeOfflineAfter-time.Second).Unix()); err != nil {
			return err
		}
		n, err := tx.Node("worker")
		if err != nil {
			return err
		}
		if err := tx.InsertNodeCommand(store.NodeCommand{ID: cmd.ID, NodeID: n.ID, Operation: "deploy", Payload: "{}", Generation: n.Generation, Deadline: cmd.Deadline}); err != nil {
			return err
		}
		return tx.MarkNodeCommandSent(cmd.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bound the test even if the deployment stops honoring the heartbeat.
	cmd.Deadline = time.Now().Add(2 * time.Second).Unix()
	if _, err := a.awaitNodeDeployment(cmd); !errors.Is(err, errAgentDeploymentOffline) {
		t.Fatalf("await disconnected agent: %v", err)
	}
}
