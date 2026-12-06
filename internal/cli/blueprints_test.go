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

func TestBlueprintCommands(t *testing.T) {
	const yml = "apiVersion: startship.io/v1alpha1\nkind: StackBlueprint\n"
	var submitted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects":
			w.Write([]byte(`[{"id":"p1","name":"API"}]`))
		case "/api/workspaces":
			w.Write([]byte(`[{"id":"w1","name":"Team"}]`))
		case "/api/projects/p1/blueprint":
			w.Write([]byte(yml))
		case "/api/workspaces/w1/blueprint/validate", "/api/workspaces/w1/blueprint/apply":
			var input struct {
				YAML, Prefix, Conflict string
				Secrets                map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil ||
				r.Method != "POST" || input.YAML != yml || input.Prefix != "copy-" ||
				input.Conflict != "rename" || input.Secrets["KEY"] != "sample=value" {
				t.Errorf("incorrect blueprint request for %s", r.URL.Path)
			}
			submitted = append(submitted, r.URL.Path)
			w.Write([]byte(`{"can_apply":true,"changes":[{"kind":"project","action":"create","name":"copy-API"}]}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: server.URL}, client: server.Client(), out: &out}
	if err := c.run([]string{"blueprint", "export", "--project", "API"}); err != nil || out.String() != yml {
		t.Fatalf("export: %v, %q", err, out.String())
	}
	for _, action := range []string{"validate", "apply"} {
		out.Reset()
		c.in = bufio.NewReader(strings.NewReader(yml))
		if err := c.run([]string{"blueprint", action, "--workspace", "Team", "--file", "-", "--prefix", "copy-", "--conflict", "rename", "--secret", "KEY=sample=value"}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "copy-API") || strings.Contains(out.String(), "sample=value") {
			t.Fatal("preview should display resource names but not supplied values")
		}
	}
	if len(submitted) != 2 {
		t.Fatal("expected one dry run and one apply")
	}
}
