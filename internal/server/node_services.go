package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/catalog"
	"github.com/sammwyy/startship/internal/store"
)

func checkRemoteServiceDefinition(s Service) error {
	engine, ok := catalog.Lookup(s.Engine)
	if !ok || s.Definition == nil || !reflect.DeepEqual(*s.Definition, engine) ||
		engine.ID == "kafka" && s.ExternalPort != 0 {
		return errors.New("agent services require a built-in engine definition and supported port settings")
	}
	return nil
}

func checkServiceNode(tx *store.Tx, node store.Node, workspace string, allowDrain bool) error {
	allowed, err := tx.NodeAvailableToWorkspace(node.ID, workspace)
	if err != nil {
		return err
	}
	if !allowed {
		return store.ErrInvalidScope
	}
	cutoff := time.Now().Add(-nodeStaleAfter).Unix()
	if node.Kind != "agent" || !agent.Compatible(node.Protocol) || node.LastSeen < cutoff ||
		(node.State != "ready" && !(allowDrain && node.State == "draining")) {
		return store.ErrConflict
	}
	var capable bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_inventory i WHERE i.node_id=? AND i.node_generation=?
		AND i.observed_at>=? AND i.services=1 AND json_extract(?,'$.docker')='1')`,
		node.ID, node.Generation, cutoff, string(node.Capabilities)).Scan(&capable); err != nil {
		return err
	}
	if !capable {
		return store.ErrConflict
	}
	return nil
}

func reserveAgentResource(tx *store.Tx, kind, id, workspace, node string) error {
	_, err := tx.Exec(`INSERT INTO workload_placements(id,workspace_id,target_kind,target_id,node_id,generation,state)
		VALUES(?,?,?,?,?,1,'reserved')`, store.RandomID(), workspace, kind, id, node)
	return err
}

func (a *Server) createRemoteService(s Service, v Volume) error {
	if !a.agents.available() {
		return store.ErrConflict
	}
	if err := checkRemoteServiceDefinition(s); err != nil {
		return err
	}
	if (s.Definition.DataPath != "") != (s.VolumeID != "") || s.VolumeID != v.ID ||
		v.ID != "" && (v.NodeID != s.NodeID || v.WorkspaceID != s.WorkspaceID || v.ServiceID != s.ID) {
		return store.ErrInvalidScope
	}
	sraw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	vraw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	err = a.store.Tx(func(tx *store.Tx) error {
		node, err := tx.Node(s.NodeID)
		if err != nil {
			return err
		}
		if err := checkServiceNode(tx, node, s.WorkspaceID, false); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO services VALUES(?,?,?)", s.ID, s.WorkspaceID, string(sraw)); err != nil {
			return err
		}
		if err := reserveAgentResource(tx, "service", s.ID, s.WorkspaceID, s.NodeID); err != nil {
			return err
		}
		if v.ID != "" {
			if _, err := tx.Exec("INSERT INTO volumes VALUES(?,?,?)", v.ID, v.WorkspaceID, string(vraw)); err != nil {
				return err
			}
			if err := reserveAgentResource(tx, "volume", v.ID, v.WorkspaceID, v.NodeID); err != nil {
				return err
			}
		}
		return tx.SetPlacementPolicy(store.PlacementPolicy{WorkspaceID: s.WorkspaceID, TargetKind: "service",
			TargetID: s.ID, PreferredNodeID: s.NodeID, Selector: json.RawMessage("{}"), Requirements: json.RawMessage("{}")})
	})
	if err == nil {
		a.store.Notify(Record{Kind: "services", ID: s.ID, WorkspaceID: s.WorkspaceID})
		if v.ID != "" {
			a.store.Notify(Record{Kind: "volumes", ID: v.ID, WorkspaceID: s.WorkspaceID})
		}
	}
	return err
}

func (a *Server) enqueueRemoteService(s Service, action string) (agent.Command, error) {
	if !a.agents.available() {
		return agent.Command{}, store.ErrConflict
	}
	if action == "recreate" {
		if err := checkRemoteServiceDefinition(s); err != nil {
			return agent.Command{}, err
		}
	}
	c := agent.Command{ID: store.RandomID(), Operation: "service", DeploymentID: s.ID, WorkspaceID: s.WorkspaceID,
		Deadline: time.Now().Add(4 * time.Minute).Unix(), Service: &agent.ServiceCommand{Action: action}}
	if action == "recreate" {
		c.Service.Engine, c.Service.Version, c.Service.ExternalPort, c.Service.Config = s.Engine, s.Version, s.ExternalPort, s.Config
	}
	var payloadStored bool
	err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.WorkloadPlacement("service", s.ID)
		if err != nil {
			return err
		}
		if p.NodeID != s.NodeID || p.WorkspaceID != s.WorkspaceID {
			return store.ErrInvalidScope
		}
		node, err := tx.Node(s.NodeID)
		if err != nil {
			return err
		}
		if err := checkServiceNode(tx, node, s.WorkspaceID, serviceMaintenance(action)); err != nil {
			return err
		}
		c.Generation = p.Generation
		if s.VolumeID != "" && action == "recreate" {
			v, err := tx.WorkloadPlacement("volume", s.VolumeID)
			if err != nil {
				return err
			}
			if v.NodeID != p.NodeID || v.WorkspaceID != p.WorkspaceID || (v.State != "reserved" && v.State != "assigned") {
				return store.ErrInvalidScope
			}
			c.Service.VolumeID, c.Service.VolumeGeneration, c.Service.CreateVolume = s.VolumeID, v.Generation, v.State == "reserved"
		}
		a.agents.payloads.Store(c.ID, c)
		payloadStored = true
		durable := *c.Service
		durable.Config = nil
		safe := c
		safe.Service = &durable
		return enqueueNodeCommand(tx, node, p, safe)
	})
	if err != nil && payloadStored {
		a.agents.payloads.Delete(c.ID)
	}
	return c, err
}

func (a *Server) remoteServiceOperation(ctx context.Context, s Service, action string) error {
	cmd, err := a.enqueueRemoteService(s, action)
	if err != nil {
		return err
	}
	defer a.agents.payloads.Delete(cmd.ID)
	return a.awaitRemoteOperation(ctx, cmd)
}

func (a *Server) awaitRemoteOperation(ctx context.Context, cmd agent.Command) error {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for time.Now().Unix() < cmd.Deadline {
		var c store.NodeCommand
		if err := a.store.Tx(func(tx *store.Tx) error {
			var err error
			c, err = tx.NodeCommand(cmd.ID)
			return err
		}); err != nil {
			return err
		}
		if c.State == "completed" {
			return nil
		}
		if c.State == "failed" {
			var result agent.Result
			if err := json.Unmarshal([]byte(c.Result.String), &result); err != nil {
				return err
			}
			return fmt.Errorf("agent operation failed: %s", result.Code)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return context.DeadlineExceeded
}

func (a *Server) deleteRemoteService(s Service) error {
	if err := a.forgetServiceBackups(s.WorkspaceID, s.ID); err != nil {
		return err
	}
	if err := a.remoteServiceOperation(context.Background(), s, "remove"); err != nil {
		return err
	}
	if err := a.store.Tx(func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM placement_policies WHERE workspace_id=? AND target_kind='service' AND target_id=?`, s.WorkspaceID, s.ID); err != nil {
			return err
		}
		if s.VolumeID != "" {
			if _, err := tx.Exec(`UPDATE volumes SET body=json_set(body,'$.service_id','') WHERE id=? AND workspace_id=?`, s.VolumeID, s.WorkspaceID); err != nil {
				return err
			}
		}
		_, err := tx.Exec("DELETE FROM services WHERE id=? AND workspace_id=?", s.ID, s.WorkspaceID)
		return err
	}); err != nil {
		return err
	}
	a.store.Notify(Record{Kind: "services", ID: s.ID, WorkspaceID: s.WorkspaceID})
	if s.VolumeID != "" {
		a.store.Notify(Record{Kind: "volumes", ID: s.VolumeID, WorkspaceID: s.WorkspaceID})
	}
	return nil
}

