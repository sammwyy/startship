package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestCanaryCLI(t *testing.T) {
	var bodies []map[string]any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p","name":"Web"}]`))
		case "GET /api/projects/p/environments":
			w.Write([]byte(`[{"id":"prod","name":"Production","production":true},{"id":"stage","name":"Staging"}]`))
		case "GET /api/projects/p/environments/stage/canary":
			w.Write([]byte(`{"rollout":{"deployment_id":"new","policy":{"weight":20,"sticky":true,"header_override":true,"guardrail":null}}}`))
		case "POST /api/projects/p/environments/stage/canary", "PUT /api/projects/p/environments/stage/canary",
			"POST /api/projects/p/environments/stage/canary/promote", "POST /api/projects/p/environments/stage/canary/abort":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			bodies = append(bodies, body)
			w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	var out bytes.Buffer
	for _, args := range [][]string{
		{"start", "Web", "--environment", "Staging", "--source", "sealed", "--max-5xx", "3", "--min-requests", "25"},
		{"set-weight", "Web", "--environment", "Staging", "--weight", "35"},
		{"promote", "Web", "--environment", "Staging"},
		{"abort", "Web", "--environment", "Staging"},
	} {
		c := &cli{out: &out, client: s.Client(), config: config{Server: s.URL}}
		if err := c.runCanary(args); err != nil {
			t.Fatal(err)
		}
	}
	want := []map[string]any{
		{"source_deployment_id": "sealed", "policy": map[string]any{
			"weight": float64(0), "sticky": false, "header_override": false, "guardrail": map[string]any{"error_rate": float64(3), "min_requests": float64(25)},
		}},
		{"deployment_id": "new", "policy": map[string]any{"weight": float64(35), "sticky": true, "header_override": true, "guardrail": nil}},
		{"deployment_id": "new"},
		{"deployment_id": "new"},
	}
	if !reflect.DeepEqual(bodies, want) {
		t.Fatalf("requests = %#v, want %#v", bodies, want)
	}
}
