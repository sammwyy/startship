package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func seedCronActiveRelease(t *testing.T, a *Server, projectID string) (Record, Record) {
	t.Helper()
	project, err := a.store.Get(projectID)
	if err != nil {
		t.Fatalf("get project: %v", err)
	}
	app := Record{
		ID:        randomID(),
		Kind:      "apps",
		Owner:     project.Owner,
		Parent:    project.ID,
		ProjectID: project.ID,
		Name:      "web",
		Port:      3000,
		Env:       map[string]string{"APP_ENV": "production"},
		Created:   time.Now().UTC(),
	}
	dep := Record{
		ID:        randomID(),
		Kind:      "deployments",
		Owner:     project.Owner,
		Parent:    app.ID,
		ProjectID: project.ID,
		AppID:     app.ID,
		Image:     "startship/" + app.ID + ":rel1",
		Status:    "running",
		Created:   time.Now().UTC(),
	}
	rel := Record{
		ID:                randomID(),
		Kind:              "releases",
		Owner:             project.Owner,
		Parent:            project.ID,
		ProjectID:         project.ID,
		Status:            "running",
		ContainerReleases: []string{dep.ID},
		Created:           time.Now().UTC(),
	}
	app.Active = dep.ID
	project.Active = rel.ID
	for _, r := range []Record{app, dep, rel, project} {
		if err := a.store.Save(r); err != nil {
			t.Fatalf("save %s: %v", r.Kind, err)
		}
	}
	return project, app
}

func cronReq(t *testing.T, h http.Handler, cookie *http.Cookie, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	req.AddCookie(cookie)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCronCRUDAndIsolationArgs(t *testing.T) {
	f := newRBACFixture(t)
	project, app := seedCronActiveRelease(t, f.a, f.project.ID)

	// Attach a volume, a workspace network, and a service connection to verify they propagate into cron containers.
	vol := Volume{ID: randomID(), WorkspaceID: f.workspace.ID, Name: "data", ProjectID: project.ID, MountPath: "/data"}
	if err := f.a.saveVolume(vol); err != nil {
		t.Fatal(err)
	}
	svc := Service{ID: randomID(), WorkspaceID: f.workspace.ID, Name: "cache", Engine: "redis", Status: "running"}
	if err := f.a.saveService(svc); err != nil {
		t.Fatal(err)
	}
	conn := Connection{
		ID:          randomID(),
		WorkspaceID: f.workspace.ID,
		From:        Endpoint{Kind: "project", ID: project.ID},
		To:          Endpoint{Kind: "service", ID: svc.ID},
		Alias:       "cache",
	}
	if err := f.a.saveConnection(conn); err != nil {
		t.Fatal(err)
	}
	wsNet := Network{
		ID:          randomID(),
		WorkspaceID: f.workspace.ID,
		Name:        "internal-mesh",
		Members:     []Endpoint{{Kind: "project", ID: project.ID}},
	}
	if err := f.a.saveNetwork(wsNet); err != nil {
		t.Fatal(err)
	}

	// Create invalid schedule -> 400
	bad := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron", map[string]any{
		"name":     "bad",
		"schedule": "not a cron",
		"command":  "echo hi",
	})
	if bad.Code != 400 {
		t.Fatalf("invalid schedule status = %d, want 400: %s", bad.Code, bad.Body.String())
	}

	// Create valid job -> 201
	created := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron", map[string]any{
		"name":     "Nightly cleanup",
		"schedule": "*/5 * * * *",
		"command":  "echo cleaning && ls /data",
	})
	if created.Code != 201 {
		t.Fatalf("create status = %d, want 201: %s", created.Code, created.Body.String())
	}
	var job CronJob
	if err := json.Unmarshal(created.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.ScheduleDescription != "Every 5 minutes" || job.NextRunAt == "" || !job.Enabled {
		t.Fatalf("unexpected created job: %+v", job)
	}

	// Verify isolation limits, env, connections, volumes, and network joins.
	args := f.a.cronCreateArgs(app, "startship-"+project.ID, "startship-cron-test", job, "run1", "startship/test:latest")
	wantFragments := []string{
		"--memory",
		"--cpus",
		"--pids-limit",
		"--cap-drop",
		"no-new-privileges",
		"--no-healthcheck",
		"APP_ENV=production",
		"CACHE_HOST=cache.local",
		volumeName(vol.ID) + ":/data",
		"--entrypoint",
		"/bin/sh",
	}
	for _, frag := range wantFragments {
		if !slices.Contains(args, frag) {
			t.Errorf("cronCreateArgs missing %q in %v", frag, args)
		}
	}
	joins := f.a.endpointJoins(Endpoint{"project", project.ID})
	joinNets := make([]string, 0, len(joins))
	for _, j := range joins {
		joinNets = append(joinNets, j.Network)
	}
	if !slices.Contains(joinNets, connectionNetwork(conn.ID)) {
		t.Errorf("joins missing connection network %s: %v", connectionNetwork(conn.ID), joinNets)
	}
	if !slices.Contains(joinNets, workspaceNetwork(wsNet.ID)) {
		t.Errorf("joins missing workspace network %s: %v", workspaceNetwork(wsNet.ID), joinNets)
	}

	// Toggle disable via PATCH
	patched := cronReq(t, f.h, f.root, "PATCH", "/api/projects/"+project.ID+"/cron/"+job.ID, map[string]any{
		"enabled": false,
	})
	if patched.Code != 200 {
		t.Fatalf("patch status = %d: %s", patched.Code, patched.Body.String())
	}
	var updated CronJob
	_ = json.Unmarshal(patched.Body.Bytes(), &updated)
	if updated.Enabled || updated.NextRunAt != "" {
		t.Fatalf("expected disabled job with empty next_run_at: %+v", updated)
	}

	// Delete job
	del := cronReq(t, f.h, f.root, "DELETE", "/api/projects/"+project.ID+"/cron/"+job.ID, nil)
	if del.Code != 200 {
		t.Fatalf("delete status = %d: %s", del.Code, del.Body.String())
	}
	list := cronReq(t, f.h, f.root, "GET", "/api/projects/"+project.ID+"/cron", nil)
	var snap CronSnapshot
	_ = json.Unmarshal(list.Body.Bytes(), &snap)
	if len(snap.Jobs) != 0 {
		t.Fatalf("expected 0 jobs after delete, got %d", len(snap.Jobs))
	}
}

