package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEnvironmentReadsSocketParity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	const environments = `[{"id":"prod","name":"Production","production":true},{"id":"preview","name":"preview/branch","production":false}]`
	const production = `{"deployments":[{"id":"run","state":"running","active":true}],"next_cursor":"next"}`
	const preview = `{"deployments":[]}`
	const slowdown = `{"status":"slower","sample_size":3,"slowest":{"stage":"Build & test","actual_ms":27500,"median_ms":7500,"extra_ms":20000,"log_line":0}}`
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/projects":
			w.Write([]byte(`[{"id":"project-id","name":"site"}]`))
		case "/api/projects/project-id/environments":
			w.Write([]byte(environments))
		case "/api/projects/project-id/environments/prod/deployments":
			w.Write([]byte(production))
		case "/api/projects/project-id/environments/preview/deployments":
			if cursor := r.URL.Query().Get("cursor"); cursor != "" && cursor != "next/page" {
				http.Error(w, "invalid cursor", http.StatusBadRequest)
				return
			}
			w.Write([]byte(preview))
		case "/api/releases/run/slowdown":
			w.Write([]byte(slowdown))
		default:
			http.NotFound(w, r)
		}
	})
	tcp := httptest.NewServer(handler)
	defer tcp.Close()
	unix := &http.Server{Handler: handler}
	go unix.Serve(l)
	defer unix.Close()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"environments", "site"}, environments},
		{[]string{"deployments", "site"}, production},
		{[]string{"deployments", "site", "--environment", "preview/branch"}, preview},
		{[]string{"deployments", "project-id", "--environment", "preview", "--cursor", "next/page"}, preview},
		{[]string{"deployments", "site", "--environment", "missing"}, ""},
		{[]string{"deployments", "slowdown", "run"}, slowdown},
	} {
		for _, endpoint := range []string{tcp.URL, "unix://" + path} {
			var out bytes.Buffer
			c := &cli{config: config{Server: endpoint}, out: &out, client: http.DefaultClient}
			err := c.run(append([]string{"--json"}, tc.args...))
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "not found") {
					t.Fatalf("%s: expected missing environment error, got %v", endpoint, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s %v: %v", endpoint, tc.args, err)
			}
			var got, want any
			if json.Unmarshal(out.Bytes(), &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s %v: got %s, want %s", endpoint, tc.args, out.String(), tc.want)
			}
		}
	}
	var out bytes.Buffer
	c := &cli{config: config{Server: "unix://" + path}, out: &out, client: http.DefaultClient}
	if err := c.run([]string{"deployments", "slowdown", "run"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "Build & test: +20000 ms vs. usual (27500 ms vs. 7500 ms median; 3 successful runs)\nStage logs: line 1 in startship logs --deployment run\n" {
		t.Fatal(got)
	}
}

func TestSocketTransport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"username":"admin","local_admin":true}`))
	})}
	go srv.Serve(l)
	defer srv.Close()
	t.Setenv("STARTSHIP_SOCKET", path)
	for _, server := range []string{"", "unix://" + path} {
		var out bytes.Buffer
		c := &cli{config: config{Server: server}, out: &out, client: http.DefaultClient}
		if err := c.run([]string{"whoami"}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "local_admin: true") {
			t.Fatal(out.String())
		}
	}
	c := &cli{config: config{Server: "https://remote.example"}, client: http.DefaultClient}
	server, _, err := c.transport()
	if err != nil || server != c.Server {
		t.Fatal(server, err)
	}
	t.Setenv("STARTSHIP_SOCKET", filepath.Join(t.TempDir(), "absent"))
	c.Server = ""
	server, _, err = c.transport()
	if err != nil || server != "http://localhost:9000" {
		t.Fatal(server, err)
	}
	c.Server = "unix://host/not-allowed"
	if _, _, err = c.transport(); err == nil {
		t.Fatal("accepted invalid URL")
	}
	c.Server = "unix:///does/not/exist"
	if _, err := c.request("GET", "me", nil); err == nil {
		t.Fatal("missing socket accepted")
	}
}

func TestLocalLogout(t *testing.T) {
	c := &cli{config: config{Token: "old"}, path: filepath.Join(t.TempDir(), "config.json")}
	if err := c.run([]string{"logout"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(c.path)
	if err != nil || strings.Contains(string(b), "old") {
		t.Fatal(string(b), err)
	}
}
