package server

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/sammwyy/startship/internal/store"
)

func TestBuildBotWorkflowAndVersioning(t *testing.T) {
	rootPath := t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(rootPath, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("startship.json", `{"build_bot":{"tasks":[{"name":"Package","runner":"alpine-3.20","steps":["make"],"artifacts":["dist/**/*.zip"]}]}}`)
	write("VERSION", " 1.2.3\n")
	write("package.conf", "key=value\nversion=2.3.4\n")
	tasks, err := buildBotTasks(root, store.BuildBotConfig{Source: "startship"})
	if err != nil || len(tasks) != 1 || tasks[0].Artifacts[0] != "dist/**/*.zip" {
		t.Fatal(tasks, err)
	}
	workflow := "env: {RELEASE: stable}\njobs:\n  package:\n    runs-on: ${{ matrix.os }}\n    strategy:\n      matrix:\n        os: [ubuntu-24.04, ubuntu-22.04]\n    steps:\n      - uses: actions/checkout@v4\n      - run: make test\n    x-startship-artifacts: ['dist/*']\n"
	tasks, err = parseBuildBotYAML([]byte(workflow))
	if err != nil || len(tasks) != 2 || tasks[1].Runner != "ubuntu-22.04" || tasks[0].Env["RELEASE"] != "stable" || tasks[0].Steps[0] != "make test" {
		t.Fatal(tasks, err)
	}
	if err := validateBuildBotTasks(tasks); err != nil {
		t.Fatal(err)
	}
	if _, err := parseBuildBotYAML([]byte(strings.ReplaceAll(workflow, "make test", "${{ secrets.KEY }}"))); err == nil {
		t.Fatal("unsupported expression was accepted")
	}
	for _, tt := range []struct {
		cfg               store.BuildBotConfig
		tag, latest, want string
	}{
		{store.BuildBotConfig{Version: "git_tag"}, "v3", "v2", "v3"},
		{store.BuildBotConfig{Version: "git_tag"}, "", "v2", "v2"},
		{store.BuildBotConfig{Version: "git_tag"}, "", "", "abc123"},
		{store.BuildBotConfig{Version: "file", VersionFile: "VERSION"}, "", "", "1.2.3"},
		{store.BuildBotConfig{Version: "regex", VersionFile: "package.conf", VersionPattern: `version=(\S+)`}, "", "", "2.3.4"},
		{store.BuildBotConfig{Version: "commit"}, "", "", "abc123"},
		{store.BuildBotConfig{Version: "manual"}, "", "", "manually-set"},
	} {
		run := Record{Commit: "abc123", BuildResult: &store.BuildBotResult{Tag: tt.tag, Version: "manually-set"}}
		if got, err := buildBotVersion(root, tt.cfg, run, tt.latest); err != nil || got != tt.want {
			t.Errorf("%s: got %q, %v, want %q", tt.cfg.Version, got, err, tt.want)
		}
	}
	if _, err := buildBotVersion(root, store.BuildBotConfig{Version: "manual"}, Record{BuildResult: &store.BuildBotResult{Version: "../invalid"}}, ""); err == nil {
		t.Fatal("unsafe version was accepted")
	}
}

func createBuildBotFixture(t *testing.T, f rbacFixture) (string, Record) {
	t.Helper()
	path := "workspaces/" + f.workspace.ID + "/build-bots"
	project := decodeBody[Record](t, accountRequest(t, f.h, "POST", path, `{
		"name":"Desktop","git_url":"https://github.com/team/desktop.git","build_bot":{
			"trigger":"tag","source":"tasks","version":"git_tag","preserve_paths":true,
			"sha256_summary":true,"md5_summary":true,
			"tasks":[{"name":"Package","runner":"alpine-3.20","steps":["make"],"env":{"VAR":"demo"},"artifacts":["dist/*"]}]
		}}`, f.alice, 201).Body.Bytes())
	if project.ID == "" || project.WebhookSecret == "" {
		t.Fatal("missing project identity or webhook signing secret")
	}
	return path + "/" + project.ID, project
}

func TestBuildBotAPIAndArtifactVisibility(t *testing.T) {
	f := newRBACFixture(t)
	api, project := createBuildBotFixture(t, f)
	accountRequest(t, f.h, "GET", api, "", f.bob, 404)
	accountRequest(t, f.h, "DELETE", "workspaces/"+f.workspace.ID, "", f.alice, 409)
	f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)
	member := decodeBody[Record](t, accountRequest(t, f.h, "GET", api, "", f.bob, 200).Body.Bytes())
	if member.WebhookSecret != "" || len(member.BuildBot.Tasks) != 0 {
		t.Fatal("member received private workflow settings")
	}
	accountRequest(t, f.h, "POST", api+"/runs", "{}", f.bob, 403)
	accountRequest(t, f.h, "POST", api+"/runs", `{"branch":"main","tag":"v1"}`, f.alice, 400)
	const version = "v1.0.0"
	stage := filepath.Join(f.a.buildBotRoot(f.workspace.ID, project.ID), version)
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	if err := tw.WriteHeader(&tar.Header{Name: "dist/app.zip", Mode: 0600, Size: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "dist/alpha.zip", Mode: 0600, Size: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "dist/secret", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	b := buildBotPublication{stage: stage, files: map[string]store.BuildBotArtifact{}}
	if err := b.collect(&archive, []string{"dist/**"}, true); err != nil {
		t.Fatal(err)
	}
	if err := b.addChecksums(project.BuildBot); err != nil {
		t.Fatal(err)
	}
	if len(b.files) != 4 {
		t.Fatal(b.files)
	}
	run := Record{ID: randomID(), Kind: buildBotRunKind, Parent: project.ID, ProjectID: project.ID, WorkspaceID: project.WorkspaceID,
		Status: "success", BuildResult: &store.BuildBotResult{Version: version, Artifacts: b.manifest()}}
	if err := f.a.store.Save(run); err != nil {
		t.Fatal(err)
	}
	root := "/artifacts/" + project.WorkspaceID + "/" + project.ID + "/" + version + "/"
	get := func(file string, cookie *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", root+file, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: status %d, want %d: %s", file, w.Code, status, w.Body)
		}
		return w
	}
	get("dist/app.zip", nil, 401)
	if w := get("dist/app.zip", f.bob, 200); w.Body.String() != "abc" || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal(w.Body, w.Header())
	}
	if got := get("checksum", f.alice, 200).Body.String(); got !=
		"2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824  dist/alpha.zip\n"+
			"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad  dist/app.zip\n" {
		t.Fatal(got)
	}
	if got := get("checksum.csv", f.alice, 200).Body.String(); got != "path,sha256,md5\n"+
		"dist/alpha.zip,2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824,5d41402abc4b2a76b9719d911017c592\n"+
		"dist/app.zip,ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad,900150983cd24fb0d6963f7d28e17f72\n" {
		t.Fatal(got)
	}
	project.BuildBot.Public = true
	payload, _ := json.Marshal(project)
	accountRequest(t, f.h, "PUT", api, string(payload), f.alice, 200)
	get("dist/app.zip", nil, 200)
	get("dist/secret", nil, 404)
	get("../"+version+"/dist/app.zip", nil, 404)
	accountRequest(t, f.h, "GET", api+"/artifacts/"+version+"/dist/app.zip", "", f.bob, 200)
	accountRequest(t, f.h, "DELETE", api, "", f.alice, 200)
	get("dist/app.zip", nil, 404)
}

