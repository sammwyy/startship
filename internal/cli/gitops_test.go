package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestGitOpsCommands(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/workspaces" {
			w.Write([]byte(`[{"name":"Team","id":"w1"}]`))
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut {
			var settings struct {
				Repo string `json:"repository_url"`
				Mode string `json:"mode"`
				Path string `json:"path"`
			}
			if err := json.NewDecoder(r.Body).Decode(&settings); err != nil ||
				settings.Repo != "https://example.test/infra.git" || settings.Mode != "apply" || settings.Path != "startship.yaml" {
				t.Errorf("unexpected GitOps settings: %+v, %v", settings, err)
			}
		}
		w.Write([]byte(`{}`))
	}))
	defer server.Close()
	c := &cli{config: config{Server: server.URL}, client: server.Client(), out: &bytes.Buffer{}}
	for _, action := range []string{"status", "set", "enable", "sync", "disable"} {
		args := []string{"gitops", action, "--workspace", "Team"}
		if action == "set" {
			args = append(args, "--repo", "https://example.test/infra.git", "--mode", "apply")
		}
		if err := c.run(args); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	want := []string{
		"GET /api/workspaces/w1/gitops", "PUT /api/workspaces/w1/gitops",
		"PATCH /api/workspaces/w1/gitops", "POST /api/workspaces/w1/gitops/sync", "PATCH /api/workspaces/w1/gitops",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls: %v; want %v", calls, want)
	}
}
