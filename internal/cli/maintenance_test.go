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

func TestMaintenanceCLI(t *testing.T) {
	var puts []map[string]any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p1","name":"Web"}]`))
		case "GET /api/projects/p1/environments":
			w.Write([]byte(`[{"id":"e1","name":"Production","production":true,"state":"enabled"},{"id":"e2","name":"Staging","production":false,"state":"enabled"}]`))
		case "GET /api/projects/p1/environments/e1/maintenance":
			w.Write([]byte(`{"environment_id":"e1","environment_name":"Production","version":1,"maintenance":{"enabled":false}}`))
		case "PUT /api/projects/p1/environments/e2/maintenance":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			puts = append(puts, body)
			enabled, _ := body["enabled"].(bool)
			json.NewEncoder(w).Encode(map[string]any{
				"environment_id":   "e2",
				"environment_name": "Staging",
				"version":          2,
				"maintenance": map[string]any{
					"enabled":                 enabled,
					"headline":                "DB migration",
					"message":                 "Back soon",
					"retry_after_seconds":     120,
					"eta":                     "10m",
					"bypass_cidrs":            []string{"10.0.0.0/8", "203.0.113.5"},
					"bypass_token_configured": true,
					"stop_containers":         true,
				},
				"containers_stopped": 2,
			})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()

	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}

	if err := c.run([]string{"maintenance", "status", "Web"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Maintenance: off") {
		t.Fatalf("status output = %s", out.String())
	}

	out.Reset()
	if err := c.run([]string{
		"maintenance", "on", "Web",
		"--environment", "Staging",
		"--headline", "DB migration",
		"--message", "Back soon",
		"--retry-after", "120",
		"--eta", "10m",
		"--bypass-cidr", "10.0.0.0/8,203.0.113.5",
		"--bypass-token", "adm-tok",
		"--stop-containers",
		"--no-pause-cron",
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Maintenance: on") || !strings.Contains(out.String(), "DB migration") || !strings.Contains(out.String(), "Bypass token: configured") ||
		!strings.Contains(out.String(), "Containers:  stopped while on") || !strings.Contains(out.String(), "Stopped now: 2 container(s)") {
		t.Fatalf("on output = %s", out.String())
	}

	if err := c.run([]string{"maintenance", "off", "Web", "--environment", "Staging"}); err != nil {
		t.Fatal(err)
	}
	if len(puts) != 2 {
		t.Fatalf("puts = %d, want 2", len(puts))
	}
	wantOn := map[string]any{
		"enabled":             true,
		"headline":            "DB migration",
		"message":             "Back soon",
		"retry_after_seconds": float64(120),
		"eta":                 "10m",
		"bypass_cidrs":        []any{"10.0.0.0/8", "203.0.113.5"},
		"bypass_token":        "adm-tok",
		"pause_cron":          false,
		"stop_containers":     true,
	}
	if !reflect.DeepEqual(puts[0], wantOn) {
		t.Fatalf("on body = %#v, want %#v", puts[0], wantOn)
	}
	if !reflect.DeepEqual(puts[1], map[string]any{"enabled": false}) {
		t.Fatalf("off body = %#v", puts[1])
	}
}
