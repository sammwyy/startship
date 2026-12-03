package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectZIPCommands(t *testing.T) {
	const archive = "zip payload"
	filename := filepath.Join(t.TempDir(), "site.zip")
	if err := os.WriteFile(filename, []byte(archive), 0600); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/workspaces":
			io.WriteString(w, `[{"id":"workspace","name":"Team"}]`)
			return
		case "GET /api/projects":
			io.WriteString(w, `[{"id":"project","name":"Website"}]`)
			return
		case "POST /api/projects", "PATCH /api/projects/project":
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		m, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		fields, err := m.NextPart()
		if err != nil || fields.FormName() != "project" {
			t.Errorf("missing project metadata: %v", err)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(fields).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Method == "POST" && (body["workspace_id"] != "workspace" || body["name"] != "Website") ||
			r.Method == "PATCH" && len(body) != 0 {
			t.Errorf("unexpected project metadata: %v", body)
		}
		part, err := m.NextPart()
		if err != nil || part.FormName() != "archive" || part.FileName() != "site.zip" {
			t.Errorf("missing ZIP file: %v", err)
			return
		}
		data, err := io.ReadAll(part)
		if err != nil || string(data) != archive {
			t.Errorf("wrong ZIP payload: %v", err)
		}
		io.WriteString(w, `{"id":"project","source_archive":"site.zip"}`)
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, client: s.Client(), out: &out}
	for _, args := range [][]string{
		{"projects", "create", "Website", "Team", "--zip", filename},
		{"projects", "source", "Website", "--zip", filename},
	} {
		out.Reset()
		if err := c.run(args); err != nil || !bytes.Contains(out.Bytes(), []byte("site.zip")) {
			t.Fatalf("%v: %v (%s)", args, err, out.String())
		}
	}
}