func (a *Server) remoteServiceAction(s Service, action string) error {
	if (action == "start" || action == "restart") && s.Container == "" {
		action = "recreate"
	}
	err := a.remoteServiceOperation(context.Background(), s, action)
	switch {
	case err != nil:
		s.Status, s.LastError = "failed", "Agent service operation failed; verify the pinned node and retry."
	case action == "stop":
		s.Status, s.LastError = "stopped", ""
	default:
		s.Status, s.LastError, s.Container = "running", "", s.ID
	}
	if saveErr := a.saveService(s); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	return err
}

func recheckServiceCommand(tx *store.Tx, node store.Node, p store.WorkloadPlacement, c agent.Command) error {
	if c.Service == nil || c.Service.VolumeID != "" && c.Service.Action != "recreate" {
		return store.ErrInvalidScope
	}
	if err := checkServiceNode(tx, node, p.WorkspaceID, serviceMaintenance(c.Service.Action)); err != nil {
		return err
	}
	if c.Service.VolumeID != "" {
		v, err := tx.WorkloadPlacement("volume", c.Service.VolumeID)
		if err != nil {
			return err
		}
		var attached bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM volumes WHERE id=? AND workspace_id=?
			AND json_extract(body,'$.service_id')=?)`, v.TargetID, p.WorkspaceID, p.TargetID).Scan(&attached); err != nil {
			return err
		}
		if !attached || v.WorkspaceID != p.WorkspaceID || v.NodeID != p.NodeID || v.Generation != c.Service.VolumeGeneration ||
			(v.State != "reserved" && v.State != "assigned") || c.Service.CreateVolume != (v.State == "reserved") {
			return store.ErrInvalidScope
		}
	}
	return nil
}

func serviceMaintenance(action string) bool {
	return action == "stop" || action == "remove" || action == "detach"
}

func observeServiceCommand(tx *store.Tx, p store.WorkloadPlacement, c agent.Command) error {
	if c.Service.Action == "remove" {
		return tx.SetPlacementState(p.ID, p.State, "released")
	}
	if c.Service.Action != "recreate" {
		return nil
	}
	if p.State == "reserved" {
		if err := tx.SetPlacementState(p.ID, "reserved", "assigned"); err != nil {
			return err
		}
	}
	if c.Service.VolumeID != "" {
		v, err := tx.WorkloadPlacement("volume", c.Service.VolumeID)
		if err != nil {
			return err
		}
		if v.NodeID != p.NodeID || v.WorkspaceID != p.WorkspaceID || v.Generation != c.Service.VolumeGeneration {
			return store.ErrInvalidScope
		}
		if v.State == "reserved" {
			return tx.SetPlacementState(v.ID, "reserved", "assigned")
		}
	}
	return nil
}

func isRemotePlacementError(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrInvalidScope)
}
