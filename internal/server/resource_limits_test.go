package server

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

func TestEnvironmentLimitsAPI(t *testing.T) {
	for _, name := range []string{"STARTSHIP_APP_MEMORY", "STARTSHIP_APP_CPUS", "STARTSHIP_APP_PIDS"} {
		t.Setenv(name, "")
	}
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	env := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", base, "", f.alice, 200).Body.Bytes())[0]
	path := base + "/" + env.ID + "/limits"

	got := decodeBody[environmentLimitsRead](t, accountRequest(t, f.h, "GET", path, "", f.alice, 200).Body.Bytes())
	if got.Limits != (store.EnvironmentLimits{}) || got.Defaults != (store.EnvironmentLimits{MemoryMB: 512, CPUs: 1, PidsLimit: 512}) {
		t.Fatalf("unset limits = %+v", got)
	}
	got = decodeBody[environmentLimitsRead](t, accountRequest(t, f.h, "PUT", path, `{"memory_mb":1024,"cpus":1.5}`, f.alice, 200).Body.Bytes())
	got = decodeBody[environmentLimitsRead](t, accountRequest(t, f.h, "PUT", path, `{"pids_limit":128}`, f.alice, 200).Body.Bytes())
	if got.Limits != (store.EnvironmentLimits{MemoryMB: 1024, CPUs: 1.5, PidsLimit: 128}) {
		t.Fatalf("merged limits = %+v", got.Limits)
	}
	if read := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", base, "", f.alice, 200).Body.Bytes())[0]; read.Limits != got.Limits {
		t.Fatalf("environment read limits = %+v", read.Limits)
	}
	for _, body := range []string{`{"pids_limit":8}`, `{"pids_limit":-1}`, `{"memory_mb":4}`, `{"cpus":2048}`} {
		accountRequest(t, f.h, "PUT", path, body, f.alice, 400)
	}
	accountRequest(t, f.h, "PUT", path, `{"cpus":2,"version":1}`, f.alice, 409)
	accountRequest(t, f.h, "PUT", path, `{"memory_mb":0}`, f.bob, 404)
	got = decodeBody[environmentLimitsRead](t, accountRequest(t, f.h, "PUT", path, `{"memory_mb":0}`, f.alice, 200).Body.Bytes())
	if got.Limits != (store.EnvironmentLimits{CPUs: 1.5, PidsLimit: 128}) {
		t.Fatalf("cleared memory = %+v", got.Limits)
	}
	got = decodeBody[environmentLimitsRead](t, accountRequest(t, f.h, "DELETE", path, "", f.alice, 200).Body.Bytes())
	if got.Limits != (store.EnvironmentLimits{}) {
		t.Fatalf("cleared limits = %+v", got.Limits)
	}
}

func TestDockerMemoryMB(t *testing.T) {
	for value, want := range map[string]int{"512m": 512, "1g": 1024, "1.5G": 1536, "268435456": 256, "2048k": 2, "": 0, "bad": 0} {
		if got := dockerMemoryMB(value); got != want {
			t.Errorf("dockerMemoryMB(%q) = %d, want %d", value, got, want)
		}
	}
}

func TestAppRunArgsEnvironmentPidsLimit(t *testing.T) {
	t.Setenv("STARTSHIP_APP_PIDS", "")
	args := appRunArgs(Record{Name: "api", Port: 8080, EnvironmentLimits: store.EnvironmentLimits{PidsLimit: 64}}, "net", false)
	if i := slices.Index(args, "--pids-limit"); i < 0 || args[i+1] != "64" {
		t.Fatalf("pids limit missing: %v", args)
	}
}

func TestContainerOOMRecordsEventAndNotifies(t *testing.T) {
	f := newRBACFixture(t)
	url, incoming := notificationReceiver(t)
	name, kind, enabled := "Ops", "webhook", true
	events := []string{containerOOMKilled}
	if _, _, err := f.a.mutateNotificationChannel(f.workspace.ID, nil, notificationPatch{Name: &name, Kind: &kind, URL: &url, Events: &events, Enabled: &enabled}, true, false, false); err != nil {
		t.Fatal(err)
	}
	env := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", "projects/"+f.project.ID+"/environments", "", f.alice, 200).Body.Bytes())[0]
	app := Record{ID: "app-oom", Kind: "apps", Owner: f.aliceID, Parent: f.project.ID, ProjectID: f.project.ID, Name: "worker", EnvironmentID: env.ID, Active: "dep-oom"}
	// Releases deployed before environments existed carry no environment ID.
	dep := Record{ID: "dep-oom", Kind: "deployments", Parent: app.ID, ProjectID: f.project.ID, AppID: app.ID, Status: "running", Container: "startship-worker-1"}
	for _, r := range []Record{app, dep} {
		if err := f.a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	exit := containerExit{ID: "abc", Name: "/startship-worker-1"}
	// The restart policy already started the container again: Docker reports
	// a clean state, so the guard relies on the oom and die events.
	exit.State.ExitCode, exit.State.FinishedAt, exit.HostConfig.Memory = 0, "2026-12-10T04:00:00Z", 64<<20
	original := inspectContainerExit
	inspectContainerExit = func(context.Context, string) (containerExit, error) { return exit, nil }
	t.Cleanup(func() { inspectContainerExit = original })
	event := func(action, exitCode string) containerEvent {
		var e containerEvent
		e.Action, e.Actor.ID, e.TimeNano = action, "abc", time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC).UnixNano()
		e.Actor.Attributes = map[string]string{"exitCode": exitCode}
		return e
	}

	f.a.handleContainerEvent(context.Background(), event("die", "1"))
	if got, _ := f.a.store.OOMEvents(f.project.ID, 10); len(got) != 0 {
		t.Fatalf("plain exit recorded as OOM: %+v", got)
	}
	f.a.handleContainerEvent(context.Background(), event("oom", ""))
	f.a.handleContainerEvent(context.Background(), event("die", "137"))
	f.a.handleContainerEvent(context.Background(), event("oom", ""))
	f.a.handleContainerEvent(context.Background(), event("die", "137"))
	got, err := f.a.store.OOMEvents(f.project.ID, 10)
	if err != nil || len(got) != 1 || got[0].DeploymentID != dep.ID || got[0].AppID != app.ID || got[0].EnvironmentID != env.ID ||
		got[0].Container != "startship-worker-1" || got[0].ExitCode != 137 || got[0].MemoryLimitBytes != 64<<20 ||
		got[0].FinishedAt != "2026-12-10T05:00:00Z" {
		t.Fatalf("oom events = %+v, %v", got, err)
	}
	select {
	case payload := <-incoming:
		if payload.Event != containerOOMKilled || payload.Message != "api: container worker (Production) was killed for running out of memory (limit 64 MiB)" {
			t.Fatalf("payload = %+v", payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("webhook was not delivered")
	}
	if _, _, _, why := f.a.liveData(context.Background(), f.bobID, &liveSub{Topic: "oom", ProjectID: f.project.ID}); why == "" {
		t.Fatal("bob can subscribe to another workspace's OOM events")
	}
	if view, err := f.a.oomView(f.a.access(f.aliceID), f.project); err != nil || len(view.Events) != 1 {
		t.Fatalf("alice sees %+v, %v", view, err)
	}
}
