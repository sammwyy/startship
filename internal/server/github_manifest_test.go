package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

const manifestEndpoint = "system/github-app/manifest"

func testGitHubManifestStart(t *testing.T, f rbacFixture, cookie *http.Cookie, in map[string]string) (string, string, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(in)
	w := accountRequest(t, f.h, "POST", manifestEndpoint, string(body), cookie, 201)
	v := decodeBody[struct {
		URL      string         `json:"url"`
		Manifest map[string]any `json:"manifest"`
	}](t, w.Body.Bytes())
	launch, err := url.Parse(v.URL)
	if err != nil || launch.Query().Get("state") == "" {
		t.Fatal("invalid GitHub manifest launch URL", v.URL)
	}
	return launch.Path, launch.Query().Get("state"), v.Manifest
}

func TestGitHubManifestConnectsWorkspace(t *testing.T) {
	t.Setenv("STARTSHIP_TRUSTED_PROXIES", "192.0.2.1/32")
	f := newRBACFixture(t)
	gh := newFakeGitHub(t, f.a)
	gh.manifestPEM = githubTestPEM(t)
	session := accountRequest(t, f.h, "POST", "login", `{"username":"root","password":"password123"}`, nil, 200).Result().Cookies()
	workspace := f.workspace.ID
	accountRequest(t, f.h, "POST", manifestEndpoint, "{}", f.alice, 403)
	accountRequest(t, f.h, "POST", manifestEndpoint, `{"organization":"../bad"}`, session[0], 400)
	accountRequest(t, f.h, "POST", manifestEndpoint, `{"workspace_id":"missing"}`, session[0], 404)
	path, state, manifest := testGitHubManifestStart(t, f, session[0], map[string]string{"workspace_id": workspace, "organization": "my-org"})
	origin := "https://example.com"
	if path != "/organizations/my-org/settings/apps/new" || !strings.HasPrefix(manifest["name"].(string), "Startship-") ||
		manifest["url"] != origin || manifest["public"] != true || manifest["redirect_url"] != origin+githubManifestCallbackPath ||
		manifest["setup_url"] != origin+githubCallbackPath || !reflect.DeepEqual(manifest["callback_urls"], []any{origin + githubCallbackPath}) ||
		!reflect.DeepEqual(manifest["hook_attributes"], map[string]any{"url": origin + "/api/webhooks/github/app", "active": true}) ||
		!reflect.DeepEqual(manifest["default_permissions"], map[string]any{"contents": "read", "metadata": "read", "pull_requests": "read", "members": "read"}) ||
		!reflect.DeepEqual(manifest["default_events"], []any{"push", "delete", "pull_request"}) {
		t.Fatal("unexpected GitHub manifest", path, manifest)
	}
	callback := strings.TrimPrefix(githubManifestCallbackPath, "/api/") + "?code=manifest-code&state="
	accountRequest(t, f.h, "GET", callback+"wrong", "", session[0], 400)
	accountRequest(t, f.h, "GET", callback+state, "", nil, 403)
	accountRequest(t, f.h, "GET", callback+state, "", f.root, 400)
	accountRequest(t, f.h, "GET", callback+state, "", f.alice, 403)
	_, expired, _ := testGitHubManifestStart(t, f, session[0], nil)
	if _, err := f.a.store.DB.Exec("UPDATE github_app_manifest_attempts SET expires_at=0 WHERE state_digest=?", digestToken(expired)); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, f.h, "GET", callback+expired, "", session[0], 400)
	_, competing, _ := testGitHubManifestStart(t, f, session[0], nil)
	w := accountRequest(t, f.h, "GET", callback+state, "", session[1], 303)
	install, err := url.Parse(w.Header().Get("Location"))
	if err != nil || install.Path != "/apps/startship-test/installations/new" || install.Query().Get("state") == "" {
		t.Fatal("unexpected installation redirect", install)
	}
	accountRequest(t, f.h, "GET", callback+state, "", session[0], 400)
	w = accountRequest(t, f.h, "GET", callback+competing, "", session[0], 303)
	if !strings.HasPrefix(w.Header().Get("Location"), "/#/system/github?error=") {
		t.Fatal("concurrent creation did not preserve registration")
	}
	accountRequest(t, f.h, "POST", manifestEndpoint, "{}", session[0], 409)
	g, err := f.a.githubApp()
	if err != nil || g.ID != 1 || g.Slug != "startship-test" || g.ClientID != "client-id" || g.ClientSecret != "fixture-client-secret" ||
		g.Secret != "fixture-webhook-secret" || g.Key != strings.TrimSpace(gh.manifestPEM) {
		t.Fatal("registration did not persist all credentials", err)
	}
	cb := strings.TrimPrefix(githubCallbackPath, "/api/") + "?"
	setup := cb + "installation_id=20&setup_action=install&state=" + url.QueryEscape(install.Query().Get("state"))
	w = accountRequest(t, f.h, "GET", setup, "", session[0], 303)
	auth, err := url.Parse(w.Header().Get("Location"))
	if err != nil || auth.Path != "/login/oauth/authorize" || auth.Query().Get("client_id") != g.ClientID ||
		auth.Query().Get("state") == "" || auth.Query().Get("state") == install.Query().Get("state") {
		t.Fatal("unexpected user authorization redirect", auth)
	}
	accountRequest(t, f.h, "GET", setup, "", session[0], 400)
	oauth := cb + "code=oauth-code&state=" + url.QueryEscape(auth.Query().Get("state"))
	w = accountRequest(t, f.h, "GET", oauth+"1", "", session[0], 400)
	if !strings.Contains(w.Body.String(), `href="/favicon.svg"`) {
		t.Fatal("GitHub callback error page is missing the Startship favicon")
	}
	w = accountRequest(t, f.h, "GET", oauth, "", session[0], 303)
	if !strings.HasPrefix(w.Header().Get("Location"), "/#/workspace/"+workspace+"/integrations?connected=") {
		t.Fatal("installation did not return to the originating workspace")
	}
	accountRequest(t, f.h, "GET", oauth, "", session[0], 400)
}

func TestGitHubManifestRegistersPlatformAppWithoutWorkspace(t *testing.T) {
	f := newRBACFixture(t)
	gh := newFakeGitHub(t, f.a)
	gh.manifestPEM = githubTestPEM(t)
	path, state, _ := testGitHubManifestStart(t, f, f.root, nil)
	if path != "/settings/apps/new" {
		t.Fatal(path)
	}
	w := accountRequest(t, f.h, "GET", strings.TrimPrefix(githubManifestCallbackPath, "/api/")+"?code=manifest-code&state="+state, "", f.root, 303)
	if w.Header().Get("Location") != "/#/system/github?created=1" {
		t.Fatal("creation did not return to platform settings")
	}
}
