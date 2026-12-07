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

func TestProtectionCLI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects":
			w.Write([]byte(`[{"id":"p","name":"demo"}]`))
		case "/api/projects/p/environments":
			w.Write([]byte(`[{"id":"stage","name":"Staging","kind":"persistent","state":"enabled"}]`))
		case "/api/projects/p/environments/stage/protection":
			if r.Method != "GET" {
				t.Error(r.Method)
			}
			w.Write([]byte(`{"mode":"off"}`))
		case "/api/projects/p/previews/protection":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != "PUT" || body["mode"] != "login" {
				t.Errorf("unexpected request: %s %v %v", r.Method, body, err)
			}
			w.Write([]byte(`{"mode":"login"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: server.URL}, client: server.Client(), out: &out, in: bufio.NewReader(strings.NewReader(`{"mode":"login"}`))}
	for _, args := range [][]string{{"protection", "status", "demo", "--environment", "Staging"}, {"protection", "set", "demo", "-", "--previews"}} {
		if err := c.run(args); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out.String(), "off") || !strings.Contains(out.String(), "login") {
		t.Fatal(out.String())
	}
}