func TestCronManualRunLiveLogsAndScheduler(t *testing.T) {
	f := newRBACFixture(t)
	project, _ := seedCronActiveRelease(t, f.a, f.project.ID)

	var mu sync.Mutex
	var executed []string
	gate := make(chan struct{})
	f.a.cron.run = func(ctx context.Context, req cronExecRequest, out io.Writer) (int, error) {
		mu.Lock()
		executed = append(executed, req.Job.Name+":"+req.RunID)
		mu.Unlock()
		_, _ = io.WriteString(out, "starting "+req.Job.Name+"\n")
		select {
		case <-gate:
		case <-ctx.Done():
			return -1, ctx.Err()
		}
		_, _ = io.WriteString(out, "finished ok\n")
		if strings.Contains(req.Job.Command, "fail") {
			return 2, nil
		}
		return 0, nil
	}

	// Create a job that runs every 5 minutes.
	res := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron", map[string]any{
		"name":     "Sync metrics",
		"schedule": "*/5 * * * *",
		"command":  "echo hello",
	})
	if res.Code != 201 {
		t.Fatalf("create: %d %s", res.Code, res.Body.String())
	}
	var job CronJob
	_ = json.Unmarshal(res.Body.Bytes(), &job)

	// Start WebSocket subscriber for cron topic.
	srv := httptest.NewServer(f.h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, srv.URL+"/api/live", &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {f.root.String()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	var ready map[string]any
	if err := wsjson.Read(ctx, ws, &ready); err != nil || ready["type"] != "ready" {
		t.Fatalf("ready: %v %v", ready, err)
	}
	if err := wsjson.Write(ctx, ws, liveSub{Type: "subscribe", ID: "c1", Topic: "cron", ProjectID: project.ID}); err != nil {
		t.Fatal(err)
	}
	var snapFrame struct {
		Type string       `json:"type"`
		Data CronSnapshot `json:"data"`
	}
	if err := wsjson.Read(ctx, ws, &snapFrame); err != nil || snapFrame.Type != "snapshot" || len(snapFrame.Data.Jobs) != 1 {
		t.Fatalf("initial cron snapshot: %+v, %v", snapFrame, err)
	}

	// Trigger manual run.
	runRes := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron/"+job.ID+"/run", nil)
	if runRes.Code != 202 {
		t.Fatalf("manual run status = %d: %s", runRes.Code, runRes.Body.String())
	}
	var run CronRun
	_ = json.Unmarshal(runRes.Body.Bytes(), &run)
	if run.Status != "running" || run.Trigger != "manual" {
		t.Fatalf("unexpected run: %+v", run)
	}

	// Concurrent manual trigger while running -> 409
	dup := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron/"+job.ID+"/run", nil)
	if dup.Code != 409 {
		t.Fatalf("concurrent run status = %d, want 409", dup.Code)
	}

	// Subscribe to cron_run_log and release gate so log chunks + final snapshot arrive.
	if err := wsjson.Write(ctx, ws, liveSub{Type: "subscribe", ID: "l1", Topic: "cron_run_log", ProjectID: project.ID, RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	close(gate)

	// Wait for run completion via HTTP GET run log endpoint and verify logs + exit code.
	deadline := time.Now().Add(4 * time.Second)
	var finalRun CronRun
	for time.Now().Before(deadline) {
		r := cronReq(t, f.h, f.root, "GET", "/api/projects/"+project.ID+"/cron/runs/"+run.ID, nil)
		if r.Code == 200 {
			_ = json.Unmarshal(r.Body.Bytes(), &finalRun)
			if finalRun.Status == "succeeded" {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalRun.Status != "succeeded" || finalRun.ExitCode == nil || *finalRun.ExitCode != 0 {
		t.Fatalf("expected succeeded run with exit 0, got %+v", finalRun)
	}
	if !strings.Contains(finalRun.Log, "starting Sync metrics") || !strings.Contains(finalRun.Log, "finished ok") {
		t.Fatalf("expected streamed logs, got %q", finalRun.Log)
	}

	// Scheduler tick at a matching minute triggers once and does not double-fire in the same minute.
	matchTime := time.Date(2026, 6, 15, 10, 5, 10, 0, time.UTC)
	f.a.tickCron(ctx, matchTime)
	f.a.tickCron(ctx, matchTime.Add(5*time.Second))

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(executed)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	count := len(executed)
	mu.Unlock()
	if count != 2 {
		t.Fatalf("expected 2 total runs (1 manual + 1 scheduled), got %d", count)
	}
}

func TestCronEdgeCasesTimeoutDisabledAndNonZeroExit(t *testing.T) {
	f := newRBACFixture(t)
	project, _ := seedCronActiveRelease(t, f.a, f.project.ID)

	// Invalid schedules, timezones, and timeouts must return 400.
	badPayloads := []map[string]any{
		{"name": "Bad expr", "schedule": "60 * * * *", "command": "echo hi"},
		{"name": "Bad tz", "schedule": "* * * * *", "command": "echo hi", "timezone": "Mars/Olympus"},
		{"name": "Too short timeout", "schedule": "* * * * *", "command": "echo hi", "timeout_seconds": 1},
		{"name": "Too long timeout", "schedule": "* * * * *", "command": "echo hi", "timeout_seconds": 999999},
	}
	for _, body := range badPayloads {
		rec := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %v, got %d: %s", body["name"], rec.Code, rec.Body.String())
		}
	}

	// Create a disabled job and verify scheduler ignores it and omits next_run.
	rec := cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron", map[string]any{
		"name":            "Disabled task",
		"schedule":        "* * * * *",
		"command":         "exit 42",
		"timeout_seconds": 10,
		"enabled":         false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create disabled job: %d %s", rec.Code, rec.Body.String())
	}
	var job CronJob
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.Enabled || job.NextRunAt != "" || job.NextRunHuman != "" {
		t.Fatalf("disabled job should have no next run, got %+v", job)
	}

	// Invalid PATCH schedule must return 400 and not corrupt the job.
	rec = cronReq(t, f.h, f.root, "PATCH", "/api/projects/"+project.ID+"/cron/"+job.ID, map[string]any{
		"schedule": "invalid cron",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid PATCH schedule, got %d", rec.Code)
	}

	var mode string
	f.a.cron.run = func(ctx context.Context, req cronExecRequest, out io.Writer) (int, error) {
		switch mode {
		case "nonzero":
			_, _ = io.WriteString(out, "something failed\n")
			return 42, nil
		case "timeout":
			_, _ = io.WriteString(out, "hanging...\n")
			return -1, context.DeadlineExceeded
		default:
			return 0, nil
		}
	}

	// tickCron must NOT trigger disabled jobs.
	f.a.tickCron(context.Background(), time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC))
	time.Sleep(50 * time.Millisecond)
	rec = cronReq(t, f.h, f.root, "GET", "/api/projects/"+project.ID+"/cron/"+job.ID+"/runs", nil)
	var runs []CronRun
	_ = json.Unmarshal(rec.Body.Bytes(), &runs)
	if len(runs) != 0 {
		t.Fatalf("disabled job should not be scheduled, got %d runs", len(runs))
	}

	// Manual run of disabled job with non-zero exit code -> failed + exit_code 42.
	mode = "nonzero"
	rec = cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron/"+job.ID+"/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("manual run failed: %d %s", rec.Code, rec.Body.String())
	}
	var run1 CronRun
	_ = json.Unmarshal(rec.Body.Bytes(), &run1)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := f.a.getCronRun(project.ID, run1.ID, true)
		if err == nil && got.Status != "running" {
			if got.Status != "failed" || got.ExitCode == nil || *got.ExitCode != 42 {
				t.Fatalf("expected failed exit_code=42, got %+v", got)
			}
			if !strings.Contains(got.Log, "something failed") {
				t.Fatalf("expected failure log, got %q", got.Log)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Manual run hitting timeout -> timed_out.
	mode = "timeout"
	rec = cronReq(t, f.h, f.root, "POST", "/api/projects/"+project.ID+"/cron/"+job.ID+"/run", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("timeout run failed: %d %s", rec.Code, rec.Body.String())
	}
	var run2 CronRun
	_ = json.Unmarshal(rec.Body.Bytes(), &run2)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := f.a.getCronRun(project.ID, run2.ID, true)
		if err == nil && got.Status != "running" {
			if got.Status != "timed_out" {
				t.Fatalf("expected timed_out, got %+v", got)
			}
			if !strings.Contains(got.Log, "hanging...") {
				t.Fatalf("expected partial log before timeout, got %q", got.Log)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
}
