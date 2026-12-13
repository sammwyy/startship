package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/router"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDeploymentResultLog(t *testing.T) {
	a := testServer(t)
	app := Record{ID: "demo", Name: "Demo app"}
	var out bytes.Buffer
	a.logDeploymentResult(&out, app, nil)
	if out.String() != "Deployment healthy; now serving Demo app\n" {
		t.Fatal(out.String())
	}
	if err := a.store.Save(Record{ID: "route", Kind: "routes", AppID: "demo", Host: "demo.localtest.me", PathPrefix: "/"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	a.logDeploymentResult(&out, app, nil)
	if out.String() != "Deployment healthy; now serving demo.localtest.me/\n" {
		t.Fatal(out.String())
	}
	out.Reset()
	a.logDeploymentResult(&out, app, errors.New("health check timed out"))
	if out.String() != "Deployment failed: health check timed out\n" {
		t.Fatal(out.String())
	}
}

func TestBuildFailureLog(t *testing.T) {
	a := testServer(t)
	pPolicy := defaultPlatformPolicies()
	pPolicy.GitSource.AllowLocal = true
	if err := a.savePlatformPolicies(pPolicy); err != nil {
		t.Fatal(err)
	}
	project := Record{ID: "project", Kind: "projects", GitURL: "file:///nonexistent-startship-test-repo", Branch: "main"}
	if err := a.store.Save(project); err != nil {
		t.Fatal(err)
	}
	app := Record{ID: "missing", Kind: "apps", ProjectID: project.ID, Name: "Missing", RootDir: ".", BuildType: "auto"}
	if err := a.store.Save(app); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Save(Record{ID: "failed", Kind: "deployments", AppID: app.ID}); err != nil {
		t.Fatal(err)
	}
	a.build(app.ID, "failed")
	d, err := a.store.Get("failed")
	if err != nil || d.Status != "failed" {
		t.Fatal(d, err)
	}
	last := strings.TrimSpace(d.Log)
	last = last[strings.LastIndex(last, "\n")+1:]
	if !strings.HasPrefix(last, "Deployment failed:") || !strings.Contains(last, "does not appear to be a git repository") {
		t.Fatal(d.Log)
	}
}

func TestCheckoutRoot(t *testing.T) {
	base := t.TempDir()
	checkout := filepath.Join(base, "_data", "builds", "checkout")
	app := filepath.Join(checkout, "app")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{app, outside} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(base, "data"):          filepath.Join(base, "_data"),
		filepath.Join(base, "checkout-link"): checkout,
		filepath.Join(checkout, "internal"):  app,
		filepath.Join(checkout, "external"):  outside,
		filepath.Join(checkout, "sibling"):   filepath.Dir(checkout),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{checkout, filepath.Join(base, "data", "builds", "checkout"), filepath.Join(base, "checkout-link")} {
		for _, tc := range []struct {
			root, want string
			escape     bool
		}{
			{"", checkout, false},
			{".", checkout, false},
			{"app", app, false},
			{"internal", app, false},
			{"external", "", true},
			{"sibling", "", true},
			{"..", "", true},
		} {
			t.Run(dir+"/"+tc.root, func(t *testing.T) {
				got, err := checkoutRoot(dir, tc.root)
				if tc.escape {
					if err == nil || err.Error() != "root directory escapes repository" {
						t.Fatalf("got %q, %v; want containment error", got, err)
					}
					return
				}
				if err != nil || got != tc.want {
					t.Fatalf("got %q, %v; want %q", got, err, tc.want)
				}
			})
		}
	}
	for _, tc := range []struct{ dir, root string }{{filepath.Join(base, "missing"), "."}, {checkout, "missing"}} {
		if _, err := checkoutRoot(tc.dir, tc.root); !os.IsNotExist(err) {
			t.Fatalf("got %v; want missing path error", err)
		}
	}
}

func TestDashboardEmbedded(t *testing.T) {
	a := testServer(t)
	index := httptest.NewRecorder()
	a.api().ServeHTTP(index, httptest.NewRequest("GET", "/", nil))
	if index.Code != http.StatusOK {
		t.Fatal("dashboard entrypoint", index.Code)
	}
	assets := regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`).FindAllStringSubmatch(index.Body.String(), -1)
	if len(assets) < 2 {
		t.Fatal("production scripts and styles missing from entrypoint")
	}
	for _, asset := range assets {
		path := asset[1]
		w := httptest.NewRecorder()
		a.api().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.Len() == 0 {
			t.Fatal(path, w.Code)
		}
	}
	for _, path := range []string{"/app.js", "/src/main.tsx", "/package.json"} {
		w := httptest.NewRecorder()
		a.api().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatal("development source exposed", path, w.Code)
		}
	}
}
func TestListenerErrors(t *testing.T) {
	l, err := listen("test", "127.0.0.1:0", "TEST_ADDR", ":8081")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, name := range []string{"dashboard", "proxy"} {
		_, err := listen(name, l.Addr().String(), "TEST_ADDR", ":8081")
		if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), name+": cannot listen on "+l.Addr().String()) || !strings.Contains(err.Error(), "pick a free port or stop the process using it") || strings.Contains(err.Error(), "CAP_NET_BIND_SERVICE") {
			t.Fatal(err)
		}
	}
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := first.Addr().String()
	first.Close()
	if err := serve([]*http.Server{{Addr: addr}, {Addr: l.Addr().String()}}); !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "pick a free port or stop the process using it") {
		t.Fatal(err)
	}
	reopened, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal("listener leaked after startup failure:", err)
	}
	reopened.Close()
}
func TestRouterListenErrorGuidance(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		hint string
	}{
		{"permission", syscall.EACCES, "; set STARTSHIP_HTTP_ADDR=:8081 or run with CAP_NET_BIND_SERVICE for privileged ports"},
		{"other", syscall.EADDRNOTAVAIL, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bindErr := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", tc.err)}
			err := listenError("proxy", "127.0.0.1:80", "STARTSHIP_HTTP_ADDR", ":8081", bindErr)
			want := "proxy: cannot listen on 127.0.0.1:80 (" + bindErr.Error() + ")" + tc.hint
			if !errors.Is(err, tc.err) || err.Error() != want {
				t.Fatalf("listen error = %q; want %q wrapping %v", err, want, tc.err)
			}
		})
	}
}
func TestRouteNormalizationAPI(t *testing.T) {
	a := testServer(t)
	uid, err := a.createUser("alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	h := a.api()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"alice","password":"password123"}`)))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	cookie := w.Result().Cookies()[0]
	workspace := a.store.List("workspaces", uid)[0]
	project := Record{ID: randomID(), Kind: "projects", Owner: uid, Parent: workspace.ID, WorkspaceID: workspace.ID}
	app := Record{ID: randomID(), Kind: "apps", Owner: uid, ProjectID: project.ID}
	for _, record := range []Record{project, app} {
		if err := a.store.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	seedProduction(t, a, project.ID)
	seedCoverage(t, a, workspace.ID, "example.com", false)
	request := func(method, path, prefix string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"project_id": project.ID, "app_id": app.ID, "host": "example.com", "path_prefix": prefix})
		r := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w = request("POST", "/api/routes", "api/*")
	var route Record
	if err := json.Unmarshal(w.Body.Bytes(), &route); err != nil || w.Code != 200 || route.PathPrefix != "/api/" {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	if duplicate := request("POST", "/api/routes", "/api/"); duplicate.Code != 409 {
		t.Fatal(duplicate.Code, duplicate.Body.String())
	}
	w = request("PATCH", "/api/routes/"+route.ID, "api")
	if err := json.Unmarshal(w.Body.Bytes(), &route); err != nil || w.Code != 200 || route.PathPrefix != "/api" {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	w = request("PATCH", "/api/routes/"+route.ID, "")
	if err := json.Unmarshal(w.Body.Bytes(), &route); err != nil || w.Code != 200 || route.PathPrefix != "/" {
		t.Fatal(w.Code, w.Body.String(), err)
	}
}
func TestSignature(t *testing.T) {
	body := []byte("payload")
	m := hmac.New(sha256.New, []byte("secret"))
	m.Write(body)
	sig := "sha256=" + hex.EncodeToString(m.Sum(nil))
	if !verifySignature("secret", body, sig) {
		t.Fatal("valid signature rejected")
	}
	for _, s := range []string{"", sig + "ff", "sha256=xx"} {
		if verifySignature("secret", body, s) {
			t.Fatal("invalid accepted")
		}
	}
	if verifySignature("other", body, sig) {
		t.Fatal("wrong key")
	}
}
func testServer(t *testing.T) *Server {
	t.Helper()
	s, e := openStore(filepath.Join(t.TempDir(), "test.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.DB.Close() })
	a := &Server{store: s, data: t.TempDir(), deployments: newTestDeploymentScheduler()}
	a.initLive()
	return a
}

func setTestTargets(a *Server, targets []Target) {
	a.publicRouter().Update(router.Snapshot{Targets: targets})
}
func TestSetupAndOwnership(t *testing.T) {
	a := testServer(t)
	h := a.api()
	req := httptest.NewRequest("POST", "/api/setup", strings.NewReader("{\"username\":\"alice\",\"password\":\"password123\"}"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/setup", strings.NewReader("{}")))
	if w.Code != 409 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/login", strings.NewReader("{\"username\":\"alice\",\"password\":\"password123\"}")))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly {
		t.Fatal("cookie")
	}
	r := httptest.NewRequest("GET", "/api/workspaces", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "alice's Workspace") {
		t.Fatal(w.Body.String())
	}
	var aliceWorkspace []Record
	json.Unmarshal(w.Body.Bytes(), &aliceWorkspace)
	a.createUser("bob", "password123")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"bob","password":"password123"}`)))
	r = httptest.NewRequest("GET", "/api/workspaces/"+aliceWorkspace[0].ID, nil)
	r.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/projects", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code)
	}
}
func TestStaticProxy(t *testing.T) {
	a := testServer(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("static-ok"), 0600)
	setTestTargets(a, []Target{{Route: Record{Host: "test.local", PathPrefix: "/static/", StripPrefix: true}, Deployment: Record{Status: "running", StaticDir: dir}}})
	for _, p := range []string{"/static/", "/static/deep/link"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "http://test.local"+p, nil)
		a.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "static-ok") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
func setupAndLogin(t *testing.T, h http.Handler, header map[string]string) *http.Response {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/setup", strings.NewReader(`{"username":" carol ","password":"password123"}`)))
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"carol","password":"password123"}`))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	return w.Result()
}
func TestNamesRequiredAndTrimmed(t *testing.T) {
	a := testServer(t)
	h := a.api()
	cookie := setupAndLogin(t, h, nil).Cookies()[0]
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, body := range []string{`{}`, `{"name":"   "}`} {
		if w := post("/api/workspaces", body); w.Code != 400 || !strings.Contains(w.Body.String(), "name is required") {
			t.Fatal(body, w.Code, w.Body.String())
		}
	}
	w := post("/api/workspaces", `{"name":"  Client Sites "}`)
	var ws Record
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &ws) != nil || ws.Name != "Client Sites" || ws.Created.IsZero() {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := post("/api/projects", `{"workspace_id":"`+ws.ID+`","name":" "}`); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := post("/api/projects", `{"workspace_id":"`+ws.ID+`","name":"Acme"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"carol","password":"wrong-password"}`)))
	if w.Code != 401 || !strings.Contains(w.Body.String(), "invalid username or password") {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestSecureCookiesBehindTLSProxy(t *testing.T) {
	t.Setenv("STARTSHIP_TRUSTED_PROXIES", "192.0.2.1/32")
	a := testServer(t)
	h := a.api()
	res := setupAndLogin(t, h, map[string]string{"X-Forwarded-Proto": "https"})
	cookie := res.Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatal(cookie)
	}
	r := httptest.NewRequest("POST", "/api/logout", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	cleared := w.Result().Cookies()[0]
	if cleared.MaxAge >= 0 || !cleared.Secure || cleared.SameSite != http.SameSiteLaxMode {
		t.Fatal(cleared)
	}
	r = httptest.NewRequest("GET", "/api/me", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("session survived logout", w.Code)
	}
}
func TestDashboardDomainHTTPS(t *testing.T) {
	a := testServer(t)
	a.dashboardDomain = "Dash.Example.com"
	if _, err := a.createUser("admin", "password123"); err != nil {
		t.Fatal(err)
	}
	a.store.Save(Record{ID: "ws", Kind: "workspaces"})
	a.store.Save(Record{ID: "project", Kind: "projects", Parent: "ws", WorkspaceID: "ws"})
	seedProduction(t, a, "project")
	seedCoverage(t, a, "ws", "app.example.com", false)
	seedClaimedRoute(t, a, Record{ID: "r1", Kind: "routes", Parent: "project", ProjectID: "project", Host: "app.example.com", PathPrefix: "/"})
	a.refreshTLSCertificates()
	for host, want := range map[string]bool{"dash.example.com": true, "app.example.com": true, "other.example.com": false, "": false} {
		if a.certAllowed(host) != want {
			t.Fatal(host, want)
		}
	}
	if got := a.protectionDashboard(); got != "https://dash.example.com" {
		t.Fatalf("protectionDashboard() = %q, want https://dash.example.com", got)
	}

	// HTTP-01 challenges must stay reachable over plaintext while TLS is not ready.
	a.challenges.Store("/.well-known/acme-challenge/dash-token", httpChallenge{Host: "dash.example.com", Response: "dash-proof"})
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "http://dash.example.com/.well-known/acme-challenge/dash-token", nil))
	if w.Code != http.StatusOK || w.Body.String() != "dash-proof" {
		t.Fatalf("HTTP-01 challenge failed: status=%d body=%q", w.Code, w.Body.String())
	}

	assertPlaintextBlocked := func(label string) {
		t.Helper()
		for _, tc := range []struct {
			method, url, body string
		}{
			{"GET", "http://dash.example.com/", ""},
			{"GET", "http://DASH.EXAMPLE.COM:80/api/setup", ""},
			{"GET", "http://dash.example.com./api/system/version", ""},
			{"POST", "http://dash.example.com/api/login", `{"username":"admin","password":"password123"}`},
		} {
			req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s: %s %s status = %d, want 503 (body=%q)", label, tc.method, tc.url, rec.Code, rec.Body.String())
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s: %s %s Cache-Control = %q, want no-store", label, tc.method, tc.url, rec.Header().Get("Cache-Control"))
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Fatalf("%s: %s %s unexpectedly issued cookies: %v", label, tc.method, tc.url, rec.Result().Cookies())
			}
			bodyLower := strings.ToLower(rec.Body.String())
			if strings.Contains(bodyLower, "<html") || strings.Contains(bodyLower, `"required"`) {
				t.Fatalf("%s: %s %s exposed dashboard/API content: %q", label, tc.method, tc.url, rec.Body.String())
			}
		}
	}

	// No certificate configured yet.
	assertPlaintextBlocked("no-cert")

	// Live ACME certificate still pending/issuing (no PEM yet).
	if err := a.saveCertificate(Certificate{
		ID:        dashboardCertificateID,
		Domains:   []string{"dash.example.com"},
		Source:    "acme",
		Status:    "issuing",
		AutoRenew: true,
	}); err != nil {
		t.Fatal(err)
	}
	assertPlaintextBlocked("issuing-cert")

	// Usable managed dashboard certificate enables HTTPS redirect without legacy a.https.
	now := time.Now()
	certPEM, keyPEM := testPEM(t, []string{"dash.example.com"}, now.Add(-time.Hour), now.Add(time.Hour))
	parsed, err := parseCertificate(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	parsed.ID = dashboardCertificateID
	parsed.Source = "acme"
	parsed.AutoRenew = true
	if err := a.saveCertificate(parsed); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "http://dash.example.com/api/setup?x=1", nil))
	if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://dash.example.com/api/setup?x=1" {
		t.Fatalf("managed cert HTTP redirect: status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("POST", "http://dash.example.com/api/login", strings.NewReader(`{"username":"admin","password":"password123"}`)))
	if w.Code != http.StatusPermanentRedirect || len(w.Result().Cookies()) != 0 {
		t.Fatalf("managed cert HTTP login redirect: status=%d cookies=%v", w.Code, w.Result().Cookies())
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "https://dash.example.com/api/setup", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "required") {
		t.Fatalf("managed cert HTTPS: status=%d body=%q", w.Code, w.Body.String())
	}

	// Expired managed dashboard certificate must fall back to 503, never plaintext.
	parsed.NotAfter = now.Add(-time.Minute)
	if err := a.saveCertificate(parsed); err != nil {
		t.Fatal(err)
	}
	assertPlaintextBlocked("expired-cert")

	// Legacy startup ACME mode redirects HTTP to HTTPS and serves over HTTPS.
	a.https = true
	w = httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "http://dash.example.com/api/setup?x=1", nil))
	if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://dash.example.com/api/setup?x=1" {
		t.Fatal(w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "https://dash.example.com/api/setup", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "required") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestDashboardDomainLoopbackRecoveryWhileTLSNotReady(t *testing.T) {
	t.Setenv("STARTSHIP_DASHBOARD_ADDR", "127.0.0.1:0")
	a := testServer(t)
	a.dashboardDomain = "panel.example.com"
	if _, err := a.createUser("admin", "password123"); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "startship.toml")
	if err := os.WriteFile(cfgPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	settings, err := config.Load([]string{"--config", cfgPath, "--router-disabled=true"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	a.routerListeners.dashboardHandler = a.api()
	prepared, err := a.prepareDashboardListeners(settings, false)
	if err != nil {
		t.Fatal(err)
	}
	a.commitDashboardListeners(settings, prepared.next)
	t.Cleanup(a.stopRouterListeners)
	loopbackAddr := prepared.next[listenerKey{0, "127.0.0.1:0"}].listener.Addr().String()

	// Public HTTP listener blocks plaintext dashboard access while TLS is not ready.
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("POST", "http://panel.example.com/api/login", strings.NewReader(`{"username":"admin","password":"password123"}`)))
	if w.Code != http.StatusServiceUnavailable || len(w.Result().Cookies()) != 0 {
		t.Fatalf("public plaintext login: status=%d cookies=%v", w.Code, w.Result().Cookies())
	}

	// Dedicated loopback dashboard listener remains reachable for recovery/status/login.
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + loopbackAddr + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("loopback UI status = %d, want 200", resp.StatusCode)
	}

	resp, err = client.Get("http://" + loopbackAddr + "/api/setup")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("loopback /api/setup status = %d, want 200", resp.StatusCode)
	}

	resp, err = client.Post("http://"+loopbackAddr+"/api/login", "application/json", strings.NewReader(`{"username":"admin","password":"password123"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) == 0 {
		t.Fatalf("loopback login status=%d cookies=%v", resp.StatusCode, resp.Cookies())
	}
}
