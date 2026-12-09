package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProjectIconsCLI(t *testing.T) {
	var icon map[string]string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/projects":
			w.Write([]byte(`[{"id":"p","name":"Web"}]`))
			return
		case "PUT /api/projects/p/icon":
			icon = nil
			if err := json.NewDecoder(r.Body).Decode(&icon); err != nil {
				t.Error(err)
			}
		case "POST /api/projects/p/icon":
			icon["revision"] = "refreshed"
		case "GET /api/projects/p":
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"project_icon": icon})
	}))
	defer s.Close()

	var out bytes.Buffer
	c := &cli{out: &out, client: s.Client(), config: config{Server: s.URL}}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, "type: default"},
		{[]string{"symbol", "🚀"}, "symbol: 🚀"},
		{[]string{"favicon", "api"}, "source: api"},
		{[]string{"refresh"}, "revision: refreshed"},
		{nil, "type: favicon"},
		{[]string{"default"}, "type: default"},
	} {
		out.Reset()
		if err := c.run(append([]string{"projects", "icon", "Web"}, tt.args...)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tt.want) {
			t.Errorf("%v: got %q, wanted %q", tt.args, out.String(), tt.want)
		}
	}
}
