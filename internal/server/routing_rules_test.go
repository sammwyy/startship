package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/sammwyy/startship/internal/router"
)

func TestRoutingRulesAPIAndLiveReload(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	call := func(method, path, body string, cookie *http.Cookie, status int) []byte {
		t.Helper()
		return accountRequest(t, f.h, method, path, body, cookie, status).Body.Bytes()
	}
	env := decodeBody[[]environmentRead](t, call("GET", base, "", f.alice, 200))[0]
	stage := decodeBody[environmentRead](t, call("POST", base, `{"name":"Staging"}`, f.root, 200))
	path := base + "/" + env.ID + "/routing-rules"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.URL.RequestURI())
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	port, _ := strconv.Atoi(u.Port())
	const host = "edge.example.test"
	seedCoverage(t, f.a, f.workspace.ID, host, false)
	app := Record{ID: "edge-app", Kind: "apps", Owner: f.aliceID, Parent: f.project.ID, ProjectID: f.project.ID, Name: "web", Port: port, Active: "edge-dep"}
	dep := Record{ID: "edge-dep", Kind: "deployments", Parent: app.ID, ProjectID: f.project.ID, AppID: app.ID, Status: "running", IP: u.Hostname()}
	for _, rec := range []Record{app, dep} {
		if err := f.a.store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	call("POST", "routes", fmt.Sprintf(`{"project_id":%q,"container_id":%q,"host":%q,"path_prefix":"/","port":%d}`, f.project.ID, app.ID, host, port), f.root, 200)
	public := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, httptest.NewRequest("GET", "http://"+host+path, nil))
		return w
	}
	if w := public("/old/post"); w.Code != 200 || w.Body.String() != "/old/post" {
		t.Fatalf("unconfigured route: %d %s", w.Code, w.Body.String())
	}
	call("GET", path, "", f.bob, 404)
	f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)
	initial := decodeBody[routingRulesView](t, call("GET", path, "", f.bob, 200))
	if initial.CanManage || initial.Rules == nil || len(initial.Rules) != 0 {
		t.Fatalf("initial rules: %+v", initial)
	}
	call("PUT", path, `{"rules":[]}`, f.bob, 403)
	call("PUT", path, `{"rules":[{"kind":"redirect","match":"exact","path":"/","target":"javascript:test","status":302}]}`, f.alice, 400)
	call("POST", path+"/test", `{"path":"https://invalid.test"}`, f.bob, 400)

	server := httptest.NewServer(f.h)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, server.URL+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {f.bob.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	read := func(kind string) routingRulesView {
		t.Helper()
		var event struct {
			Type string           `json:"type"`
			Data routingRulesView `json:"data"`
		}
		if err := wsjson.Read(ctx, conn, &event); err != nil || event.Type != kind {
			t.Fatalf("live event: %+v (%v)", event, err)
		}
		return event.Data
	}
	read("ready")
	if err := wsjson.Write(ctx, conn, map[string]string{"type": "subscribe", "id": "rules", "topic": "routing_rules", "project_id": f.project.ID, "environment_id": env.ID}); err != nil {
		t.Fatal(err)
	}
	if got := read("snapshot"); got.Version != initial.Version || got.CanManage {
		t.Fatalf("initial live view: %+v", got)
	}

	body := fmt.Sprintf(`{"version":%q,"rules":[
		{"kind":"redirect","match":"wildcard","path":"/old/*","target":"/new/$1","status":307,"preserve_query":true},
		{"kind":"header","match":"prefix","path":"/new","action":"set","name":"X-Edge","value":"yes"}
	]}`, initial.Version)
	saved := decodeBody[routingRulesView](t, call("PUT", path, body, f.alice, 200))
	if live := read("snapshot"); live.Version != saved.Version || len(live.Rules) != 2 || live.CanManage {
		t.Fatalf("updated live view: %+v", live)
	}
	if w := public("/old/post?a=1"); w.Code != 307 || w.Header().Get("Location") != "/new/post?a=1" {
		t.Fatalf("redirect not hot-reloaded: %d %v", w.Code, w.Header())
	}
	if w := public("/new/post"); w.Code != 200 || w.Header().Get("X-Edge") != "yes" {
		t.Fatalf("header not hot-reloaded: %d %v", w.Code, w.Header())
	}
	dry := decodeBody[router.RoutingResult](t, call("POST", path+"/test", `{"path":"/old/post?a=1","method":"GET"}`, f.bob, 200))
	if dry.Redirect == nil || dry.Redirect.Location != "/new/post?a=1" {
		t.Fatalf("dry run: %+v", dry)
	}
	if other := decodeBody[routingRulesView](t, call("GET", base+"/"+stage.ID+"/routing-rules", "", f.alice, 200)); len(other.Rules) != 0 {
		t.Fatalf("other environment was changed: %+v", other)
	}
	call("PUT", path, body, f.alice, 409)
	f.a.refresh()
	if w := public("/new/post"); w.Header().Get("X-Edge") != "yes" {
		t.Fatalf("refresh lost saved rules: %v", w.Header())
	}
	call("PUT", path, fmt.Sprintf(`{"version":%q,"rules":[]}`, saved.Version), f.alice, 200)
	if w := public("/old/post"); w.Code != 200 || w.Header().Get("Location") != "" {
		t.Fatalf("rules were not cleared: %d %v", w.Code, w.Header())
	}
	var changes int
	err = f.a.store.DB.QueryRow("SELECT COUNT(*) FROM audit_log WHERE action='environment.routing_rules.update' AND target=? AND workspace_id=?", env.ID, f.workspace.ID).Scan(&changes)
	if err != nil || changes != 2 {
		t.Fatalf("routing activity: %d (%v)", changes, err)
	}
}
