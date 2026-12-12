package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEnvGroupCommands(t *testing.T) {
	const base = "/api/workspaces/w/env-groups"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := "{}"
		switch r.Method + " " + r.URL.Path {
		case "GET /api/workspaces":
			body = `[{"id":"w","name":"Work"}]`
		case "GET /api/projects":
			body = `[{"id":"p","name":"Web"}]`
		case "GET /api/projects/p/environments":
			body = `[{"id":"prod","name":"Production","production":true},{"id":"stage","name":"Staging"}]`
		case "GET " + base:
			body = `[{"id":"g","name":"Shared"}]`
		case "POST " + base, "PUT " + base + "/g/variables/SMTP_PORT", "POST " + base + "/g/import":
			var fields map[string]string
			if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
				t.Error(err)
			}
			switch r.URL.Path {
			case base:
				if fields["name"] != "Shared" {
					t.Error(fields)
				}
				body = `{"id":"g","name":"Shared"}`
			case base + "/g/variables/SMTP_PORT":
				if fields["value"] != "2525" {
					t.Error(fields)
				}
			default:
				if fields["content"] != "SMTP_PORT=2525\n" {
					t.Error(fields)
				}
			}
		case "DELETE " + base + "/g/variables/SMTP_PORT", "DELETE " + base + "/g",
			"PUT /api/projects/p/environments/prod/env-groups/g", "DELETE /api/projects/p/environments/prod/env-groups/g":
		case "GET /api/projects/p/environments/prod/diff":
			if target := r.URL.Query().Get("target"); target != "stage" {
				t.Error(target)
			}
			body = `[{"name":"SMTP_PORT","scope":"build","left":{"secret":true},"right":null,"status":"missing_right"}]`
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	defer s.Close()

	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client(), in: bufio.NewReader(strings.NewReader("SMTP_PORT=2525\n"))}
	for _, command := range []struct {
		args []string
		want string
	}{
		{[]string{"env-groups", "list", "Work"}, "Shared"},
		{[]string{"env-groups", "create", "Work", "Shared"}, "Shared (g)"},
		{[]string{"env-groups", "set", "Work", "Shared", "SMTP_PORT", "2525"}, "Variable saved"},
		{[]string{"env-groups", "unset", "Work", "Shared", "SMTP_PORT"}, "Variable removed"},
		{[]string{"env-groups", "import", "Work", "Shared", "-"}, "Variables imported"},
		{[]string{"env-groups", "link", "Work", "Shared", "Web", "Production"}, "Env group attached"},
		{[]string{"env-groups", "unlink", "Work", "Shared", "Web", "Production"}, "Env group detached"},
		{[]string{"env-groups", "delete", "Work", "Shared"}, "Env group deleted"},
		{[]string{"env", "diff", "Web", "Production", "Staging"}, "[masked]"},
	} {
		out.Reset()
		if err := c.run(command.args); err != nil || !strings.Contains(out.String(), command.want) {
			t.Fatalf("%v: %s (%v)", command.args, out.String(), err)
		}
	}
	out.Reset()
	c.raw = true
	if err := c.run([]string{"env", "diff", "Web", "Production", "Staging"}); err != nil {
		t.Fatal(err)
	}
	var diff []map[string]any
	if err := json.Unmarshal(out.Bytes(), &diff); err != nil || len(diff) != 1 || diff[0]["status"] != "missing_right" {
		t.Fatalf("invalid JSON diff: %s (%v)", &out, err)
	}
}
