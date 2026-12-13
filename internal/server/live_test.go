package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/sammwyy/startship/internal/server/deployment"
)

func liveTestSession(t *testing.T, a *Server, uid string) (sid, token string) {
	t.Helper()
	sid, token = randomID(), randomID()
	expiry := time.Now().Add(accessTTL).Unix()
	if _, err := a.store.DB.Exec("INSERT INTO sessions(id,user_id,expires,refresh_digest) VALUES(?,?,?,?)", sid, uid, expiry, digestToken(randomID())); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.DB.Exec("INSERT INTO session_access VALUES(?,?,?)", digestToken(token), sid, expiry); err != nil {
		t.Fatal(err)
	}
	return sid, token
}

func TestLiveStaleAccessCookie(t *testing.T) {
	a := testServer(t)
	srv := httptest.NewServer(a.api())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cookie := "startship_session=" + randomID()
	origin := srv.URL
	for _, tc := range []struct {
		name, cookie, origin string
		status               int
	}{
		{"stale cookie", cookie, origin, http.StatusSwitchingProtocols},
		{"no cookie", "", origin, http.StatusUnauthorized},
		{"can refresh", cookie + "; startship_refresh=" + randomID(), origin, http.StatusUnauthorized},
		{"cross-origin", cookie, "https://other.example", http.StatusForbidden},
		{"no origin", cookie, "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{}
			if tc.origin != "" {
				headers.Set("Origin", tc.origin)
			}
			if tc.cookie != "" {
				headers.Set("Cookie", tc.cookie)
			}
			c, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{HTTPHeader: headers})
			if c != nil {
				defer c.CloseNow()
			}
			if res == nil || res.StatusCode != tc.status {
				t.Fatalf("dial: %v (%v), want status %d", res, err, tc.status)
			}
			if tc.status == http.StatusSwitchingProtocols {
				if err != nil {
					t.Fatal(err)
				}
				if _, b, err := c.Read(ctx); websocket.CloseStatus(err) != 4401 {
					t.Fatalf("first read: %q, %v; want close code 4401 without a ready message", b, err)
				}
			} else if err == nil {
				t.Fatal("unauthenticated handshake succeeded")
			}
		})
	}
}

