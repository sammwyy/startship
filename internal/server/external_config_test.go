package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/pipeline"
)

func TestExternalConfigSourcePreviewAndDeployPlan(t *testing.T) {
	a := testServer(t)
	repo := t.TempDir()
	for file, content := range map[string]string{
		"index.html":     "<h1>Welcome</h1>",
		"vercel.json":    `{"outputDirectory":".","buildCommand":"","rewrites":[{"source":"/help","destination":"/docs"}],"functions":{}}`,
		"railway.json":   `{"deploy":{"startCommand":"npm start"}}`,
		"startship.yaml": "pipeline:\n  build:\n    build_command: echo configured\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-m", "external configuration"}} {
		if output, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(string(output), err)
		}
	}
	owner, err := a.createUser("adapter-owner", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.createUser("adapter-outsider", "password123"); err != nil {
		t.Fatal(err)
	}
	workspaces := a.store.List("workspaces", owner)
	pPolicy := defaultPlatformPolicies()
	pPolicy.GitSource.AllowLocal = true
	if err := a.savePlatformPolicies(pPolicy); err != nil {
		t.Fatal(err)
	}
	p := Record{ID: randomID(), Kind: "projects", Owner: owner, Parent: workspaces[0].ID, WorkspaceID: workspaces[0].ID, Name: "External site", GitURL: "file://" + repo, Branch: "main"}
	if err := a.store.Save(p); err != nil {
		t.Fatal(err)
	}
	seedProduction(t, a, p.ID)
	h := a.api()
	endpoint := "/api/projects/" + p.ID + "/source/external-config"
	ownerCookie := loginCookie(t, h, "adapter-owner", "password123")
	outsiderCookie := loginCookie(t, h, "adapter-outsider", "password123")
	if w := doAPIJSON(t, h, "GET", endpoint, outsiderCookie, nil); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := doAPIJSON(t, h, "POST", endpoint, ownerCookie, nil); w.Code != 405 {
		t.Fatal(w.Code, w.Body.String())
	}
	w := doAPIJSON(t, h, "GET", endpoint, ownerCookie, nil)
	var preview []externalRootPreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil || w.Code != 200 || len(preview) != 1 || len(preview[0].Configs) != 2 {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	config := preview[0].Configs[0]
	if config.File != "vercel.json" || config.Fields[0].Value != "echo configured" || config.Fields[0].Source != "startship.yaml" || len(config.Warnings) != 2 {
		t.Fatalf("%+v", config)
	}
	plan, err := projectCandidates(repo, p)
	if err != nil || len(plan) != 1 || !plan[0].Pipeline.Deploy.Static || len(plan[0].Pipeline.Deploy.Rewrites) != 1 ||
		strings.Join(plan[0].Pipeline.BuildSteps(), ";") != "echo configured" {
		t.Fatalf("deployment plan: %+v (%v)", plan, err)
	}
}

func TestExternalWatchPatternsAndHTTPJob(t *testing.T) {
	a := testServer(t)
	p := Record{ID: "project", Active: "release", WebhookFilters: nil}
	for _, record := range []Record{
		{ID: "release", Kind: "releases", ContainerReleases: []string{"revision"}},
		{ID: "revision", Kind: "deployments", RootDir: "app", Pipeline: &pipeline.Pipeline{Deploy: pipeline.Deploy{
			WatchPatterns: []string{"/src/**", "!/src/docs/**"}, WatchSource: "external",
		}}},
	} {
		if err := a.store.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	for file, expected := range map[string]bool{"app/src/main.go": true, "app/src/docs/index.md": false, "root.txt": false, "app/railway.toml": true} {
		event := githubWebhookEvent{Commits: []githubCommit{{Modified: []string{file}}}}
		if got := a.declarativePushAllowed(p, "", "main", event); got != expected {
			t.Errorf("%s: got %t, want %t", file, got, expected)
		}
	}
	called := make(chan string, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called <- r.Method + " " + r.URL.RequestURI()
		http.Redirect(w, r, "/not-followed", 302)
	}))
	defer upstream.Close()
	host := strings.TrimPrefix(upstream.URL, "http://")
	if err := runRepositoryCron(t.Context(), repositoryCronClient, host, "/job?value=1"); err != nil {
		t.Fatal(err)
	}
	if got := <-called; got != "GET /job?value=1" || len(called) != 0 {
		t.Fatalf("unexpected cron requests: %s; remaining %d", got, len(called))
	}
	if err := runRepositoryCron(t.Context(), repositoryCronClient, host, "https://example.org/"); err == nil {
		t.Fatal("absolute cron URL was accepted")
	}
}
