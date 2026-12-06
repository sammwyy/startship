package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGitHubIntegrationCommands(t *testing.T) {
	var polls atomic.Int32
	var selected map[string]any
	key := filepath.Join(t.TempDir(), "key.pem")
	os.WriteFile(key, []byte("fixture-key\n"), 0o600)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/workspaces":
			w.Write([]byte(`[{"id":"ws1","name":"Team"}]`))
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p1","name":"api"}]`))
		case "GET /api/system/github-app":
			w.Write([]byte(`{"configured":true,"slug":"startship-test"}`))
		case "PUT /api/system/github-app":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["private_key"] != "fixture-key" || body["app_id"] != float64(7) || body["webhook_secret"] != "fixture-key" {
				t.Errorf("app body %v", body)
			}
			w.Write([]byte(`{"configured":true}`))
		case "GET /api/workspaces/ws1/integrations":
			w.Write([]byte(`{"integrations":[{"id":"i1","account_login":"my-org","status":"active"}]}`))
		case "POST /api/workspaces/ws1/integrations/github/connect":
			w.WriteHeader(201)
			w.Write([]byte(`{"id":"a1","url":"https://github.com/apps/startship-test/installations/new?state=s"}`))
		case "GET /api/workspaces/ws1/integrations/github/connect/a1":
			if polls.Add(1) < 2 {
				w.Write([]byte(`{"id":"a1","phase":"pending"}`))
				return
			}
			w.Write([]byte(`{"id":"a1","phase":"connected","integration_id":"i1"}`))
		case "POST /api/workspaces/ws1/integrations/i1/refresh":
			w.Write([]byte(`{"id":"i1","status":"active"}`))
		case "DELETE /api/workspaces/ws1/integrations/i1":
			w.Write([]byte(`{"removed":false}`))
		case "GET /api/projects/p1/source/repositories":
			if r.URL.Query().Get("integration_id") != "i1" {
				t.Errorf("integration query %s", r.URL.RawQuery)
			}
			w.Write([]byte(`{"repositories":[{"id":30,"full_name":"my-org/api","default_branch":"main","private":true,"available":true}]}`))
		case "PUT /api/projects/p1/source":
			json.NewDecoder(r.Body).Decode(&selected)
			w.Write([]byte(`{"id":"p1","branch":"main"}`))
		case "GET /api/projects/p1/source":
			w.Write([]byte(`{"kind":"github","github":{"repository":"my-org/api"}}`))
		case "GET /api/projects/p1/source/external-config":
			w.Write([]byte(`[{"root_dir":".","configs":[{"file":"vercel.json"}]}]`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, client: s.Client(), out: &out, poll: time.Millisecond}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"github", "app"}, "startship-test"},
		{[]string{"github", "app", "set", "--app-id", "7", "--slug", "startship-test", "--client-id", "cid", "--private-key-file", key, "--webhook-secret-file", key}, "configured: true"},
		{[]string{"integrations", "list", "Team"}, "my-org"},
		{[]string{"integrations", "github", "connect", "Team"}, "installations/new"},
		{[]string{"integrations", "github", "refresh", "Team", "i1"}, "active"},
		{[]string{"integrations", "github", "disconnect", "Team", "i1", "--yes"}, "removed: false"},
		{[]string{"projects", "source", "repos", "api", "--integration", "i1"}, "my-org/api"},
		{[]string{"projects", "source", "api", "--github", "i1", "--repo", "my-org/api"}, "p1"},
		{[]string{"projects", "source", "api"}, "my-org/api"},
		{[]string{"projects", "source", "external-config", "api"}, "vercel.json"},
	} {
		out.Reset()
		if err := c.run(tc.args); err != nil || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("%v: %v, %s", tc.args, err, out.String())
		}
	}
	if selected["integration_id"] != "i1" || selected["repository_id"] != float64(30) {
		t.Fatal(selected)
	}
	if polls.Load() != 2 {
		t.Fatal("connect did not wait for the installation", polls.Load())
	}
	if err := c.run([]string{"integrations", "github", "disconnect", "Team"}); err == nil {
		t.Fatal("disconnect without an integration succeeded")
	}
}