func TestLive(t *testing.T) {
	oldHost := engineHost
	engineHost = struct{ OS, Arch string }{"linux", "arm64"}
	t.Cleanup(func() { engineHost = oldHost })
	a := testServer(t)
	a.liveSessionInterval = 50 * time.Millisecond
	uid, err := a.createUser("alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	sid, token := liveTestSession(t, a, uid)
	p := Record{ID: randomID(), Kind: "projects", Owner: uid, Name: "project"}
	if err = a.store.Save(p); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.api())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dial := func(headers http.Header) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{HTTPHeader: headers})
	}
	if c, r, e := dial(nil); e == nil || r.StatusCode != 401 {
		if c != nil {
			c.CloseNow()
		}
		t.Fatalf("unauthenticated: %v %v", r, e)
	}
	headers := http.Header{"Cookie": []string{"startship_session=" + token}, "Origin": []string{"https://evil.test"}}
	if c, r, e := dial(headers); e == nil || r.StatusCode != 403 {
		if c != nil {
			c.CloseNow()
		}
		t.Fatalf("origin: %v %v", r, e)
	}
	headers.Del("Origin")
	c, _, err := dial(headers)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	read := func() map[string]any {
		t.Helper()
		_, b, e := c.Read(ctx)
		if e != nil {
			t.Fatal(e)
		}
		var m map[string]any
		if e = json.Unmarshal(b, &m); e != nil {
			t.Fatal(e)
		}
		return m
	}
	send := func(v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if e := c.Write(ctx, websocket.MessageText, b); e != nil {
			t.Fatal(e)
		}
	}
	if m := read(); m["type"] != "ready" || m["user_id"] != uid {
		t.Fatal(m)
	} else if m["unavailable_engines"].(map[string]any)["buildpacks"] != engineUnavailable("buildpacks") {
		t.Fatal(m)
	}
	send(map[string]any{"type": "subscribe", "id": "p", "topic": "project", "project_id": p.ID})
	if m := read(); m["type"] != "snapshot" {
		t.Fatal(m)
	}
	release := Record{ID: randomID(), Kind: "releases", Owner: uid, ProjectID: p.ID, Status: "building"}
	if err = a.store.Save(release); err != nil {
		t.Fatal(err)
	}
	if m := read(); m["type"] != "upsert" || m["kind"] != "release" {
		t.Fatal(m)
	}
	route := Record{ID: randomID(), Kind: "routes", Owner: uid, ProjectID: p.ID, Host: "test.local"}
	if err = a.store.Save(route); err != nil {
		t.Fatal(err)
	}
	if m := read(); m["type"] != "upsert" || m["kind"] != "route" {
		t.Fatal(m)
	}
	preview := Record{ID: randomID(), Kind: "previews", Owner: uid, ProjectID: p.ID, Branch: "feature", Addresses: []string{"http://feature--demo.localhost/"}}
	if err = a.store.Save(preview); err != nil {
		t.Fatal(err)
	}
	if m := read(); m["type"] != "upsert" || m["kind"] != "preview" {
		t.Fatal(m)
	}
	if err = a.store.Delete(preview); err != nil {
		t.Fatal(err)
	}
	if m := read(); m["type"] != "delete" || m["kind"] != "preview" || m["record_id"] != preview.ID {
		t.Fatal(m)
	}
	req, err := http.NewRequestWithContext(ctx, "DELETE", srv.URL+"/api/routes/"+route.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", "startship_session="+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	if m := read(); m["type"] != "delete" || m["kind"] != "route" || m["record_id"] != route.ID {
		t.Fatal(m)
	}
	for range 200 {
		release.Log += "text"
		if err = a.store.Save(release); err != nil {
			t.Fatal(err)
		}
	}
	// A barrier on the same socket proves log-only saves did not enqueue upserts.
	time.Sleep(200 * time.Millisecond)
	send(map[string]any{"type": "subscribe", "id": "l", "topic": "release_log", "release_id": release.ID})
	if m := read(); m["type"] != "snapshot" {
		t.Fatal(m)
	}
	logger := a.newDeploymentLog(release.ID, "", "secret")
	if _, err = logger.Write([]byte("secret message")); err != nil {
		t.Fatal(err)
	}
	if m := read(); m["type"] != "log" || m["data"] != "[REDACTED] message" {
		t.Fatal(m)
	}
	send(map[string]any{"type": "subscribe", "id": "l", "topic": "release_log", "release_id": release.ID})
	m := read()
	if m["type"] != "snapshot" {
		t.Fatal(m)
	}
	log := m["data"].(map[string]any)["log"].(string)
	if !strings.HasSuffix(log, "[REDACTED] message") {
		t.Fatal(log)
	}
	// Model a persisted chunk whose publication lost the race to the snapshot.
	a.live.publish(liveEvent{id: release.ID, text: "[REDACTED] message", end: len(log)})
	if _, err = logger.Write([]byte("next")); err != nil {
		t.Fatal(err)
	}
	if m := read(); m["type"] != "log" || m["data"] != "next" {
		t.Fatalf("duplicated snapshot log: %v", m)
	}
	c.SetReadLimit(4 * deployment.LogLimit)
	noisy := strings.Repeat("é", deployment.LogLimit/2+1)
	if _, err = logger.Write([]byte(noisy)); err != nil {
		t.Fatal(err)
	}
	tail := noisy[len(noisy)-deployment.LogLimit*3/4:]
	if m := read(); m["type"] != "log" || m["reset"] != true || m["data"] != tail {
		t.Fatal("live subscriber did not get the retained tail")
	}
	send(map[string]any{"type": "subscribe", "id": "l", "topic": "release_log", "release_id": release.ID})
	if m := read(); m["type"] != "snapshot" || m["data"].(map[string]any)["log"] != tail {
		t.Fatal("reconnected subscriber did not get the retained tail")
	}
	record, err := a.store.Get(release.ID)
	if err != nil {
		t.Fatal(err)
	}
	end := record.LogStart + len(tail)
	a.live.publish(liveEvent{id: release.ID, text: tail, end: end, reset: true})
	a.live.publish(liveEvent{id: release.ID, text: tail[len(tail)-2:] + "carry on", end: end + len("carry on")})
	if m := read(); m["type"] != "log" || m["reset"] != false || m["data"] != "carry on" {
		t.Fatalf("incorrect offset after truncation: %v", m)
	}
	send(map[string]any{"type": "unsubscribe", "id": "l"})
	send(map[string]any{"type": "unsubscribe", "id": "p"})
	send(map[string]any{"type": "subscribe", "id": "barrier", "topic": "unknown"})
	if m := read(); m["id"] != "barrier" || m["type"] != "error" || m["error"] != "invalid subscription" {
		t.Fatal(m)
	}
	release.Status = "running"
	if err = a.store.Save(release); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	send(map[string]any{"type": "subscribe", "id": "bad", "topic": "unknown"})
	if m := read(); m["type"] != "error" || m["error"] != "invalid subscription" {
		t.Fatal(m)
	}
	if _, err = a.store.DB.Exec("DELETE FROM sessions WHERE id=?", sid); err != nil {
		t.Fatal(err)
	}
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != 4401 {
		t.Fatalf("close: %v", err)
	}
}

