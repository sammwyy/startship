package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/router"
)

func TestRoutingCLI(t *testing.T) {
	const endpoint = "/api/projects/p/environments/stage/routing-rules"
	var updates int
	var rules = []router.RoutingRule{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p","name":"Web"}]`))
		case "GET /api/projects/p/environments":
			w.Write([]byte(`[{"id":"stage","name":"Staging"}]`))
		case "GET " + endpoint:
			json.NewEncoder(w).Encode(map[string]any{"version": "active-version", "rules": rules})
		case "PUT " + endpoint:
			var input struct {
				Version string               `json:"version"`
				Rules   []router.RoutingRule `json:"rules"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Version != "active-version" || input.Rules == nil {
				t.Errorf("invalid routing update: %+v (%v)", input, err)
			}
			updates++
			rules = input.Rules
			json.NewEncoder(w).Encode(input)
		case "POST " + endpoint + "/test":
			var input map[string]string
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["path"] != "/old/post?a=1" || input["method"] != "HEAD" {
				t.Errorf("invalid routing test: %v (%v)", input, err)
			}
			w.Write([]byte(`{"redirect":{"index":0,"status":308,"location":"/blog/post?a=1"},"headers":[]}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	run := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		c := &cli{out: &out, client: server.Client(), config: config{Server: server.URL}}
		if err := c.run(append([]string{"routing", args[0], "Web", "-e", "Staging"}, args[1:]...)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Fatalf("wanted %q, got %q", want, out.String())
		}
	}
	run("No routing rules", "list")
	run("308 /blog/$1", "add-redirect", "--path", "/old/*", "--target", "/blog/$1", "--status", "308", "--preserve-query")
	run("/v1/$1", "add-rewrite", "--path", "/api/*", "--target", "/v1/$1")
	run("Cache-Control", "add-header", "--path", "/assets", "--match", "prefix", "--name", "Cache-Control", "--value", "immutable")
	run(`"kind": "header"`, "list", "--json")
	run("Redirect: 308 /blog/post?a=1", "test", "--path", "/old/post?a=1", "--method", "HEAD")
	run(`"location": "/blog/post?a=1"`, "test", "--path", "/old/post?a=1", "--method", "HEAD", "--json")
	run("Cache-Control", "remove", "--index", "2")
	run("Cache-Control", "remove", "--index", "1")
	run("No routing rules", "remove", "--index", "1")
	if updates != 6 || len(rules) != 0 {
		t.Fatalf("updates=%d, rules=%+v", updates, rules)
	}
}
