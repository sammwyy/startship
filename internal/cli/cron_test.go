package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCronCommands(t *testing.T) {
	var created map[string]any
	var patched map[string]any
	deleted := false

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p1","name":"API"}]`))
		case "GET /api/projects/p1/cron":
			w.Write([]byte(`{"jobs":[{"id":"j1","name":"Nightly cleanup","schedule":"0 3 * * *","schedule_description":"Every day at 03:00","enabled":true,"next_run_human":"in 2h 15m"}]}`))
		case "POST /api/projects/p1/cron":
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"j1","name":"Nightly cleanup","schedule":"0 3 * * *","command":"echo clean","enabled":true}`))
		case "PATCH /api/projects/p1/cron/j1":
			if err := json.NewDecoder(r.Body).Decode(&patched); err != nil {
				t.Error(err)
			}
			w.Write([]byte(`{"id":"j1","name":"Nightly cleanup","enabled":false}`))
		case "POST /api/projects/p1/cron/j1/run":
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"id":"r1","job_id":"j1","status":"running","trigger":"manual"}`))
		case "GET /api/projects/p1/cron/j1/runs":
			w.Write([]byte(`[{"id":"r1","job_id":"j1","status":"succeeded","trigger":"manual","exit_code":0,"duration_ms":245,"started_at":"2026-12-04T03:00:00Z"}]`))
		case "GET /api/projects/p1/cron/runs/r1":
			w.Write([]byte(`{"id":"r1","job_id":"j1","status":"succeeded","log":"cleaned 12 rows\n"}`))
		case "DELETE /api/projects/p1/cron/j1":
			deleted = true
			w.Write([]byte(`{"deleted":true}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()

	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}

	for _, args := range [][]string{
		{"cron", "create", "API", "--name", "Nightly cleanup", "--schedule", "0 3 * * *", "--command", "echo clean", "--timeout", "120"},
		{"cron", "list", "API"},
		{"cron", "disable", "API", "Nightly cleanup"},
		{"cron", "run", "API", "Nightly cleanup"},
		{"cron", "runs", "API", "j1", "--limit", "5"},
		{"cron", "logs", "API", "r1"},
		{"cron", "delete", "API", "j1"},
	} {
		if err := c.run(args); err != nil {
			t.Fatalf("cron %v failed: %v", args, err)
		}
	}

	if created["name"] != "Nightly cleanup" || created["schedule"] != "0 3 * * *" || created["command"] != "echo clean" {
		t.Fatalf("unexpected create payload: %#v", created)
	}
	if patched["enabled"] != false {
		t.Fatalf("expected enabled=false patch, got %#v", patched)
	}
	if !deleted {
		t.Fatal("expected DELETE call")
	}
	for _, want := range []string{
		"Nightly cleanup",
		"Every day at 03:00",
		"next: in 2h 15m",
		"Started run r1 (running)",
		"exit=0",
		"duration=245ms",
		"cleaned 12 rows",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}
