package router

import (
	"crypto/sha256"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func TestDeploymentProtectionPassword(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("fixture-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.Protection{Mode: "password", Version: "v1", PasswordHash: string(hash),
		BypassHash: fmt.Sprintf("%x", sha256.Sum256([]byte("fixture-bypass"))), PublicPaths: []string{"/api/webhooks/*", "/health"}}
	r := protectionTestRouter(&cfg, nil)
	check := func(method, path, password, bypass string, cookies []*http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.example"+path, strings.NewReader(password))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if method == http.MethodPost {
			req.Header.Set("Origin", "null")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		if bypass != "" {
			req.Header.Set(bypassName, bypass)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, status)
		}
		if cfg.Mode != "off" && !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("protected response is cacheable")
		}
		return w
	}
	page := check("GET", "/", "", "", nil, 401)
	if !strings.Contains(page.Body.String(), "Unlock deployment") || !strings.Contains(html.UnescapeString(page.Body.String()), "data:image/svg+xml;base64,") {
		t.Fatal("missing password form or Startship branding")
	}
	check("GET", "/api/webhooks/github", "", "", nil, 502)
	check("GET", "/api/webhooksmith", "", "", nil, 401)
	check("GET", "/api/webhooks/../../private", "", "", nil, 401)
	check("GET", "/api/webhooks/%252e%252e/private", "", "", nil, 401)
	check("GET", "/health", "", "", nil, 502)
	check("GET", "/health/child", "", "", nil, 401)
	check("GET", "/", "", "fixture-bypass", nil, 502)
	check("GET", "/?x-startship-protection-bypass=fixture-bypass", "", "", nil, 502)
	check("GET", "/", "", "incorrect", nil, 401)
	check("POST", "/?__startship_unlock=password", "password=wrong", "", nil, 401)
	cross := httptest.NewRequest("POST", "https://app.example/?__startship_unlock=password", strings.NewReader("password=fixture-password"))
	cross.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cross.Header.Set("Origin", "null")
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	blocked := httptest.NewRecorder()
	r.ServeHTTP(blocked, cross)
	if blocked.Code != http.StatusForbidden {
		t.Fatalf("cross-site unlock returned %d", blocked.Code)
	}
	result := check("POST", "/?page=2&__startship_unlock=password", "password=fixture-password", "", nil, 303)
	cookies := result.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode || result.Header().Get("Location") != "/?page=2" {
		t.Fatal("password unlock did not issue a secure cookie and clean redirect")
	}
	check("GET", "/", "", "", cookies, 502)
	broken := *cookies[0]
	broken.Value = "broken" + broken.Value
	check("GET", "/", "", "", []*http.Cookie{&broken}, 401)
	check("GET", "/other", "", "", cookies, 401)
	cfg.Version = "v2"
	check("GET", "/", "", "", cookies, 401)
	cfg.Mode = "off"
	check("GET", "/", "", "", nil, 502)
}

func TestDeploymentProtectionLogin(t *testing.T) {
	cfg := store.Protection{Mode: "login", Version: "v1"}
	allowed := true
	r := protectionTestRouter(&cfg, func(scope ProtectionScope, session string) bool {
		return allowed && scope.Environment == "environment" && session == "session"
	})
	request := func(path string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "https://app.example"+path, nil)
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	start := request("/page?q=1&__startship_unlock=login", nil)
	dst, err := url.Parse(start.Header().Get("Location"))
	if err != nil || start.Code != 303 || dst.Host != "dashboard.example" {
		t.Fatalf("invalid login redirect: %d %v", start.Code, dst)
	}
	state := dst.Query().Get("deployment_protection")
	if _, ok := r.ProtectionLogin(state, "denied"); ok {
		t.Fatal("unauthorized session received a grant")
	}
	if _, ok := r.ProtectionLogin("tampered"+state, "session"); ok {
		t.Fatal("tampered state accepted")
	}
	if _, ok := r.ProtectionLogin(r.protection.sign(protectionClaims{Type: "state", Expires: time.Now().Unix() - 1}), "session"); ok {
		t.Fatal("expired state accepted")
	}
	destination, ok := r.ProtectionLogin(state, "session")
	if !ok || !strings.HasPrefix(destination, "https://app.example/page?q=1&") {
		t.Fatal("valid login did not return to the requested page")
	}
	callback := strings.TrimPrefix(destination, "https://app.example")
	if got := request(callback, nil); got.Code != 401 {
		t.Fatalf("grant without matching browser nonce returned %d", got.Code)
	}
	got := request(callback, start.Result().Cookies())
	if got.Code != 303 || got.Header().Get("Location") != "/page?q=1" {
		t.Fatalf("valid grant returned %d", got.Code)
	}
	cookies := got.Result().Cookies()
	if got := request("/page", cookies); got.Code != 502 {
		t.Fatalf("signed-in user was blocked: %d", got.Code)
	}
	allowed = false
	if got := request("/page", cookies); got.Code != 401 {
		t.Fatalf("revoked user still has access: %d", got.Code)
	}
}

func TestProtectionCredentialsAreRemoved(t *testing.T) {
	req := httptest.NewRequest("GET", "/?q=a+b&x-startship-protection-bypass=secret&__startship_grant=test&more=%2F", nil)
	req.Header.Set(bypassName, "header-secret")
	req.Header.Add("Cookie", "theme=dark; startship_session=private")
	req.Header.Add("Cookie", protectionCookie+"route=signed; app=public")
	got := takeProtectionCredentials(req)
	if got.header != "header-secret" || got.query != "secret" || got.grant != "test" || got.cookies[protectionCookie+"route"] != "signed" {
		t.Fatalf("did not extract protection credentials: %+v", got)
	}
	if req.Header.Get(bypassName) != "" || req.URL.RawQuery != "q=a+b&more=%2F" || req.Header.Get("Cookie") != "theme=dark; app=public" {
		t.Fatal("credentials leaked or non-protection request fields changed")
	}
}

func protectionTestRouter(cfg *store.Protection, access func(ProtectionScope, string) bool) *Router {
	r := New(Hooks{ReadProtection: func(ProtectionScope) (store.Protection, error) { return *cfg, nil },
		ProtectionAccess: access, ProtectionDashboard: func() string { return "https://dashboard.example" }}, Options{})
	r.Update(Snapshot{Targets: []Target{
		{Route: store.Record{ID: "route", Host: "app.example", PathPrefix: "/"}},
		{Route: store.Record{ID: "other", Host: "app.example", PathPrefix: "/other"}},
	}, Protection: map[string]ProtectionScope{
		"route": {Project: "project", Environment: "environment"},
		"other": {Project: "project", Environment: "environment"},
	}})
	return r
}