func TestBuildBotLiveLog(t *testing.T) {
	f := newRBACFixture(t)
	_, project := createBuildBotFixture(t, f)
	run := Record{ID: randomID(), Kind: buildBotRunKind, Parent: project.ID, ProjectID: project.ID, WorkspaceID: project.WorkspaceID,
		Status: "running", BuildResult: &store.BuildBotResult{Ref: "refs/heads/main"}}
	if err := f.a.store.Save(run); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(f.h)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, server.URL+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {f.alice.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	read := func(kind string) Record {
		t.Helper()
		var msg struct {
			Type string
			Data Record
		}
		if err := wsjson.Read(ctx, c, &msg); err != nil || msg.Type != kind {
			t.Fatalf("expected %s: %+v, %v", kind, msg, err)
		}
		return msg.Data
	}
	read("ready")
	if err := wsjson.Write(ctx, c, map[string]string{"type": "subscribe", "id": "log", "topic": "build_bot_log",
		"workspace_id": project.WorkspaceID, "project_id": project.ID, "run_id": run.ID}); err != nil {
		t.Fatal(err)
	}
	if initial := read("snapshot"); initial.ID != run.ID {
		t.Fatal(initial)
	}
	run.Log = "building package\n"
	if err := f.a.store.Save(run); err != nil {
		t.Fatal(err)
	}
	if update := read("snapshot"); update.Log != run.Log {
		t.Fatal(update)
	}
}

func TestBuildBotWebhookFiltersAndDeduplicates(t *testing.T) {
	f := newRBACFixture(t)
	_, project := createBuildBotFixture(t, f)
	sha := strings.Repeat("a", 40)
	send := func(ref, sig string, status int) {
		t.Helper()
		body := `{"ref":"` + ref + `","after":"` + sha + `","repository":{"full_name":"team/desktop"}}`
		if sig != "invalid" {
			mac := hmac.New(sha256.New, []byte(project.WebhookSecret))
			mac.Write([]byte(body))
			sig = "sha256=" + hex.EncodeToString(mac.Sum(nil))
		}
		r := httptest.NewRequest("POST", "/api/webhooks/github/"+project.ID, strings.NewReader(body))
		r.Header.Set("X-Hub-Signature-256", sig)
		r.Header.Set("X-GitHub-Event", "push")
		r.Header.Set("X-GitHub-Delivery", "delivery")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d: %s", ref, w.Code, status, w.Body)
		}
	}
	event := githubWebhookEvent{Ref: "refs/tags/v1", After: sha}
	input, matched := buildBotPush(project, "push", "delivery", event)
	if !matched || input.Tag != "v1" {
		t.Fatal(input, matched)
	}
	existing := Record{ID: randomID(), Kind: buildBotRunKind, Parent: project.ID, ProjectID: project.ID,
		WorkspaceID: project.WorkspaceID, Commit: sha, Status: "queued", BuildResult: &input}
	if err := f.a.store.Save(existing); err != nil {
		t.Fatal(err)
	}
	send("refs/heads/main", "invalid", 401)
	send("refs/heads/main", "", 200)
	send("refs/tags/v1", "", 200)
	runs, err := f.a.store.BuildBotRecords(buildBotRunKind, project.ID)
	if err != nil || len(runs) != 1 || runs[0].BuildResult.Tag != "v1" || runs[0].Commit != sha {
		t.Fatal(runs, err)
	}
}

