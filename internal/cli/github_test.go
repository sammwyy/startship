package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubCommands(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/me/github/connect":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["organization"] != "team" {
				t.Errorf("connect organization: %v", err)
			}
			w.Write([]byte(`{"url":"https://startship.example/setup"}`))
		case "GET /api/me/github":
			w.Write([]byte(`{"connected":true,"install_url":"https://github.com/apps/fixture/installations/new"}`))
		case "GET /api/me/github/repos":
			w.Write([]byte(`[{"id":3,"installation_id":2,"account":"team","full_name":"team/private","private":true}]`))
		case "DELETE /api/me/github":
			w.Write([]byte(`{"connected":false}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, client: s.Client(), out: &out}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"connect", "--org", "team"}, "https://startship.example/setup"},
		{[]string{"list"}, "connected: true"},
		{[]string{"install"}, "https://github.com/apps/fixture/installations/new"},
		{[]string{"repos"}, "team/private"},
		{[]string{"disconnect"}, "connected: false"},
	} {
		out.Reset()
		if err := c.run(append([]string{"github"}, tc.args...)); err != nil || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("%v: %v, %s", tc.args, err, out.String())
		}
	}
}
