package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/sammwyy/startship/internal/metrics"
	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/store"
)

func TestCanaryTrafficAndLifecycle(t *testing.T) {
	f := newRBACFixture(t)
	a := f.a
	p, err := a.store.Get(f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var env store.Environment
	if err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		env, err = tx.ProductionEnvironment(p.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	app := Record{ID: "app", Kind: "apps", Owner: p.Owner, Parent: p.ID, ProjectID: p.ID, Active: "stable-output", Port: 80}
	save := func(r Record) {
		t.Helper()
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	p.Active = "stable"
	save(p)
	save(app)
	seedCoverage(t, a, f.workspace.ID, "canary.test", false)
	seedClaimedRoute(t, a, Record{ID: "canary-route", Kind: "routes", Owner: p.Owner, Parent: p.ID, ProjectID: p.ID, AppID: app.ID, Host: "canary.test", PathPrefix: "/"})
	output := func(id string, stable bool) Record {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
		job := Record{ID: id, Kind: "releases", ProjectID: p.ID, ContainerReleases: []string{id + "-output"}, Status: "activating"}
		d := Record{ID: id + "-output", Kind: "deployments", AppID: app.ID, Port: 80, StaticDir: dir, Status: "ready"}
		if stable {
			job.Status, d.Status = "running", "running"
		}
		save(job)
		save(d)
		seedProjectOutput(t, a, p.ID, "", id, d.ID, "", stable)
		return job
	}
	output("stable", true)
	candidate := output("candidate", false)
	reserve := func(job Record) {
		t.Helper()
		if err := a.store.Tx(func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE environment_deployments SET snapshot='{"strategy":"standard"}' WHERE id='stable'`); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE environment_deployments SET trigger='canary' WHERE id=?", job.ID); err != nil {
				return err
			}
			return a.reserveCanary(tx, env, job, canaryPolicy{HeaderOverride: true})
		}); err != nil {
			t.Fatal(err)
		}
		if err := a.stageCanary(job, job.ContainerReleases); err != nil {
			t.Fatal(err)
		}
	}
	reserve(candidate)

	request := func(override string) string {
		t.Helper()
		r := httptest.NewRequest("GET", "http://canary.test/", nil)
		r.Header.Set("X-Startship-Release", override)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("edge status %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	_, token := liveTestSession(t, a, f.rootID)
	srv := httptest.NewServer(f.h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {"startship_session=" + token}, "Origin": {srv.URL}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if err := wsjson.Write(ctx, conn, liveSub{Type: "subscribe", ID: "rollout", Topic: "canary", ProjectID: p.ID, EnvironmentID: env.ID}); err != nil {
		t.Fatal(err)
	}
	readSnapshot := func() canaryStatus {
		t.Helper()
		for {
			var event struct {
				Type  string
				Error string
				Data  canaryStatus
			}
			if err := wsjson.Read(ctx, conn, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == "error" {
				t.Fatal(event.Error)
			}
			if event.Type == "snapshot" {
				return event.Data
			}
		}
	}
	initial := readSnapshot()
	if initial.StableID != "stable" || initial.Rollout == nil || initial.Rollout.ID != "candidate" {
		t.Fatalf("initial rollout: %+v", initial)
	}
	if got := request(""); got != "stable" {
		t.Fatalf("default = %q", got)
	}
	if got := request("canary"); got != "candidate" {
		t.Fatalf("QA override = %q", got)
	}
	for {
		update := readSnapshot()
		if update.Metrics != nil && update.Metrics.Stable.Requests == 1 && update.Metrics.Canary.Requests == 1 {
			if update.Metrics.Canary.P95 == nil {
				t.Fatal("missing p95")
			}
			break
		}
	}
	path := fmt.Sprintf("projects/%s/environments/%s/canary", p.ID, env.ID)
	accountRequest(t, f.h, "GET", path, "", f.bob, 404)
	accountRequest(t, f.h, "PUT", path, `{"deployment_id":"candidate","policy":{"weight":101}}`, f.root, 400)
	accountRequest(t, f.h, "PUT", path, `{"deployment_id":"candidate","policy":{"weight":100}}`, f.root, 200)
	if got := request("stable"); got != "candidate" {
		t.Fatalf("100%% with override disabled = %q", got)
	}
	accountRequest(t, f.h, "POST", path+"/abort", `{"deployment_id":"old"}`, f.root, 409)
	accountRequest(t, f.h, "POST", path+"/abort", `{"deployment_id":"candidate"}`, f.root, 200)
	if got := request("canary"); got != "stable" {
		t.Fatalf("after abort = %q", got)
	}
	if _, err := readCanary(a.store.DB, env.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("rollout survived abort", err)
	}
	reserve(output("unhealthy", false))
	started := decodeBody[canaryStatus](t, accountRequest(t, f.h, "GET", path, "", f.root, 200).Body.Bytes())
	if started.Rollout == nil || started.Rollout.ID != "unhealthy" || started.LastOutcome != "" {
		t.Fatalf("new canary did not clear the previous outcome: %+v", started)
	}
	accountRequest(t, f.h, "PUT", path, `{"deployment_id":"unhealthy","policy":{"weight":15,"guardrail":{"error_rate":25,"min_requests":2}}}`, f.root, 200)
	for range 2 {
		a.observeCanary(router.Traffic{
			CanaryRollout: "unhealthy", CanaryVariant: true, CanaryEnvironment: env.ID,
			ProjectID: p.ID, Status: http.StatusServiceUnavailable, Duration: 3 * time.Millisecond,
		})
	}
	for {
		if update := readSnapshot(); update.LastOutcome == "canary_guardrail" {
			if update.Rollout != nil || update.StableID != "stable" {
				t.Fatalf("guardrail state: %+v", update)
			}
			break
		}
	}
	if got := request("canary"); got != "stable" {
		t.Fatalf("after auto-rollback = %q", got)
	}
	rollback := output("rollback", false)
	if _, err := a.store.DB.Exec(`UPDATE environment_deployments SET trigger='rollback', snapshot='{"strategy":"standard"}' WHERE id=?`, rollback.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.activateProject(p.ID, rollback.ID, []Record{app}, rollback.ContainerReleases); err != nil {
		t.Fatal(err)
	}
	for {
		if update := readSnapshot(); update.StableID == rollback.ID {
			if update.LastOutcome != "" {
				t.Fatalf("previous outcome after ordinary rollback: %q", update.LastOutcome)
			}
			break
		}
	}
	reserve(output("next", false))
	accountRequest(t, f.h, "POST", path+"/promote", `{"deployment_id":"next"}`, f.root, 200)
	if got := request("stable"); got != "next" {
		t.Fatalf("after promotion = %q", got)
	}
}

func TestCanaryGuardrailThreshold(t *testing.T) {
	var c canaryCounter
	guard := &canaryGuardrail{ErrorRate: 50, MinRequests: 4}
	for i := range 5 {
		c.latency.Add(metrics.Latency, float64(i+1))
		if i != 3 && i != 2 {
			c.errors++
		}
		if got := c.tripped(guard); got != (i == 4) {
			t.Fatalf("guardrail tripped=%v after %d requests and %d errors", got, i+1, c.errors)
		}
	}
}
