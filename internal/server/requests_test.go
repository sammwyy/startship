package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/sammwyy/startship/internal/router"
)

func TestRequestInspectorAPIAndLive(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	env := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", base, "", f.alice, 200).Body.Bytes())[0]
	path := base + "/" + env.ID + "/requests"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Set-Cookie", "sid=upstream-secret")
		fmt.Fprintf(w, "%s %s auth=%t body=%s", r.Method, r.URL.Path, r.Header.Get("Authorization") != "", body)
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	port, _ := strconv.Atoi(u.Port())
	seedCoverage(t, f.a, f.workspace.ID, "inspect.example.test", false)
	app := Record{ID: "app-inspect", Kind: "apps", Owner: f.aliceID, Parent: f.project.ID, ProjectID: f.project.ID, Name: "web", Port: port, Active: "dep-inspect"}
	dep := Record{ID: "dep-inspect", Kind: "deployments", Parent: app.ID, ProjectID: f.project.ID, AppID: app.ID, Status: "running", IP: u.Hostname()}
	for _, rec := range []Record{app, dep} {
		if err := f.a.store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	accountRequest(t, f.h, "POST", "routes",
		fmt.Sprintf(`{"project_id":%q,"container_id":%q,"host":"inspect.example.test","path_prefix":"/","port":%d}`, f.project.ID, app.ID, port), f.root, 200)
	public := func(method, target, body string) {
		t.Helper()
		req := httptest.NewRequest(method, "http://inspect.example.test"+target, strings.NewReader(body))
		req.RemoteAddr = "198.51.100.20:5555"
		req.Header.Set("Authorization", "Bearer public-secret")
		req.Header.Set("Content-Type", "text/plain")
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}

	public("GET", "/ignored", "")
	initial := decodeBody[requestsSnapshot](t, accountRequest(t, f.h, "GET", path, "", f.alice, 200).Body.Bytes())
	if initial.Enabled || len(initial.Requests) != 0 || !initial.CanManage || !initial.CanReplay || initial.Capacity != router.InspectorCapacity {
		t.Fatalf("initial %+v", initial)
	}

	accountRequest(t, f.h, "GET", path, "", f.bob, 404)
	f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)
	viewer := decodeBody[requestsSnapshot](t, accountRequest(t, f.h, "GET", path, "", f.bob, 200).Body.Bytes())
	if viewer.CanManage || viewer.CanReplay {
		t.Fatalf("member rights %+v", viewer)
	}
	accountRequest(t, f.h, "PUT", path, `{"enabled":true}`, f.bob, 403)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv := httptest.NewServer(f.h)
	defer srv.Close()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{f.bob.Name + "=" + f.bob.Value}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	read := func() map[string]any {
		t.Helper()
		var m map[string]any
		if err := wsjson.Read(ctx, c, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := read(); m["type"] != "ready" {
		t.Fatal(m)
	}
	if err := wsjson.Write(ctx, c, map[string]any{"type": "subscribe", "id": "r", "topic": "requests", "project_id": f.project.ID, "environment_id": env.ID}); err != nil {
		t.Fatal(err)
	}
	if m := read(); m["type"] != "snapshot" || m["data"].(map[string]any)["enabled"] != false {
		t.Fatal(m)
	}

	enabled := decodeBody[requestsSnapshot](t, accountRequest(t, f.h, "PUT", path, `{"enabled":true,"capture_bodies":true}`, f.alice, 200).Body.Bytes())
	if !enabled.Enabled || !enabled.CaptureBodies {
		t.Fatalf("enabled %+v", enabled)
	}
	if m := read(); m["type"] != "snapshot" || m["data"].(map[string]any)["capture_bodies"] != true {
		t.Fatal(m)
	}
	public("POST", "/orders?api_key=query-secret&page=1", "hello")
	m := read()
	if m["type"] != "append" {
		t.Fatal(m)
	}
	appended := m["data"].([]any)
	if len(appended) != 1 || appended[0].(map[string]any)["path"] != "/orders" || strings.Contains(fmt.Sprint(m), "secret") {
		t.Fatal(m)
	}
	id := appended[0].(map[string]any)["id"].(string)

	detail := decodeBody[map[string]any](t, accountRequest(t, f.h, "GET", path+"/"+id, "", f.bob, 200).Body.Bytes())
	if dump := fmt.Sprint(detail); strings.Contains(dump, "public-secret") || strings.Contains(dump, "query-secret") || strings.Contains(dump, "upstream-secret") {
		t.Fatal(dump)
	}
	if curl := detail["curl"].(string); !strings.Contains(curl, "curl -X POST 'http://inspect.example.test/orders?api_key=%5Bredacted%5D&page=1'") || !strings.Contains(curl, "--data-raw 'hello'") {
		t.Fatal(curl)
	}
	accountRequest(t, f.h, "POST", path+"/"+id+"/replay", "", f.bob, 403)
	result := decodeBody[router.ReplayResult](t, accountRequest(t, f.h, "POST", path+"/"+id+"/replay", "", f.alice, 200).Body.Bytes())
	if result.Status != 200 || result.Body == nil || result.Body.Data != `POST /orders auth=false body=hello` || result.RequestID == "" {
		t.Fatalf("replay %+v", result)
	}
	if m := read(); m["type"] != "append" || m["data"].([]any)[0].(map[string]any)["replay_of"] != id {
		t.Fatal(m)
	}
	accountRequest(t, f.h, "GET", path+"/missing", "", f.alice, 404)
	accountRequest(t, f.h, "GET", base+"/missing/requests", "", f.alice, 404)

	accountRequest(t, f.h, "DELETE", path, "", f.alice, 200)
	if m := read(); m["type"] != "snapshot" || len(m["data"].(map[string]any)["requests"].([]any)) != 0 {
		t.Fatal(m)
	}
	var audits int
	if err := f.a.store.DB.QueryRow("SELECT count(*) FROM audit_log WHERE action LIKE 'environment.requests.%'").Scan(&audits); err != nil || audits != 3 {
		t.Fatal(audits, err)
	}
}
