package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectZIPSource(t *testing.T) {
	a := testServer(t)
	h := a.api()
	var cookies []*http.Cookie
	call := func(method, path, contentType string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/"+path, bytes.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const credentials = `{"username":"zip-owner","password":"password123"}`
	if w := call("POST", "setup", "application/json", []byte(credentials)); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	login := call("POST", "login", "application/json", []byte(credentials))
	if login.Code != 200 {
		t.Fatal(login.Code, login.Body.String())
	}
	cookies = login.Result().Cookies()
	var workspaces []Record
	w := call("GET", "workspaces", "application/json", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &workspaces); err != nil || len(workspaces) != 1 {
		t.Fatal(w.Body.String(), err)
	}
	upload := func(method, endpoint, fields, entry, contents string) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		if err := form.WriteField("project", fields); err != nil {
			t.Fatal(err)
		}
		part, err := form.CreateFormFile("archive", "website.zip")
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(part)
		file, err := z.Create(entry)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		return call(method, endpoint, form.FormDataContentType(), body.Bytes())
	}
	if preview := upload("POST", "detect/git", `{"workspace_id":"`+workspaces[0].ID+`"}`, "index.html", "<h1>preview</h1>"); preview.Code != 200 || !strings.Contains(preview.Body.String(), `"template":"static"`) {
		t.Fatal(preview.Code, preview.Body.String())
	}
	if archives, err := os.ReadDir(filepath.Join(a.data, "source-archives")); err != nil || len(archives) != 0 {
		t.Fatalf("preview retained an archive: %v, %v", archives, err)
	}
	w = upload("POST", "projects", `{"name":"Website","workspace_id":"`+workspaces[0].ID+`"}`, "index.html", "<h1>version one</h1>")
	var project Record
	if err := json.Unmarshal(w.Body.Bytes(), &project); err != nil || w.Code != 200 || project.SourceArchive != "website.zip" || project.SourceArchiveID != "" || project.WebhookSecret != "" {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	old, err := a.store.Get(project.ID)
	if err != nil || old.SourceArchiveID == "" {
		t.Fatal(old, err)
	}
	endpoint := "projects/" + project.ID
	if w := upload("PATCH", endpoint, "{}", "../index.html", "bad"); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call("PATCH", endpoint, "application/json", []byte(`{"source_archive_id":"other-archive"}`)); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := upload("PATCH", endpoint, "{}", "index.html", "<h1>version two</h1>"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	current, err := a.projectSource(Record{ProjectID: project.ID, Owner: old.Owner})
	if err != nil || old.SourceArchiveID == current.SourceArchiveID {
		t.Fatal(current, err)
	}
	for _, source := range []struct {
		record Record
		want   string
	}{{old, "version one"}, {current, "version two"}} {
		dir := t.TempDir()
		if err := a.clone(source.record, dir, nil); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "index.html"))
		if err != nil || !strings.Contains(string(b), source.want) {
			t.Fatal(string(b), err)
		}
		revision, err := a.sourceRevision(source.record, dir)
		if err != nil || revision != source.record.SourceArchiveID {
			t.Fatal(revision, err)
		}
		if plan, err := projectCandidates(dir, source.record); err != nil || len(plan) != 1 || plan[0].BuildType != "static" {
			t.Fatal(plan, err)
		}
	}
	w = call("PATCH", endpoint, "application/json", []byte(`{"git_url":"https://github.com/example/site"}`))
	if w.Code != 200 || strings.Contains(w.Body.String(), "source_archive") {
		t.Fatal(w.Code, w.Body.String())
	}
}
