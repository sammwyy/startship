package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/config"
)

func TestPublicWebhookSettingsAndManifest(t *testing.T) {
	f := newRBACFixture(t)
	f.a.routerListeners.settings = config.Defaults()
	path := filepath.Join(t.TempDir(), "startship.toml")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.a.routerListeners.settings.ConfigPath = path
	f.a.listInterfaces = func() ([]config.NetworkInterface, error) {
		return []config.NetworkInterface{
			{Name: "eth0", Addresses: []string{"192.168.1.2", "203.0.113.10"}, Up: true},
		}, nil
	}
	read := func() dashboardConfig {
		w := accountRequest(t, f.h, "GET", "system/dashboard", "", f.root, 200)
		return decodeBody[dashboardConfig](t, w.Body.Bytes())
	}
	if cfg := read(); cfg.PublicURL != "" || cfg.SuggestedPublicURL != "http://203.0.113.10" {
		t.Fatalf("suggestion was applied or missing: %+v", cfg)
	}
	input := `{"public_url":"203.0.113.10:8080"}`
	accountRequest(t, f.h, "PUT", "system/dashboard", input, f.alice, 403)
	for _, body := range []string{
		`{"public_url":"https://hooks.example/path"}`,
		`{"public_url":"https://203.0.113.10"}`,
		`{"public_url":"panel.example","dashboard_domain":"panel.example"}`,
		`{"public_url":"203.0.113.10:9000"}`,
	} {
		w := accountRequest(t, f.h, "PUT", "system/dashboard", body, f.root, 400)
		if msg := decodeBody[map[string]string](t, w.Body.Bytes())["error"]; !strings.HasPrefix(msg, "Public webhook URL") || strings.Contains(msg, "public_url") {
			t.Fatalf("dashboard validation uses an internal field name: %q", msg)
		}
	}
	accountRequest(t, f.h, "POST", "system/dashboard", input, f.root, 200)
	if got := f.a.publicWebhookURL(); got != "" {
		t.Fatalf("preflight activated public URL %q", got)
	}
	accountRequest(t, f.h, "PUT", "system/dashboard", input, f.root, 200)
	saved, err := config.Load([]string{"--config", path}, os.Stderr)
	if err != nil || saved.PublicURL != "http://203.0.113.10:8080" || read().PublicURL != saved.PublicURL {
		t.Fatalf("public URL not persisted: %q, %v", saved.PublicURL, err)
	}
	_, _, manifest := testGitHubManifestStart(t, f, f.root, nil)
	hook := "http://203.0.113.10:8080/_public/webhooks/github/app"
	if !reflect.DeepEqual(manifest["hook_attributes"], map[string]any{"url": hook, "active": true}) ||
		manifest["setup_url"] != manifest["url"].(string)+githubCallbackPath ||
		manifest["redirect_url"] != manifest["url"].(string)+githubManifestCallbackPath ||
		!reflect.DeepEqual(manifest["callback_urls"], []any{manifest["url"].(string) + githubCallbackPath}) {
		t.Fatalf("webhook and browser callbacks not separated: %v", manifest)
	}
	w := accountRequest(t, f.h, "GET", "system/github-app", "", f.root, 200)
	if app := decodeBody[githubAppSettings](t, w.Body.Bytes()); !app.PublicWebhook || app.WebhookURL != hook {
		t.Fatalf("wrong webhook URL in GitHub App settings: %+v", app)
	}
	accountRequest(t, f.h, "PUT", "system/dashboard", `{"public_url":""}`, f.root, 200)
	if got := f.a.publicWebhookURL(); got != "" {
		t.Fatalf("public URL not disabled: %q", got)
	}
}

func TestPublicWebhookRouterIsolation(t *testing.T) {
	f := newRBACFixture(t)
	configureGitHubApp(t, f)
	f.a.setDashboardDomain("panel.example.com")
	f.a.setPublicWebhookURL("https://hooks.example.com")
	check := func(handler http.Handler, method, target, secret string, status int) {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader("{}"))
		if secret != "" {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte("{}"))
			r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			r.Header.Set("X-GitHub-Event", "ping")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, target, w.Code, status, w.Body.String())
		}
	}
	public := "https://hooks.example.com"
	for _, path := range []string{"/", "/index.html", "/api/setup", "/api/login", "/api/webhooks/github/app", githubManifestCallbackPath, githubCallbackPath, "/_public", "/_public/status", "/_public/webhooks/github/app/extra"} {
		check(f.a, "GET", public+path, "", 404)
		check(f.a, "POST", public+path, "", 404)
	}
	check(f.a, "POST", "http://hooks.example.com"+publicGitHubWebhookPrefix+"app", "", 404)
	check(f.a, "POST", "https://unknown.example.com"+publicGitHubWebhookPrefix+"app", "", 404)
	check(f.a, "GET", public+publicGitHubWebhookPrefix+"app", "", 405)
	check(f.a, "POST", public+publicGitHubWebhookPrefix+"app", "invalid", 401)
	check(f.a, "POST", public+publicGitHubWebhookPrefix+"app", "fixture-webhook-secret", 200)
	check(f.a, "GET", "https://panel.example.com/api/setup", "", 200)
	check(f.h, "POST", "/api/webhooks/github/app", "fixture-webhook-secret", 200)
	f.a.setPublicWebhookURL("http://[2001:db8::1]:8080")
	check(f.a, "POST", "http://[2001:db8::1]:8080"+publicGitHubWebhookPrefix+"app", "fixture-webhook-secret", 200)
	check(f.a, "POST", "http://[2001:db8::1]:8080/api/setup", "", 404)
}
