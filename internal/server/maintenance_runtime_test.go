package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMaintenancePausesCronAndStopsContainers(t *testing.T) {
	dir := t.TempDir()
	trace := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$1 $2\" >> \"$TRACE\"\ncase \"$1\" in\ninspect) echo 127.0.0.1;;\nstart|stop) exit 0;;\n*) exit 1;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TRACE", trace)
	calls := func() string {
		b, _ := os.ReadFile(trace)
		return string(b)
	}

	f := newRBACFixture(t)
	project, app := seedCronActiveRelease(t, f.a, f.project.ID)
	dep, err := f.a.store.Get(app.Active)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer upstream.Close()
	_, portString, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	port, _ := strconv.Atoi(portString)
	if err := f.a.store.Update(dep.ID, func(r *Record) { r.Container, r.Port, r.IP = "web-1", port, "192.0.2.1" }); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	runs := 0
	f.a.cron.run = func(ctx context.Context, req cronExecRequest, out io.Writer) (int, error) {
		mu.Lock()
		runs++
		mu.Unlock()
		return 0, nil
	}
	res := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron", map[string]any{
		"name": "Every minute", "schedule": "* * * * *", "command": "echo hi",
	})
	if res.Code != 201 {
		t.Fatalf("create cron: %d %s", res.Code, res.Body.String())
	}

	base := "projects/" + project.ID + "/environments"
	envs := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", base, "", f.alice, 200).Body.Bytes())
	maintPath := base + "/" + envs[0].ID + "/maintenance"

	on := decodeBody[maintenanceResponse](t, accountRequest(t, f.h, "PUT", maintPath,
		`{"enabled":true,"pause_cron":true,"stop_containers":true}`, f.alice, 200).Body.Bytes())
	if !on.Maintenance.PauseCron || !on.Maintenance.StopContainers || on.ContainersStopped != 1 || on.RuntimeError != "" {
		t.Fatalf("enable: %+v", on)
	}
	if d, _ := f.a.store.Get(dep.ID); !d.MaintenanceStopped || d.Status != "running" {
		t.Fatalf("deployment after stop: %+v", d)
	}
	if !strings.Contains(calls(), "stop web-1\n") {
		t.Fatalf("docker calls = %q", calls())
	}
	status := decodeBody[maintenanceResponse](t, accountRequest(t, f.h, "GET", maintPath, "", f.alice, 200).Body.Bytes())
	if status.ContainersStopped != 1 {
		t.Fatalf("status: %+v", status)
	}

	// Restart reconciliation keeps maintenance-stopped containers and must not mark them failed.
	f.a.restore()
	if d, _ := f.a.store.Get(dep.ID); d.Status != "running" || !d.MaintenanceStopped {
		t.Fatalf("deployment after restore: %+v", d)
	}

	f.a.tickCron(context.Background(), time.Now())
	snap := decodeBody[CronSnapshot](t, cronReq(t, f.h, f.root, "GET", "/api/projects/"+project.ID+"/cron", nil).Body.Bytes())
	if !snap.PausedByMaintenance {
		t.Fatalf("cron snapshot not paused: %+v", snap)
	}
	mu.Lock()
	if runs != 0 {
		t.Fatalf("scheduled run executed during maintenance: %d", runs)
	}
	mu.Unlock()

	// A release activated during maintenance is stopped too; the old marker is dropped.
	dep2, _ := f.a.store.Get(dep.ID)
	dep2.ID, dep2.Container, dep2.MaintenanceStopped = randomID(), "web-2", false
	if err := f.a.store.Save(dep2); err != nil {
		t.Fatal(err)
	}
	if err := f.a.store.Update(dep.ID, func(r *Record) { r.Status = "superseded" }); err != nil {
		t.Fatal(err)
	}
	if err := f.a.store.Update(app.ID, func(r *Record) { r.Active = dep2.ID }); err != nil {
		t.Fatal(err)
	}
	f.a.maintenanceAfterActivate(project.ID, "")
	if !strings.Contains(calls(), "stop web-2\n") {
		t.Fatalf("docker calls = %q", calls())
	}
	if d, _ := f.a.store.Get(dep.ID); d.MaintenanceStopped {
		t.Fatal("superseded deployment kept its maintenance marker")
	}
	if got := decodeBody[maintenanceResponse](t, accountRequest(t, f.h, "GET", maintPath, "", f.alice, 200).Body.Bytes()); got.ContainersStopped != 1 {
		t.Fatalf("stopped after redeploy: %+v", got)
	}
	dep = dep2

	// Waking a sleeping production project is refused while containers are stopped.
	if err := f.a.store.Update(project.ID, func(r *Record) { r.Sleeping = true }); err != nil {
		t.Fatal(err)
	}
	if err := f.a.wakeProject(context.Background(), project.ID); err != errMaintenanceStopped {
		t.Fatalf("wake during maintenance: %v", err)
	}
	if err := f.a.store.Update(project.ID, func(r *Record) { r.Sleeping = false }); err != nil {
		t.Fatal(err)
	}

	off := decodeBody[maintenanceResponse](t, accountRequest(t, f.h, "PUT", maintPath, `{"enabled":false}`, f.alice, 200).Body.Bytes())
	if off.Maintenance.Enabled || !off.Maintenance.StopContainers || off.ContainersStopped != 0 || off.RuntimeError != "" {
		t.Fatalf("disable: %+v", off)
	}
	d, _ := f.a.store.Get(dep.ID)
	if d.MaintenanceStopped || d.Status != "running" || d.IP != "127.0.0.1" {
		t.Fatalf("deployment after resume: %+v", d)
	}
	if !strings.Contains(calls(), "start web-2\n") {
		t.Fatalf("docker calls = %q", calls())
	}
	f.a.cron.lastMin = nil
	f.a.tickCron(context.Background(), time.Now())
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := runs
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduled job did not resume after maintenance")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestMaintenancePauseCronRequiresProduction(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	staging := decodeBody[environmentRead](t, accountRequest(t, f.h, "POST", base, `{"name":"Staging"}`, f.alice, 200).Body.Bytes())
	w := accountRequest(t, f.h, "PUT", fmt.Sprintf("%s/%s/maintenance", base, staging.ID), `{"enabled":true,"pause_cron":true}`, f.alice, 400)
	if !strings.Contains(w.Body.String(), "Production") {
		t.Fatalf("body = %s", w.Body.String())
	}
	accountRequest(t, f.h, "PUT", fmt.Sprintf("%s/%s/maintenance", base, staging.ID), `{"enabled":true,"stop_containers":true}`, f.alice, 200)
}