func TestBuildBotGitHubCommitStatusAndRelease(t *testing.T) {
	f := newRBACFixture(t)
	newFakeGitHub(t, f.a)
	configureGitHubApp(t, f)
	if _, w := connectGitHub(t, f, f.workspace.ID, f.alice); w.Code != http.StatusSeeOther ||
		!strings.Contains(w.Header().Get("Location"), "/integrations?connected=") {
		t.Fatal(w.Code, w.Body.String())
	}
	items, err := f.a.buildBotRepositories(f.workspace.ID)
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	payload, _ := json.Marshal(buildBotProjectInput{
		Name: "Desktop", GitHub: &store.GitHubSource{IntegrationID: items[0].IntegrationID, RepositoryID: items[0].ID},
		BuildBot: store.BuildBotConfig{Trigger: "tag", Source: "startship", GitHubStatus: true, GitHubRelease: true},
	})
	project := decodeBody[Record](t, accountRequest(t, f.h, "POST", "workspaces/"+f.workspace.ID+"/build-bots", string(payload), f.alice, 201).Body.Bytes())
	if project.Branch != "trunk" || project.GitHub.Repository != "my-org/private" {
		t.Fatal(project)
	}
	f.a.dashboardDomain = "build.example.test"
	requests := make(chan string, 16)
	sha := strings.Repeat("a", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/20/access_tokens":
			var body struct {
				RepositoryIDs []int64 `json:"repository_ids"`
				Permissions   map[string]string
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.RepositoryIDs) != 1 || body.RepositoryIDs[0] != 30 {
				t.Error("token was not scoped to the configured repository")
			}
			for key, value := range body.Permissions {
				requests <- key + ":" + value
			}
			reply(w, 201, map[string]string{"token": "fixture-token"})
		case "POST /repos/my-org/private/statuses/" + sha:
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil ||
				body["target_url"] != "https://build.example.test/#/workspace/"+project.WorkspaceID+"/build-bot/"+project.ID+"/runs?run=run" {
				t.Error("invalid status body")
			}
			requests <- body["state"]
			reply(w, 201, map[string]any{"id": 1})
		case "GET /repos/my-org/private/commits/tags/v1.0.0":
			reply(w, 200, map[string]string{"sha": sha})
		case "GET /repos/my-org/private/releases/tags/v1.0.0":
			http.NotFound(w, r)
		case "POST /repos/my-org/private/releases":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["tag_name"] != "v1.0.0" || body["target_commitish"] != sha {
				t.Error("release did not target the built tag and commit")
			}
			requests <- "release"
			reply(w, 201, map[string]any{"id": 44})
		case "POST /repos/my-org/private/releases/44/assets":
			var data bytes.Buffer
			_, _ = data.ReadFrom(r.Body)
			if r.URL.Query().Get("name") != "desktop.exe" || data.String() != "build output" ||
				r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("invalid release asset request")
			}
			requests <- "asset"
			reply(w, 201, map[string]any{"id": 2})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	f.a.githubAPIBase = srv.URL
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "desktop.exe"), []byte("build output"), 0600); err != nil {
		t.Fatal(err)
	}
	run := Record{ID: "run", Commit: sha, BuildResult: &store.BuildBotResult{Tag: "v1.0.0",
		Artifacts: []store.BuildBotArtifact{{Path: "desktop.exe", Bytes: 12}}}}
	for _, state := range []string{"pending", "success", "failure"} {
		if err := f.a.buildBotGitHubStatus(context.Background(), project, run, state); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.a.publishBuildBotRelease(context.Background(), project, run, dir); err != nil {
		t.Fatal(err)
	}
	close(requests)
	var got []string
	for value := range requests {
		got = append(got, value)
	}
	if strings.Join(got, ",") != "statuses:write,pending,statuses:write,success,statuses:write,failure,contents:write,release,asset" {
		t.Fatal(got)
	}
}
