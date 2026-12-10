package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

const containerOOMKilled = "container.oom_killed"

type containerExit struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		OOMKilled  bool   `json:"OOMKilled"`
		ExitCode   int    `json:"ExitCode"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
	HostConfig struct {
		Memory int64 `json:"Memory"`
	} `json:"HostConfig"`
}

var inspectContainerExit = func(ctx context.Context, id string) (containerExit, error) {
	var c containerExit
	out, err := exec.CommandContext(ctx, "docker", "container", "inspect", "--format", "{{json .}}", id).Output()
	if err == nil {
		err = json.Unmarshal(out, &c)
	}
	return c, err
}

// containerEvent is the subset of a `docker events` JSON line the guard uses.
type containerEvent struct {
	Action string `json:"Action"`
	Actor  struct {
		ID         string            `json:"ID"`
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
	TimeNano int64 `json:"timeNano"`
}

type oomGuard struct {
	mu     sync.Mutex
	recent map[string]time.Time
}

// watchContainerOOM follows Docker's container events and records every
// Startship container the kernel OOM killer stops.
func (a *Server) watchContainerOOM(ctx context.Context) {
	a.reconcileContainerOOM(ctx)
	for ctx.Err() == nil {
		if err := a.followContainerEvents(ctx); err != nil && ctx.Err() == nil {
			log.Printf("container OOM watch: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (a *Server) followContainerEvents(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "docker", "events", "--format", "{{json .}}",
		"--filter", "type=container", "--filter", "event=oom", "--filter", "event=die")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		var event containerEvent
		if json.Unmarshal(scanner.Bytes(), &event) == nil {
			a.handleContainerEvent(ctx, event)
		}
	}
	return cmd.Wait()
}

func (a *Server) handleContainerEvent(ctx context.Context, event containerEvent) {
	id := event.Actor.ID
	if id == "" {
		return
	}
	a.oom.mu.Lock()
	if a.oom.recent == nil {
		a.oom.recent = map[string]time.Time{}
	}
	if event.Action == "oom" {
		a.oom.recent[id] = time.Now()
		a.oom.mu.Unlock()
		return
	}
	sawOOM := time.Since(a.oom.recent[id]) < time.Minute
	delete(a.oom.recent, id)
	a.oom.mu.Unlock()
	inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := inspectContainerExit(inspectCtx, id)
	if err != nil {
		return
	}
	// A restart policy can start the container again before inspect, which
	// resets OOMKilled and ExitCode; the die event keeps the real exit.
	if !c.State.OOMKilled && sawOOM {
		c.State.OOMKilled = true
		if event.TimeNano > 0 {
			c.State.FinishedAt = time.Unix(0, event.TimeNano).UTC().Format(time.RFC3339Nano)
		}
	}
	if code, err := strconv.Atoi(event.Actor.Attributes["exitCode"]); err == nil {
		c.State.ExitCode = code
	}
	a.recordContainerExit(c)
}

// reconcileContainerOOM catches OOM kills that happened while Startship was down.
func (a *Server) reconcileContainerOOM(ctx context.Context) {
	for _, d := range a.store.List("deployments", "") {
		if d.Container == "" || d.Status != "running" && d.Status != "ready" {
			continue
		}
		inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, err := inspectContainerExit(inspectCtx, d.Container)
		cancel()
		if err == nil {
			a.recordContainerExit(c)
		}
	}
}

func (a *Server) recordContainerExit(c containerExit) {
	if !c.State.OOMKilled || c.State.FinishedAt == "" || strings.HasPrefix(c.State.FinishedAt, "0001-") {
		return
	}
	c.Name = strings.TrimPrefix(c.Name, "/")
	var deployment Record
	for _, d := range a.store.List("deployments", "") {
		if d.Container != "" && (d.Container == c.Name || d.Container == c.ID) {
			deployment = d
			break
		}
	}
	if deployment.ID == "" {
		return
	}
	project, err := a.store.Get(deployment.ProjectID)
	if err != nil || project.Kind != "projects" {
		return
	}
	environment := deployment.EnvironmentID
	if deployment.PreviewID != "" {
		environment = deployment.PreviewID
	}
	if environment == "" {
		if app, err := a.store.Get(deployment.AppID); err == nil && app.EnvironmentID != "" {
			environment = app.EnvironmentID
		} else {
			environment = a.productionEnvironment(project.ID)
		}
	}
	event := store.OOMEvent{ProjectID: project.ID, EnvironmentID: environment, AppID: deployment.AppID, DeploymentID: deployment.ID,
		Container: c.Name, ExitCode: c.State.ExitCode, MemoryLimitBytes: c.HostConfig.Memory, FinishedAt: c.State.FinishedAt,
		DetectedAt: time.Now().Unix()}
	inserted, err := a.store.RecordOOMEvent(event)
	if err != nil || !inserted {
		return
	}
	a.live.publish(liveEvent{changeKey: "oom:" + project.ID})
	name := deployment.Name
	if app, err := a.store.Get(deployment.AppID); err == nil && app.Name != "" {
		name = app.Name
	}
	if env, err := a.environmentName(project.ID, environment); err == nil && env != "" {
		name += " (" + env + ")"
	}
	message := fmt.Sprintf("%s: container %s was killed for running out of memory", project.Name, name)
	if c.HostConfig.Memory > 0 {
		message += fmt.Sprintf(" (limit %d MiB)", c.HostConfig.Memory>>20)
	}
	go a.dispatchProjectNotification(project, containerOOMKilled, message, time.Now().UTC())
}

func (a *Server) environmentName(projectID, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	var name string
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(projectID, id)
		name = env.Name
		return err
	})
	return name, err
}

type oomView struct {
	Events []store.OOMEvent `json:"events"`
}

func (a *Server) oomView(x *access, project Record) (oomView, error) {
	events, err := a.store.OOMEvents(project.ID, 50)
	if err != nil {
		return oomView{}, err
	}
	allowed := map[string]bool{}
	visible := slices.DeleteFunc(events, func(e store.OOMEvent) bool {
		if e.EnvironmentID == "" {
			return false
		}
		ok, seen := allowed[e.EnvironmentID]
		if !seen {
			ok = x.environmentAllows(a.store.DB, project, e.EnvironmentID, "project.view")
			allowed[e.EnvironmentID] = ok
		}
		return !ok
	})
	return oomView{visible}, nil
}
