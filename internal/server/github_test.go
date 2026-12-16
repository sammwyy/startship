package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

type fakeGitHub struct {
	mu               sync.Mutex
	orgRole          string
	orgState         string
	membershipStatus int
	appPermissions   map[string]string
	repos            []githubRepository
	tokenBody        []map[string]any
	manifestPEM      string
}

func newFakeGitHub(t *testing.T, a *Server) *fakeGitHub {
	f := &fakeGitHub{
		orgRole: "admin", orgState: "active",
		appPermissions: map[string]string{"contents": "read", "metadata": "read", "members": "read"},
		repos:          []githubRepository{{ID: 30, Name: "my-org/private", Branch: "trunk", Private: true}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		auth := r.Header.Get("Authorization")
		switch r.Method + " " + r.URL.Path {
		case "POST /app-manifests/manifest-code/conversions":
			if auth != "" || f.manifestPEM == "" {
				t.Error("unexpected manifest conversion")
				http.NotFound(w, r)
				return
			}
			reply(w, 201, map[string]any{"id": 1, "slug": "startship-test", "client_id": "client-id", "client_secret": "fixture-client-secret", "webhook_secret": "fixture-webhook-secret", "pem": f.manifestPEM})
		case "POST /login/oauth/access_token":
			if r.FormValue("client_secret") != "fixture-client-secret" || r.FormValue("code") == "" {
				http.Error(w, "bad", 401)
				return
			}
			reply(w, 200, map[string]string{"access_token": "fixture-user-token"})
		case "GET /user":
			reply(w, 200, githubAccount{ID: 99, Login: "octo", Type: "User"})
		case "GET /user/installations":
			reply(w, 200, map[string]any{"installations": []map[string]any{{"id": 20, "app_id": 1}}})
		case "GET /user/memberships/orgs/my-org":
			if auth != "Bearer fixture-user-token" {
				t.Error("organization membership must be checked using the installer's user token")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if f.membershipStatus != 0 {
				w.WriteHeader(f.membershipStatus)
				return
			}
			reply(w, 200, map[string]string{"state": f.orgState, "role": f.orgRole})
		case "DELETE /applications/client-id/token":
			w.WriteHeader(204)
		case "GET /app":
			reply(w, 200, map[string]any{"id": 1, "slug": "startship-test", "name": "Startship Test"})
		case "GET /app/installations":
			reply(w, 200, []githubInstallation{})
		case "GET /app/installations/20":
			if !strings.HasPrefix(auth, "Bearer ey") {
				http.Error(w, "jwt", 401)
				return
			}
			reply(w, 200, map[string]any{"id": 20, "app_id": 1, "account": map[string]any{"id": 7, "login": "my-org", "type": "Organization"}, "permissions": f.appPermissions, "repository_selection": "selected"})
		case "POST /app/installations/20/access_tokens":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.tokenBody = append(f.tokenBody, body)
			reply(w, 201, map[string]string{"token": "fixture-installation-token"})
		case "GET /installation/repositories":
			reply(w, 200, map[string]any{"repositories": f.repos})
		case "GET /repositories/30":
			reply(w, 200, githubRepository{ID: 30, Name: "my-org/private", Branch: "trunk", Private: true})
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	a.githubAPIBase, a.githubWebBase = srv.URL, srv.URL
	return f
}

func githubTestPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func configureGitHubApp(t *testing.T, f rbacFixture) {
	t.Helper()
	raw := githubTestPEM(t)
	body, _ := json.Marshal(map[string]any{"app_id": 1, "slug": "startship-test", "client_id": "client-id", "client_secret": "fixture-client-secret", "private_key": raw, "webhook_secret": "fixture-webhook-secret"})
	accountRequest(t, f.h, "PUT", "system/github-app", string(body), f.alice, 403)
	w := accountRequest(t, f.h, "PUT", "system/github-app", string(body), f.root, 200)
	if strings.Contains(w.Body.String(), "fixture-") || strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Fatal("registration response leaked a secret:", w.Body.String())
	}
	var stored string
	f.a.store.DB.QueryRow("SELECT string_agg(convert_from(ciphertext,'SQL_ASCII'),'') FROM secret_versions").Scan(&stored)
	if strings.Contains(stored, "fixture-") {
		t.Fatal("secrets are stored in plaintext")
	}
}

func connectGitHub(t *testing.T, f rbacFixture, workspace string, cookie *http.Cookie) (string, *httptest.ResponseRecorder) {
	t.Helper()
	attempt := decodeBody[map[string]any](t, accountRequest(t, f.h, "POST", "workspaces/"+workspace+"/integrations/github/connect", "{}", cookie, 201).Body.Bytes())
	link, _ := url.Parse(attempt["url"].(string))
	state := link.Query().Get("state")
	if !strings.HasSuffix(link.Path, "/apps/startship-test/installations/new") || state == "" {
		t.Fatal("unexpected install URL", link)
	}
	r := httptest.NewRequest("GET", "/api/integrations/github/callback?installation_id=20&setup_action=install&code=oauth-code&state="+url.QueryEscape(state), nil)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return state, w
}

func TestGitHubOrganizationOwnerWithoutMembersPermission(t *testing.T) {
	f := newRBACFixture(t)
	gh := newFakeGitHub(t, f.a)
	configureGitHubApp(t, f)
	gh.mu.Lock()
	delete(gh.appPermissions, "members")
	gh.membershipStatus = 403
	gh.mu.Unlock()
	_, w := connectGitHub(t, f, f.workspace.ID, f.alice)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "needs read access to organization Members") {
		t.Fatalf("owner did not receive the missing permission diagnosis: %d %s", w.Code, w.Body.String())
	}
}

func TestConnectExistingGitHubOrganizationInstallation(t *testing.T) {
	f := newRBACFixture(t)
	gh := newFakeGitHub(t, f.a)
	configureGitHubApp(t, f)
	base := "workspaces/" + f.workspace.ID + "/integrations/github/connect"
	for _, id := range []string{"", "0", "not-an-id"} {
		accountRequest(t, f.h, "POST", base+"?installation_id="+id, "{}", f.alice, 400)
	}

	for _, tc := range []struct {
		name, state, message string
		membershipStatus     int
		status               int
	}{
		{"membership API denied", "active", "could not verify GitHub organization ownership", 403, 400},
		{"pending owner", "pending", "only an owner", 0, 400},
		{"missing membership fields", "", "only an owner", 0, 400},
		{"active owner", "active", "", 0, 303},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh.mu.Lock()
			gh.orgState, gh.membershipStatus = tc.state, tc.membershipStatus
			gh.mu.Unlock()
			attempt := decodeBody[githubConnectAttempt](t, accountRequest(t, f.h, "POST", base+"?installation_id=20", "{}", f.alice, 201).Body.Bytes())
			auth, err := url.Parse(attempt.URL)
			if err != nil || auth.Path != "/login/oauth/authorize" || auth.Query().Get("client_id") != "client-id" || auth.Query().Get("state") == "" {
				t.Fatalf("unexpected existing-installation authorization URL: %q", attempt.URL)
			}
			callback := strings.TrimPrefix(githubCallbackPath, "/api/") + "?code=oauth-code&installation_id=99&state=" + url.QueryEscape(auth.Query().Get("state"))
			w := accountRequest(t, f.h, "GET", callback, "", f.alice, tc.status)
			integrations, err := f.a.githubIntegrations(f.workspace.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.status == 303 {
				if len(integrations) != 1 || integrations[0].InstallationID != 20 || integrations[0].Status != "active" {
					t.Fatalf("installation not connected: %+v", integrations)
				}
			} else if len(integrations) != 0 || !strings.Contains(w.Body.String(), tc.message) {
				t.Fatalf("unexpected failed attempt: %s, integrations %+v", w.Body, integrations)
			}
			accountRequest(t, f.h, "GET", callback, "", f.alice, 400)
		})
	}
}

func signedGitHubDelivery(t *testing.T, h http.Handler, kind, delivery, body, secret string) int {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/webhooks/github/app", strings.NewReader(body))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	r.Header.Set("X-GitHub-Event", kind)
	r.Header.Set("X-GitHub-Delivery", delivery)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestWorkspaceGitHubIntegrationLifecycle(t *testing.T) {
	f := newRBACFixture(t)
	gh := newFakeGitHub(t, f.a)
	ws := f.workspace.ID
	accountRequest(t, f.h, "POST", "workspaces/"+ws+"/integrations/github/connect", "{}", f.alice, 409)
	configureGitHubApp(t, f)
	if w := accountRequest(t, f.h, "POST", "system/github-app/test", "", f.root, 200); !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatal(w.Body.String())
	}
	accountRequest(t, f.h, "GET", "workspaces/"+ws+"/integrations", "", f.bob, 404)
	f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, ws, 201)
	accountRequest(t, f.h, "GET", "workspaces/"+ws+"/integrations", "", f.bob, 403)
	accountRequest(t, f.h, "POST", "workspaces/"+ws+"/integrations/github/connect", "{}", f.bob, 403)

	gh.orgRole = "member"
	state, w := connectGitHub(t, f, ws, f.alice)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "owner of the GitHub organization") {
		t.Fatal("non-owner connected an organization installation", w.Code, w.Body.String())
	}
	reuse := httptest.NewRecorder()
	f.h.ServeHTTP(reuse, httptest.NewRequest("GET", "/api/integrations/github/callback?installation_id=20&code=x&state="+url.QueryEscape(state), nil))
	if reuse.Code != 400 || !strings.Contains(reuse.Body.String(), "already used") {
		t.Fatal("connection state was reusable", reuse.Code)
	}
	gh.orgRole = "admin"
	if _, w = connectGitHub(t, f, ws, f.alice); w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "/workspace/"+ws+"/integrations?connected=") {
		t.Fatal(w.Code, w.Body.String())
	}
	list := decodeBody[struct {
		Integrations []githubIntegration `json:"integrations"`
	}](t, accountRequest(t, f.h, "GET", "workspaces/"+ws+"/integrations", "", f.alice, 200).Body.Bytes())
	if len(list.Integrations) != 1 || list.Integrations[0].Status != "active" || list.Integrations[0].AccountLogin != "my-org" || list.Integrations[0].Repositories != 1 || list.Integrations[0].ConnectedActor != "alice" {
		t.Fatalf("%+v", list.Integrations)
	}
	integ := list.Integrations[0]
	staging := decodeBody[environmentRead](t, accountRequest(t, f.h, "POST", "projects/"+f.project.ID+"/environments",
		`{"name":"Staging","ref_kind":"branch","source_ref":"trunk","auto_deploy":true}`, f.alice, 200).Body.Bytes())

	rootWS := f.a.store.List("workspaces", f.rootID)[0].ID
	if _, w = connectGitHub(t, f, rootWS, f.root); w.Code != 400 || !strings.Contains(w.Body.String(), "another workspace") {
		t.Fatal("installation was taken over by another workspace", w.Code, w.Body.String())
	}
	rootProject := decodeBody[Record](t, accountRequest(t, f.h, "POST", "projects", `{"name":"other","workspace_id":"`+rootWS+`"}`, f.root, 200).Body.Bytes())
	accountRequest(t, f.h, "PUT", "projects/"+rootProject.ID+"/source", `{"integration_id":"`+integ.ID+`","repository_id":30}`, f.root, 400)
	accountRequest(t, f.h, "GET", "projects/"+f.project.ID+"/source/repositories", "", f.bob, 403)

	repos := decodeBody[struct {
		Repositories []githubRepositoryEntry `json:"repositories"`
	}](t, accountRequest(t, f.h, "GET", "projects/"+f.project.ID+"/source/repositories?integration_id="+integ.ID, "", f.alice, 200).Body.Bytes())
	if len(repos.Repositories) != 1 || repos.Repositories[0].ID != 30 {
		t.Fatalf("%+v", repos)
	}
	accountRequest(t, f.h, "PUT", "projects/"+f.project.ID+"/source", `{"integration_id":"`+integ.ID+`","repository_id":31}`, f.alice, 400)
	project := decodeBody[Record](t, accountRequest(t, f.h, "PUT", "projects/"+f.project.ID+"/source", `{"integration_id":"`+integ.ID+`","repository_id":30}`, f.alice, 200).Body.Bytes())
	if project.GitHub == nil || project.GitHub.Repository != "my-org/private" || project.Branch != "trunk" || project.GitToken != "" {
		t.Fatalf("%+v", project)
	}
	last := gh.tokenBody[len(gh.tokenBody)-1]
	if ids, _ := json.Marshal(last["repository_ids"]); string(ids) != "[30]" || last["permissions"].(map[string]any)["contents"] != "read" {
		t.Fatalf("token was not scoped to the repository: %v", last)
	}

	for _, q := range []string{"DELETE FROM sessions WHERE user_id=?", "DELETE FROM role_assignments WHERE user_id=?", "DELETE FROM users WHERE id=?"} {
		if _, err := f.a.store.DB.Exec(q, f.aliceID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.a.githubSourceFor(project.ID); err != nil {
		t.Fatal("source did not survive removal of the connecting user:", err)
	}

	p, _ := f.a.store.Get(project.ID)
	p.AutoDeploy = true
	if err := f.a.store.Save(p); err != nil {
		t.Fatal(err)
	}
	queue := make(chan string, 4)
	deploymentChannels(f.a)["project:"+p.ID] = queue
	stagingQueue := make(chan string, 4)
	deploymentChannels(f.a)["project:"+p.ID+":"+staging.ID] = stagingQueue
	sha := strings.Repeat("ab", 20)
	push := `{"ref":"refs/heads/trunk","after":"` + sha + `","repository":{"id":30,"full_name":"my-org/renamed"},"installation":{"id":20},"head_commit":{"message":"ship"},"sender":{"login":"octo"}}`
	secret := "fixture-webhook-secret"
	if code := signedGitHubDelivery(t, f.h, "push", "d1", push, "wrong"); code != 401 {
		t.Fatal(code)
	}
	if code := signedGitHubDelivery(t, f.h, "push", "d1", push, secret); code != 202 {
		t.Fatal(code)
	}
	if code := signedGitHubDelivery(t, f.h, "push", "d1", push, secret); code != 200 {
		t.Fatal("duplicate delivery was queued", code)
	}
	unbound := strings.Replace(push, `"installation":{"id":20}`, `"installation":{"id":77}`, 1)
	signedGitHubDelivery(t, f.h, "push", "d2", unbound, secret)
	var payload string
	f.a.store.DB.QueryRow("SELECT payload FROM github_deliveries WHERE delivery_id='d1'").Scan(&payload)
	if strings.Contains(payload, "octo") {
		t.Fatal("delivery stored fields outside the allowlist")
	}
	f.a.processGitHubDeliveries(context.Background())
	select {
	case id := <-queue:
		if d, _ := f.a.store.Get(id); d.Commit != sha {
			t.Fatalf("deploy did not pin the signed SHA: %q", d.Commit)
		}
	case <-time.After(time.Second):
		t.Fatal("push did not queue a deployment")
	}
	select {
	case id := <-stagingQueue:
		if d, _ := f.a.store.Get(id); d.Commit != sha || d.EnvironmentID != staging.ID || d.GitHub == nil {
			t.Fatalf("Staging deployment did not preserve its target and signed GitHub source: commit=%q environment=%q hasGitHub=%t", d.Commit, d.EnvironmentID, d.GitHub != nil)
		}
	case <-time.After(time.Second):
		t.Fatal("push did not queue a Staging deployment")
	}
	if len(queue) != 0 || len(stagingQueue) != 0 {
		t.Fatal("unbound installation or duplicate routed a deploy")
	}
	if p, _ = f.a.store.Get(project.ID); p.GitHub.Repository != "my-org/renamed" {
		t.Fatal("repository rename was not applied", p.GitHub.Repository)
	}
	var states string
	f.a.store.DB.QueryRow("SELECT string_agg(state,',' ORDER BY received_at,delivery_id) FROM github_deliveries").Scan(&states)
	if states != "processed,processed" {
		t.Fatal(states)
	}

	gh.repos = nil
	signedGitHubDelivery(t, f.h, "installation_repositories", "d3", `{"action":"removed","installation":{"id":20}}`, secret)
	f.a.processGitHubDeliveries(context.Background())
	if _, err := f.a.githubSourceFor(project.ID); !errors.Is(err, errSourceUnavailable) {
		t.Fatal("lost repository access was not classified:", err)
	}
	var lost int
	f.a.store.DB.QueryRow("SELECT count(*) FROM audit_log WHERE action='integration.github.access_lost'").Scan(&lost)
	if lost != 1 {
		t.Fatal("lost access was not audited", lost)
	}
	accountRequest(t, f.h, "PUT", "system/github-app", `{"app_id":2,"slug":"startship-test","client_id":"client-id"}`, f.root, 409)
	removed := decodeBody[map[string]bool](t, accountRequest(t, f.h, "DELETE", "workspaces/"+ws+"/integrations/"+integ.ID, "", f.root, 200).Body.Bytes())
	var status string
	f.a.store.DB.QueryRow("SELECT status FROM github_integrations WHERE id=?", integ.ID).Scan(&status)
	if removed["removed"] || status != "disconnected" {
		t.Fatal("disconnect removed an integration that projects still reference", removed, status)
	}
	if err := f.a.clone(p, t.TempDir(), nil); !errors.Is(err, errSourceUnavailable) {
		t.Fatal(err)
	}
}

func TestGitHubSourceRequiresSameWorkspaceIntegration(t *testing.T) {
	a := testServer(t)
	ws := Record{ID: "ws-a", Kind: "workspaces", Name: "a"}
	other := Record{ID: "ws-b", Kind: "workspaces", Name: "b"}
	for _, r := range []Record{ws, other} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	a.store.DB.Exec("INSERT INTO secret_versions(id,purpose,key_id,nonce,ciphertext,created_at) VALUES('k','x','x','\\x00','\\x00',0)")
	a.store.DB.Exec("INSERT INTO github_app_registration VALUES(1,1,'c','s','k','k',NULL,0)")
	if _, err := a.store.DB.Exec("INSERT INTO github_integrations(id,workspace_id,registration_id,installation_id,account_id,account_login,account_type,status,connected_at,connected_actor) VALUES('i','ws-b',1,5,1,'o','User','active',0,'x')"); err != nil {
		t.Fatal(err)
	}
	a.store.DB.Exec("INSERT INTO github_repositories VALUES('i',9,'o/r','main',0,1,0)")
	p := Record{ID: "p", Kind: "projects", Parent: "ws-a", WorkspaceID: "ws-a", Name: "p", GitURL: githubCloneURL("o/r"), Branch: "main", GitHub: &store.GitHubSource{IntegrationID: "i", RepositoryID: 9, Repository: "o/r"}}
	if err := a.store.Save(p); err == nil {
		t.Fatal("a project bound to another workspace's integration")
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

func TestGitHubWorkspaceAvatarSync(t *testing.T) {
	f := newRBACFixture(t)
	newFakeGitHub(t, f.a)
	configureGitHubApp(t, f)
	ws := f.workspace.ID

	// Before connecting GitHub, workspace has no synced avatar_url.
	list := decodeBody[[]apiRecord](t, accountRequest(t, f.h, "GET", "workspaces", "", f.root, 200).Body.Bytes())
	findWS := func(records []apiRecord) apiRecord {
		for _, r := range records {
			if r.ID == ws {
				return r
			}
		}
		t.Fatalf("workspace %s not found", ws)
		return apiRecord{}
	}
	if got := findWS(list).AvatarURL; got != "" {
		t.Fatalf("expected empty avatar_url before GitHub connection, got %q", got)
	}

	// Connect organization installation (fakeGitHub returns no explicit avatar_url, so fallback <githubWeb>/my-org.png?size=128 is used).
	_, w := connectGitHub(t, f, ws, f.root)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("connect failed: %d %s", w.Code, w.Body.String())
	}
	integResp := decodeBody[struct {
		AppSlug             string              `json:"app_slug"`
		AvatarIntegrationID string              `json:"avatar_integration_id"`
		Integrations        []githubIntegration `json:"integrations"`
	}](t, accountRequest(t, f.h, "GET", "workspaces/"+ws+"/integrations", "", f.root, 200).Body.Bytes())
	if integResp.AppSlug != "startship-test" || len(integResp.Integrations) != 1 {
		t.Fatalf("unexpected integrations response: %+v", integResp)
	}
	orgInteg := integResp.Integrations[0]
	expectedFallback := f.a.githubWeb() + "/my-org.png?size=128"
	if orgInteg.AccountAvatarURL != expectedFallback {
		t.Fatalf("expected fallback account_avatar_url %q, got %q", expectedFallback, orgInteg.AccountAvatarURL)
	}
	if integResp.AvatarIntegrationID != orgInteg.ID {
		t.Fatalf("expected avatar_integration_id %q, got %q", orgInteg.ID, integResp.AvatarIntegrationID)
	}
	list = decodeBody[[]apiRecord](t, accountRequest(t, f.h, "GET", "workspaces", "", f.root, 200).Body.Bytes())
	if got := findWS(list).AvatarURL; got != expectedFallback {
		t.Fatalf("expected workspace avatar_url %q, got %q", expectedFallback, got)
	}

	// Add an earlier User installation with explicit https avatar_url; Organization should still take precedence.
	userAvatar := "https://avatars.githubusercontent.com/u/99?v=4"
	if _, err := f.a.store.DB.Exec(`INSERT INTO github_integrations(id,workspace_id,registration_id,installation_id,account_id,account_login,account_type,status,metadata,connected_at,connected_actor)
		VALUES('user-integ',?,1,21,99,'octo','User','active',?,1,'alice')`,
		ws, `{"repository_selection":"all","avatar_url":"`+userAvatar+`"}`); err != nil {
		t.Fatal(err)
	}
	list = decodeBody[[]apiRecord](t, accountRequest(t, f.h, "GET", "workspaces", "", f.root, 200).Body.Bytes())
	if got := findWS(list).AvatarURL; got != expectedFallback {
		t.Fatalf("expected Organization avatar %q to take precedence over User avatar, got %q", expectedFallback, got)
	}

	// Disconnecting the org installation should fall back to the active User installation's explicit avatar_url.
	accountRequest(t, f.h, "DELETE", "workspaces/"+ws+"/integrations/"+orgInteg.ID, "", f.root, 200)
	list = decodeBody[[]apiRecord](t, accountRequest(t, f.h, "GET", "workspaces", "", f.root, 200).Body.Bytes())
	if got := findWS(list).AvatarURL; got != userAvatar {
		t.Fatalf("expected fallback to active User avatar %q, got %q", userAvatar, got)
	}

	// Disconnecting the remaining installation clears the workspace avatar_url.
	accountRequest(t, f.h, "DELETE", "workspaces/"+ws+"/integrations/user-integ", "", f.root, 200)
	list = decodeBody[[]apiRecord](t, accountRequest(t, f.h, "GET", "workspaces", "", f.root, 200).Body.Bytes())
	if got := findWS(list).AvatarURL; got != "" {
		t.Fatalf("expected cleared avatar_url after disconnecting all integrations, got %q", got)
	}
}