func TestLiveForbidden(t *testing.T) {
	a := testServer(t)
	owner, _ := a.createUser("owner", "password123")
	uid, _ := a.createUser("other", "password123")
	p := Record{ID: randomID(), Kind: "projects", Owner: owner}
	a.store.Save(p)
	_, token := liveTestSession(t, a, uid)
	srv := httptest.NewServer(a.api())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{"startship_session=" + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	c.Read(ctx)
	b, _ := json.Marshal(map[string]string{"type": "subscribe", "id": "p", "topic": "project", "project_id": p.ID})
	c.Write(ctx, websocket.MessageText, b)
	_, b, err = c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["error"] != "forbidden" {
		t.Fatal(string(b))
	}
}

func TestLiveData(t *testing.T) {
	a := testServer(t)
	uid, err := a.createUser("alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	workspace := a.store.List("workspaces", uid)[0]
	project := Record{ID: randomID(), Kind: "projects", Owner: uid, WorkspaceID: workspace.ID}
	container := Record{ID: randomID(), Kind: "apps", Owner: uid, ProjectID: project.ID}
	for _, r := range []Record{project, container} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	for _, s := range []liveSub{
		{Topic: "workspace", WorkspaceID: workspace.ID},
		{Topic: "project", ProjectID: project.ID},
		{Topic: "traffic", ProjectID: project.ID, Window: 900},
		{Topic: "container_log", ContainerID: container.ID},
	} {
		data, _, _, why := a.liveData(ctx, uid, &s)
		if why != "" || data == nil {
			t.Fatalf("%s: %v %s", s.Topic, data, why)
		}
	}
	for _, s := range []liveSub{
		{Topic: "project"},
		{Topic: "traffic", ProjectID: project.ID, Window: 1},
		{Topic: "container_log", ContainerID: project.ID},
		{Topic: "release_log", ReleaseID: "missing"},
	} {
		_, _, _, why := a.liveData(ctx, uid, &s)
		if why == "" {
			t.Fatalf("accepted invalid subscription: %+v", s)
		}
	}
	s := liveSub{Topic: "container_log", ContainerID: container.ID}
	data, _, _, why := a.liveData(ctx, uid, &s)
	if why != "" || data.(map[string]string)["log"] != "Container is not deployed yet." {
		t.Fatal(data, why)
	}
	deployment := Record{ID: randomID(), Kind: "deployments", Owner: uid, AppID: container.ID, ProjectID: project.ID, StaticDir: "/static"}
	if err := a.store.Save(deployment); err != nil {
		t.Fatal(err)
	}
	container.Active = deployment.ID
	if err := a.store.Save(container); err != nil {
		t.Fatal(err)
	}
	data, _, _, why = a.liveData(ctx, uid, &s)
	if why != "" || data.(map[string]string)["log"] != "Static container: files are served directly; no runtime process logs." {
		t.Fatal(data, why)
	}
}

func TestLiveRelevant(t *testing.T) {
	for _, tt := range []struct {
		s    liveSub
		r    Record
		want bool
	}{
		{liveSub{Topic: "project", ProjectID: "p"}, Record{ID: "p"}, true},
		{liveSub{Topic: "project", ProjectID: "p"}, Record{ProjectID: "p", Kind: "releases"}, true},
		{liveSub{Topic: "project", ProjectID: "p"}, Record{ProjectID: "other"}, false},
		{liveSub{Topic: "workspace", WorkspaceID: "w"}, Record{ID: "w"}, true},
		{liveSub{Topic: "workspace", WorkspaceID: "w"}, Record{Kind: "projects", WorkspaceID: "w"}, true},
		{liveSub{Topic: "workspace", WorkspaceID: "w"}, Record{Kind: "releases", WorkspaceID: "w"}, false},
		{liveSub{Topic: "workspaces"}, Record{ID: "w", Kind: "workspaces"}, true},
		{liveSub{Topic: "workspaces"}, Record{Kind: "projects", WorkspaceID: "w"}, false},
		{liveSub{Topic: "release_log", ReleaseID: "r"}, Record{ID: "r"}, true},
		{liveSub{Topic: "release_log", ReleaseID: "r"}, Record{ID: "other"}, false},
		{liveSub{Topic: "container_log", ContainerID: "c"}, Record{ID: "c"}, true},
		{liveSub{Topic: "container_log", ContainerID: "c"}, Record{ID: "r", ContainerID: "c"}, false},
		{liveSub{Topic: "project", ProjectID: "p"}, Record{}, false},
	} {
		if got := tt.s.relevant(tt.r); got != tt.want {
			t.Fatalf("%+v %+v: got %v", tt.s, tt.r, got)
		}
	}
}

func TestLiveLogOffsets(t *testing.T) {
	a := testServer(t)
	for _, id := range []string{"r", "group"} {
		if err := a.store.Save(Record{ID: id, Kind: "releases"}); err != nil {
			t.Fatal(err)
		}
	}
	c := &liveClient{events: make(chan liveEvent, 4), pending: map[string]liveEvent{}, cancel: func() { t.Error("overflow") }}
	a.live.clients[c] = true
	l := a.newDeploymentLog("r", "group", "token")
	for _, text := range []string{"token", "next"} {
		if _, err := l.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
		if err := l.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []liveEvent{{id: "r", text: "[REDACTED]", end: 10}, {id: "group", text: "[REDACTED]", end: 10}, {id: "r", text: "next", end: 14}, {id: "group", text: "next", end: 14}} {
		got := <-c.events
		if got.id != want.id || got.text != want.text || got.end != want.end {
			t.Fatalf("got %+v want %+v", got, want)
		}
	}
	l = a.newDeploymentLog("r", "missing", "token")
	if _, err := l.Write([]byte("not saved")); err != nil {
		t.Fatal(err)
	}
	if err := l.Flush(); err == nil {
		t.Fatal("expected missing record error")
	}
	if len(c.events) != 0 {
		t.Fatal("published failed append")
	}
	if r, err := a.store.Get("r"); err != nil || r.Log != "[REDACTED]next" {
		t.Fatalf("failed group append changed the primary log: %q, %v", r.Log, err)
	}
}

func TestLiveIdleAccessRevoked(t *testing.T) {
	a := testServer(t)
	a.liveSessionInterval = 50 * time.Millisecond
	uid, err := a.createUser("alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	p := Record{ID: randomID(), Kind: "projects", Owner: uid}
	if err = a.store.Save(p); err != nil {
		t.Fatal(err)
	}
	_, token := liveTestSession(t, a, uid)
	srv := httptest.NewServer(a.api())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{"startship_session=" + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if _, _, err = c.Read(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]string{"type": "subscribe", "id": "p", "topic": "project", "project_id": p.ID})
	if err = c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.Read(ctx); err != nil {
		t.Fatal(err)
	}
	// Revoke legacy ownership without a store event to exercise idle validation.
	if _, err = a.store.DB.Exec("UPDATE records SET owner=? WHERE id=?", "other", p.ID); err != nil {
		t.Fatal(err)
	}
	_, b, err = c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err = json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "error" || m["error"] != "forbidden" || m["id"] != "p" {
		t.Fatal(string(b))
	}
}

func TestLiveProjectActivation(t *testing.T) {
	a := testServer(t)
	uid, err := a.createUser("alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	project := Record{ID: "project", Kind: "projects", Owner: uid, Active: "old-release"}
	container := Record{ID: "container", Kind: "apps", Owner: uid, ProjectID: project.ID, Active: "old-deployment"}
	for _, r := range []Record{
		project, container,
		{ID: "old-release", Kind: "releases", Owner: uid, ProjectID: project.ID, Status: "running"},
		{ID: "new-release", Kind: "releases", Owner: uid, ProjectID: project.ID, Status: "building"},
		{ID: "old-deployment", Kind: "deployments", Owner: uid, ProjectID: project.ID, AppID: container.ID, Status: "running"},
		{ID: "new-deployment", Kind: "deployments", Owner: uid, ProjectID: project.ID, AppID: container.ID, ReleaseID: "new-release", Status: "ready", StaticDir: "/static"},
	} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	seedProduction(t, a, project.ID)
	seedProjectOutput(t, a, project.ID, "", "new-release", "new-deployment", "", false)
	_, token := liveTestSession(t, a, uid)
	srv := httptest.NewServer(a.api())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{"startship_session=" + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	read := func() map[string]any {
		t.Helper()
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := read(); m["type"] != "ready" {
		t.Fatal(m)
	}
	for _, s := range []liveSub{{Type: "subscribe", ID: "logs", Topic: "container_log", ContainerID: container.ID}, {Type: "subscribe", ID: "project", Topic: "project", ProjectID: project.ID}} {
		b, _ := json.Marshal(s)
		if err := c.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		m := read()
		if m["type"] != "snapshot" || m["id"] != s.ID {
			t.Fatal(m)
		}
		if s.Topic == "container_log" && m["data"].(map[string]any)["log"] != "No runtime output available." {
			t.Fatal(m)
		}
	}
	if err := a.activateProject(project.ID, "new-release", []Record{container}, []string{"new-deployment"}); err != nil {
		t.Fatal(err)
	}
	reset, containerUpsert, releaseUpsert := false, false, false
	for !reset || !containerUpsert || !releaseUpsert {
		m := read()
		if m["id"] == "logs" {
			if m["type"] != "log" || m["reset"] != true || m["data"] != "Static container: files are served directly; no runtime process logs." {
				t.Fatal(m)
			}
			reset = true
		} else if m["type"] == "upsert" {
			r := m["record"].(map[string]any)
			if m["kind"] == "container" && r["id"] == container.ID {
				if r["active_deployment"] != "new-deployment" {
					t.Fatal(m)
				}
				containerUpsert = true
			}
			if m["kind"] == "release" && r["id"] == "new-release" {
				if r["status"] != "running" {
					t.Fatal(m)
				}
				releaseUpsert = true
			}
		}
	}
}

func TestRuntimeTransactionNotifications(t *testing.T) {
	for _, name := range []string{"legacy activation", "personal workspace"} {
		t.Run(name, func(t *testing.T) {
			a := testServer(t)
			var run func() error
			var expected []string
			switch name {
			case "legacy activation":
				for _, r := range []Record{{ID: "app", Kind: "apps", Active: "old"}, {ID: "old", Kind: "deployments", Status: "running"}, {ID: "new", Kind: "deployments"}} {
					if err := a.store.Save(r); err != nil {
						t.Fatal(err)
					}
				}
				run = func() error { return a.activate(Record{ID: "app"}, "new") }
				expected = []string{"app", "new", "old"}
			case "personal workspace":
				run = func() error { _, err := a.createUser("alice", "password123"); return err }
			}
			seen := map[string]Record{}
			a.store.OnChange = func(r Record, deleted bool) {
				if deleted {
					t.Fatal("unexpected delete")
				}
				stored, err := a.store.Get(r.ID)
				if err != nil {
					t.Fatal("notification before committed record", err)
				}
				want, _ := json.Marshal(r)
				got, _ := json.Marshal(stored)
				if string(want) != string(got) {
					t.Fatalf("notification differs from committed state: %s != %s", want, got)
				}
				seen[r.ID] = r
			}
			if err := run(); err != nil {
				t.Fatal(err)
			}
			if name == "personal workspace" {
				if len(seen) != 1 {
					t.Fatalf("workspace notifications: %v", seen)
				}
				for _, r := range seen {
					if r.Kind != "workspaces" {
						t.Fatal(r)
					}
				}
				clear(seen)
				if err := run(); err == nil {
					t.Fatal("expected duplicate username error")
				}
				if len(seen) != 0 {
					t.Fatal("failed transaction emitted notifications")
				}
			} else {
				for _, id := range expected {
					if _, ok := seen[id]; !ok {
						t.Fatalf("missing notification for %s: %v", id, seen)
					}
				}
			}
		})
	}
}

func TestLiveSystemPolicies(t *testing.T) {
	a := testServer(t)
	admin, err := a.createUser("admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	member, err := a.createUser("member", "password123")
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := rbacTestSession(t, a, admin)
	memberCookie := rbacTestSession(t, a, member)
	h := a.api()
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, srv.URL+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{memberCookie.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	var ready struct{ Type string }
	if err := wsjson.Read(ctx, c, &ready); err != nil || ready.Type != "ready" {
		t.Fatalf("expected ready: %+v, %v", ready, err)
	}
	if err := wsjson.Write(ctx, c, map[string]string{"type": "subscribe", "id": "policies", "topic": "system_policies"}); err != nil {
		t.Fatal(err)
	}
	expectSnapshot := func(want PlatformPolicies) {
		t.Helper()
		var msg struct {
			Type, ID, Topic, Error string
			Data                   PlatformPolicies
		}
		if err := wsjson.Read(ctx, c, &msg); err != nil || msg.Type != "snapshot" || msg.ID != "policies" || msg.Topic != "system_policies" || msg.Data != want {
			t.Fatalf("expected policy snapshot %+v: got %+v, %v", want, msg, err)
		}
	}
	initial := accountRequest(t, h, "GET", "system/policies", "", memberCookie, http.StatusOK)
	want := decodeBody[PlatformPolicies](t, initial.Body.Bytes())
	expectSnapshot(want)

	accountRequest(t, h, "PUT", "system/policies", `{"git_source":{"allow_local":true}}`, adminCookie, http.StatusOK)
	want.GitSource.AllowLocal = true
	expectSnapshot(want)

	accountRequest(t, h, "PUT", "system/policies", `{"git_source":{"allow_private_network":true}}`, adminCookie, http.StatusOK)
	want.GitSource.AllowPrivateNetwork = true
	expectSnapshot(want)
}

func TestLiveWorkspacesFollowRenames(t *testing.T) {
	a := testServer(t)
	alice, err := a.createUser("alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	h := a.api()
	cookie := accountLogin(t, h, "alice", "password123")
	ws := a.store.List("workspaces", alice)[0]
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, srv.URL+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{cookie.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	var msg struct {
		Type string
		Data []apiRecord
	}
	read := func(kind string) []apiRecord {
		t.Helper()
		if err := wsjson.Read(ctx, c, &msg); err != nil || msg.Type != kind {
			t.Fatalf("expected %s: %+v, %v", kind, msg, err)
		}
		return msg.Data
	}
	read("ready")
	if err := wsjson.Write(ctx, c, map[string]string{"type": "subscribe", "id": "w", "topic": "workspaces"}); err != nil {
		t.Fatal(err)
	}
	if list := read("snapshot"); len(list) != 1 || list[0].ID != ws.ID {
		t.Fatal(list)
	}
	accountRequest(t, h, "PATCH", "workspaces/"+ws.ID, `{"name":"renamed"}`, cookie, 200)
	if list := read("snapshot"); len(list) != 1 || list[0].Name != "renamed" {
		t.Fatal("rename not pushed", list)
	}
	accountRequest(t, h, "POST", "workspaces", `{"name":"second"}`, cookie, 200)
	if list := read("snapshot"); len(list) != 2 {
		t.Fatal("new workspace not pushed", list)
	}
}
