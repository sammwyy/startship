package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const requestsFixture = `{"environment_id":"e2","enabled":true,"capture_bodies":true,"capacity":200,"body_limit":8192,"requests":[
{"id":"1-a","seq":1,"at":"2026-12-09T10:00:00Z","method":"GET","host":"web.test","path":"/health","status":200,"duration_ms":1.5},
{"id":"2-b","seq":2,"at":"2026-12-09T10:00:01Z","method":"POST","host":"web.test","path":"/orders","query":"token=%5Bredacted%5D","status":502,"duration_ms":2300},
{"id":"3-c","seq":3,"at":"2026-12-09T10:00:02Z","method":"POST","host":"web.test","path":"/orders","status":201,"duration_ms":12,"replay_of":"2-b"}]}`

func TestRequestsCLI(t *testing.T) {
	var puts []map[string]any
	var deleted, replayed bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p1","name":"Web"}]`))
		case "GET /api/projects/p1/environments":
			w.Write([]byte(`[{"id":"e1","name":"Production","production":true,"state":"enabled"},{"id":"e2","name":"Staging","production":false,"state":"enabled"}]`))
		case "GET /api/projects/p1/environments/e2/requests":
			w.Write([]byte(requestsFixture))
		case "PUT /api/projects/p1/environments/e2/requests":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			puts = append(puts, body)
			w.Write([]byte(`{"environment_id":"e2","enabled":true,"capture_bodies":false,"capacity":200,"body_limit":8192,"requests":[]}`))
		case "DELETE /api/projects/p1/environments/e2/requests":
			deleted = true
			w.Write([]byte(`{"environment_id":"e2","enabled":true,"capacity":200,"requests":[]}`))
		case "GET /api/projects/p1/environments/e2/requests/2-b":
			w.Write([]byte(`{"id":"2-b","method":"POST","scheme":"https","host":"web.test","path":"/orders","query":"token=%5Bredacted%5D","status":502,"duration_ms":2300,
"request_headers":[{"name":"Authorization","value":"[redacted]","redacted":true}],"response_headers":[{"name":"Content-Type","value":"text/plain"}],
"request_body":{"encoding":"text","data":"{\"qty\":1}","size":9},"curl":"curl -X POST 'https://web.test/orders'"}`))
		case "POST /api/projects/p1/environments/e2/requests/2-b/replay":
			replayed = true
			w.Write([]byte(`{"status":201,"duration_ms":12,"request_id":"4-d","body":{"encoding":"text","data":"created","size":7}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.run(append([]string{"requests"}, args...)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}

	got := run("Web", "-e", "Staging", "--method", "post", "--status", "5xx")
	if !strings.Contains(got, "Capture: on, bodies up to 8 KiB") || !strings.Contains(got, "/orders?token=%5Bredacted%5D") || strings.Contains(got, "/health") || strings.Contains(got, "3-c") {
		t.Fatalf("filtered list = %s", got)
	}
	if got := run("list", "Web", "-e", "Staging", "--path", "orders", "--limit", "1"); !strings.Contains(got, "(replay of 2-b)") || strings.Contains(got, "2-b  ") {
		t.Fatalf("limited list = %s", got)
	}
	if got := run("show", "Web", "2-b", "-e", "Staging"); !strings.Contains(got, "POST https://web.test/orders?token=%5Bredacted%5D") || !strings.Contains(got, "Authorization: [redacted]") || !strings.Contains(got, "Request body (9 bytes)") {
		t.Fatalf("show = %s", got)
	}
	if got := run("curl", "Web", "2-b", "-e", "Staging"); got != "curl -X POST 'https://web.test/orders'\n" {
		t.Fatalf("curl = %q", got)
	}
	if got := run("replay", "Web", "2-b", "-e", "Staging"); !replayed || !strings.Contains(got, "Replayed: 201 in 12.0ms") || !strings.Contains(got, "Captured as: 4-d") {
		t.Fatalf("replay = %s", got)
	}
	if got := run("capture", "Web", "on", "--no-bodies", "-e", "Staging"); len(puts) != 1 || puts[0]["enabled"] != true || puts[0]["capture_bodies"] != false || !strings.Contains(got, "Capture: on (last 200") {
		t.Fatalf("capture = %s %v", got, puts)
	}
	if got := run("clear", "Web", "-e", "Staging"); !deleted || !strings.Contains(got, "Cleared") {
		t.Fatalf("clear = %s", got)
	}
	for _, bad := range [][]string{{"Web", "--status", "9xx"}, {"show", "Web"}, {"clear", "Web", "--follow"}, {"capture", "Web", "maybe", "-e", "Staging"}} {
		if err := c.run(append([]string{"requests"}, bad...)); err == nil {
			t.Fatalf("%v: expected an error", bad)
		}
	}
}

func TestRequestsFollowWebSocket(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects":
			w.Write([]byte(`[{"id":"p1","name":"Web"}]`))
			return
		case "/api/projects/p1/environments":
			w.Write([]byte(`[{"id":"e2","name":"Staging","production":true,"state":"enabled"}]`))
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		var sub map[string]string
		if err := wsjson.Read(ctx, conn, &sub); err != nil || sub["topic"] != "requests" || sub["project_id"] != "p1" || sub["environment_id"] != "e2" {
			t.Errorf("unexpected subscription: %v, %v", sub, err)
			return
		}
		wsjson.Write(ctx, conn, map[string]any{"type": "snapshot", "id": sub["id"], "data": json.RawMessage(requestsFixture)})
		wsjson.Write(ctx, conn, map[string]any{"type": "append", "id": sub["id"], "data": json.RawMessage(`[{"id":"4-d","seq":4,"at":"2026-12-09T10:00:03Z","method":"DELETE","path":"/orders/7","status":404,"duration_ms":3}]`)})
		conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}
	if err := c.run([]string{"requests", "Web", "--follow", "--status", "404"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "4-d") || strings.Contains(got, "2-b") || strings.Count(got, "METHOD") != 1 {
		t.Fatalf("follow output = %q", got)
	}
}
