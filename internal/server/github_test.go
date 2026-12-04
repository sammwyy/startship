package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestGitHubAppSetupRepositoriesAndConnectionScope(t *testing.T) {
	a := testServer(t)
	uid, err := a.createUser("github-owner", "password123")
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("Authorization")
		switch r.Method + " " + r.URL.Path {
		case "POST /app-manifests/manifest-code/conversions":
			reply(w, 201, map[string]any{"id": 10, "slug": "startship-test", "pem": raw, "webhook_secret": "fixture-secret", "client_id": "fixture-client", "client_secret": "fixture-client-secret"})
		case "GET /app/installations":
			if strings.Count(token, ".") != 2 {
				t.Error("missing App JWT")
			}
			reply(w, 200, []map[string]any{{"id": 20, "account": map[string]string{"login": "my-org"}}})
		case "GET /app/installations/20":
			if strings.Count(token, ".") != 2 {
				t.Error("missing App JWT")
			}
			reply(w, 200, map[string]any{"id": 20, "account": map[string]string{"login": "my-org"}})
		case "POST /app/installations/20/access_tokens":
			if strings.Count(token, ".") != 2 {
				t.Error("missing App JWT")
			}
			var body struct {
				RepositoryIDs []int64 `json:"repository_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body.RepositoryIDs) > 0 && body.RepositoryIDs[0] != 30 {
				t.Error("token was not scoped to repository")
			}
			reply(w, 201, map[string]string{"token": "fixture-installation-token"})
		case "GET /installation/repositories", "GET /repos/my-org/private":
			if token != "Bearer fixture-installation-token" {
				t.Error("missing installation authentication")
			}
			repo := githubRepository{ID: 30, Name: "my-org/private", Branch: "trunk", Private: true}
			if r.URL.Path == "/installation/repositories" {
				reply(w, 200, map[string]any{"repositories": []githubRepository{repo}})
			} else {
				reply(w, 200, repo)
			}
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	a.githubAPIBase = api.URL
	h := a.api()
	call := func(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	login := call("POST", "/api/login", `{"username":"github-owner","password":"password123"}`)
	if login.Code != 200 {
		t.Fatal(login.Code, login.Body.String())
	}
	cookies := login.Result().Cookies()
	connect := call("POST", "/api/me/github/connect", `{"organization":"my-org"}`, cookies...)
	var link struct{ URL string }
	if err := json.Unmarshal(connect.Body.Bytes(), &link); err != nil || connect.Code != 200 {
		t.Fatal(connect.Code, connect.Body.String(), err)
	}
	launch := call("GET", link.URL, "")
	if launch.Code != 200 || !strings.Contains(launch.Body.String(), "/organizations/my-org/settings/apps/new") || !strings.Contains(launch.Body.String(), "pull_requests") {
		t.Fatal(launch.Code, launch.Body.String())
	}
	callback := strings.TrimSuffix(link.URL, "launch") + "callback?code=manifest-code&state=" + launch.Result().Cookies()[0].Value
	if w := call("GET", callback, ""); w.Code != 400 {
		t.Fatal("callback accepted without launch cookie", w.Code)
	}
	if w := call("GET", callback, "", launch.Result().Cookies()...); w.Code != 303 || !strings.HasSuffix(w.Header().Get("Location"), "/startship-test/installations/new") {
		t.Fatal(w.Code, w.Body.String())
	}
	app, err := a.githubApp("user_id", uid)
	if err != nil {
		t.Fatal(err)
	}
	installed := call("GET", "/api/github/setup/"+app.Hook+"/installed?installation_id=20", "")
	if location := installed.Header().Get("Location"); installed.Code != http.StatusSeeOther || location != "/#/account/connections" {
		t.Fatalf("installation callback: status %d, Location %q", installed.Code, location)
	}
	public := call("GET", "/api/me/github", "", cookies...)
	if public.Code != 200 || !strings.Contains(public.Body.String(), "startship-test") || strings.Contains(public.Body.String(), "fixture-") {
		t.Fatal(public.Code, public.Body.String())
	}
	if !strings.Contains(public.Body.String(), `"accounts":["my-org"]`) {
		t.Fatal("missing installed account:", public.Body.String())
	}
	repos := call("GET", "/api/me/github/repos", "", cookies...)
	if repos.Code != 200 || !strings.Contains(repos.Body.String(), `"private":true`) || !strings.Contains(repos.Body.String(), "my-org/private") || strings.Contains(repos.Body.String(), "fixture-") {
		t.Fatal(repos.Code, repos.Body.String())
	}
	workspace := a.store.List("workspaces", uid)[0]
	project := call("POST", "/api/projects", `{"name":"private","workspace_id":"`+workspace.ID+`","github":{"installation_id":20,"repository_id":30,"repository":"my-org/private","hook_id":"forged"}}`, cookies...)
	var record Record
	if err := json.Unmarshal(project.Body.Bytes(), &record); err != nil || project.Code != 200 || record.GitHub == nil || record.GitHub.HookID == "forged" || record.Branch != "trunk" || record.GitToken != "" {
		t.Fatal(project.Code, project.Body.String(), err)
	}
	if w := call("PATCH", "/api/projects/"+record.ID, `{"GITHUB":{"hook_id":"forged"}}`, cookies...); w.Code != 400 {
		t.Fatal("non-canonical credential reference bypassed source validation", w.Code)
	}
	if w := call("DELETE", "/api/me/github", "", cookies...); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := a.clone(record, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "GitHub connection is unavailable") {
		t.Fatalf("clone disconnected: %v", err)
	}
}

func TestGitHubAppWebhooksRouteDeduplicateAndFilter(t *testing.T) {
	a := testServer(t)
	if _, err := a.store.DB.Exec("INSERT INTO github_apps VALUES('user','hook',1,'slug','key','fixture-secret','','')"); err != nil {
		t.Fatal(err)
	}
	add := func(id string, repoID int64, install int64) chan string {
		p := Record{ID: id, Kind: "projects", GitURL: "https://github.com/org/repo.git", Branch: "main", AutoDeploy: true, Previews: true,
			GitHub:         &store.GitHubSource{HookID: "hook", InstallationID: install, RepositoryID: repoID},
			WebhookFilters: &store.WebhookFilters{Branches: []string{"main", "feat/**"}, IncludePaths: []string{"src/**"}, ExcludePaths: []string{"src/docs/**"}}}
		if err := a.store.Save(p); err != nil {
			t.Fatal(err)
		}
		seedProduction(t, a, p.ID)
		q := make(chan string, 10)
		a.queues["project:"+id] = q
		return q
	}
	first, second, other, differentInstall := add("first", 3, 2), add("second", 3, 2), add("other", 4, 2), add("different", 3, 9)
	h := a.api()
	deliver := func(kind, delivery, body, secret string) int {
		r := httptest.NewRequest("POST", "/api/webhooks/github/apps/hook", strings.NewReader(body))
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		r.Header.Set("X-GitHub-Event", kind)
		r.Header.Set("X-GitHub-Delivery", delivery)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	body := `{"repository":{"id":3},"installation":{"id":2},"ref":"refs/heads/main","commits":[{"removed":["src/a.go"]}],"head_commit":{"message":"Deploy"}}`
	if got := deliver("push", "1", body, "wrong"); got != 401 {
		t.Fatal(got)
	}
	if got := deliver("push", "1", body, "fixture-secret"); got != 202 {
		t.Fatal(got)
	}
	if got := deliver("push", "1", body, "fixture-secret"); got != 200 {
		t.Fatal(got)
	}
	for index, ignore := range []string{
		strings.ReplaceAll(body, "Deploy", "Deploy [CI SKIP]"),
		strings.ReplaceAll(body, "src/a.go", "src/docs/a.md"),
		strings.ReplaceAll(body, "src/a.go", "README.md"),
		strings.ReplaceAll(body, "refs/heads/main", "refs/heads/unmatched"),
	} {
		if got := deliver("push", string(rune('2'+index)), ignore, "fixture-secret"); got != 200 {
			t.Fatal(got)
		}
	}
	preview := strings.ReplaceAll(body, "refs/heads/main", "refs/heads/feat/my/topic")
	if got := deliver("push", "preview", preview, "fixture-secret"); got != 202 {
		t.Fatal(got)
	}
	if len(first) != 2 || len(second) != 2 || len(other) != 0 || len(differentInstall) != 0 {
		t.Fatal(len(first), len(second), len(other), len(differentInstall))
	}
	if got := deliver("delete", "delete", `{"repository":{"id":3},"installation":{"id":2},"ref_type":"branch","ref":"feat/my/topic"}`, "fixture-secret"); got != 200 || len(a.previews("first")) != 0 {
		t.Fatal(got, a.previews("first"))
	}
}

func TestWebhookGlobAndSkipMarkerOverride(t *testing.T) {
	empty := []string{}
	f := &store.WebhookFilters{SkipMarkers: &empty, IncludePaths: []string{"src/**/x?.go"}}
	event := githubWebhookEvent{HeadCommit: &githubCommit{Message: "[skip ci]", Added: []string{"src/x1.go"}}}
	if !webhookPushAllowed(f, "main", event) || webhookPushAllowed(nil, "main", event) {
		t.Fatal("explicit empty markers should override defaults and ** should match zero directories")
	}
	if webhookPushAllowed(&store.WebhookFilters{ExcludePaths: []string{"docs/**"}}, "main", githubWebhookEvent{}) {
		t.Fatal("a path filter requires at least one reported changed file")
	}
	if err := validateWebhookFilters(&store.WebhookFilters{Branches: []string{"release/["}}); err == nil {
		t.Fatal("accepted invalid glob")
	}
}
