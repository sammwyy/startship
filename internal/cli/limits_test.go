package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestLimitsCLI(t *testing.T) {
	var bodies []map[string]any
	var deleted bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p1","name":"Web"}]`))
		case "GET /api/projects/p1/environments":
			w.Write([]byte(`[{"id":"e1","name":"Production","production":true,"state":"enabled"},{"id":"e2","name":"Staging","production":false,"state":"enabled"}]`))
		case "GET /api/projects/p1/environments/e1/limits":
			w.Write([]byte(`{"environment_id":"e1","environment":"Production","limits":{"memory_mb":2048},"defaults":{"memory_mb":512,"cpus":1,"pids_limit":512}}`))
		case "PUT /api/projects/p1/environments/e2/limits":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			bodies = append(bodies, body)
			w.Write([]byte(`{"environment_id":"e2","environment":"Staging","limits":{"cpus":0.5},"defaults":{}}`))
		case "DELETE /api/projects/p1/environments/e2/limits":
			deleted = true
			w.Write([]byte(`{"environment_id":"e2","environment":"Staging","limits":{},"defaults":{}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}

	if err := c.run([]string{"limits", "get", "Web"}); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"Memory:      2 GiB", "CPU:         1 cores (platform default)", "PIDs:        512 (platform default)"} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("get output missing %q:\n%s", line, out.String())
		}
	}
	out.Reset()
	if err := c.run([]string{"limits", "set", "Web", "-e", "Staging", "--memory", "1.5g", "--cpus=0.5", "--pids", "256"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Memory:      unlimited") || !strings.Contains(out.String(), "CPU:         0.5 cores") {
		t.Fatalf("set output:\n%s", out.String())
	}
	if err := c.run([]string{"limits", "clear", "Web", "--environment", "Staging", "--pids"}); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{{"memory_mb": 1536.0, "cpus": 0.5, "pids_limit": 256.0}, {"pids_limit": 0.0}}
	if !reflect.DeepEqual(bodies, want) {
		t.Fatalf("bodies = %v, want %v", bodies, want)
	}
	if err := c.run([]string{"limits", "clear", "Web", "--environment", "Staging"}); err != nil || !deleted {
		t.Fatalf("clear all: deleted=%v err=%v", deleted, err)
	}
	for _, args := range [][]string{{"limits", "set", "Web"}, {"limits", "set", "Web", "--memory", "lots"}, {"limits", "clear", "Web", "--pids=1"}, {"limits", "get", "Web", "--cpus", "1"}, {"limits", "resize", "Web"}} {
		if err := c.run(args); err == nil {
			t.Errorf("%v succeeded", args)
		}
	}
}
