package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/config"
)

func setupSocketClient(t *testing.T, a *Server) *http.Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "setup.sock")
	srv, err := a.serveSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func readSetupToken(t *testing.T, c *http.Client, method, path string, status int) string {
	t.Helper()
	req, err := http.NewRequest(method, "http://startship/api/setup/"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s returned %d with Cache-Control %q", method, path, resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	var result struct {
		Token  string
		Port   string
		Listen []string
		URLs   []string
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if status != 200 {
		if result.Token != "" {
			t.Fatal("error response included a setup code")
		}
		return ""
	}
	if !regexp.MustCompile(`^[A-HJ-NP-Z2-9]{4}(-[A-HJ-NP-Z2-9]{4}){3}$`).MatchString(result.Token) {
		t.Fatal("invalid setup code format")
	}
	if result.Port != "9000" || len(result.Listen) != 1 || result.Listen[0] != ":9000" || len(result.URLs) == 0 || result.URLs[0] != "http://localhost:9000" {
		t.Fatal("missing dashboard listener information")
	}
	return result.Token
}

func TestBootstrapLifecycle(t *testing.T) {
	a := testServer(t)
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	if err := a.bootstrapAdmin("", ""); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.store.DB.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil || n != 0 || a.setupComplete() {
		t.Fatal("fresh bootstrap created a user or completed setup", err)
	}
	settings := a.setupDashboardSettings(config.Defaults())
	if settings.DashboardListen[0] != ":9000" {
		t.Fatal(settings.DashboardListen)
	}
	explicit := config.Defaults()
	explicit.DashboardListenExplicit = true
	if got := a.setupDashboardSettings(explicit); got.DashboardListen[0] != config.DefaultDashboardListen {
		t.Fatal(got.DashboardListen)
	}
	a.routerListeners.settings = settings
	h := a.api()
	c := setupSocketClient(t, a)
	w := accountRequest(t, h, "GET", "setup", "", nil, 200)
	if !strings.Contains(w.Body.String(), `"token_required":true`) {
		t.Fatal(w.Body.String())
	}
	accountRequest(t, h, "GET", "setup/token", "", nil, 403)
	accountRequest(t, h, "POST", "setup/token/regenerate", "", nil, 403)
	first := readSetupToken(t, c, "GET", "token", 200)
	accountRequest(t, h, "POST", "setup/verify", `{}`, nil, 401)
	verify := func(code string, status int) []byte {
		w := accountRequest(t, h, "POST", "setup/verify", `{"token":"`+code+`"}`, nil, status)
		return w.Body.Bytes()
	}
	body := verify(strings.ReplaceAll(strings.ToLower(first), "-", " "), 200)
	if !bytes.Contains(body, []byte(`"ok":true`)) || !bytes.Contains(body, []byte(`"default_port":"9000"`)) {
		t.Fatal("valid code did not provide network onboarding information")
	}
	next := readSetupToken(t, c, "POST", "token/regenerate", 200)
	if first == next || readSetupToken(t, c, "GET", "token", 200) != next {
		t.Fatal("setup code did not rotate")
	}
	verify(first, 401)
	if firstAlias := readSetupToken(t, c, "POST", "token", 200); firstAlias == next {
		t.Fatal("alias did not rotate the code")
	}
	if strings.Contains(out.String(), first) || strings.Contains(out.String(), next) || strings.Contains(out.String(), "Password:") {
		t.Fatal("setup wrote credentials to daemon logs")
	}
}

func TestBootstrapKeepsLegacyPendingAdmin(t *testing.T) {
	a := testServer(t)
	password := "legacy-password"
	if _, err := a.createUserPending("admin", password, true); err != nil {
		t.Fatal(err)
	}
	if err := a.bootstrapAdmin("", ""); err != nil {
		t.Fatal(err)
	}
	h := a.api()
	cookie := accountLogin(t, h, "admin", password)
	w := accountRequest(t, h, "GET", "me", "", cookie, 200)
	var me struct {
		Pending  bool `json:"must_change_password"`
		Complete bool `json:"setup_completed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil || !me.Pending || me.Complete {
		t.Fatal(w.Body.String(), err)
	}
	for _, path := range []string{"workspaces", "projects", "detect", "unknown"} {
		accountRequest(t, h, "GET", path, "", cookie, 403)
	}
	accountRequest(t, h, "PATCH", "me", `{}`, cookie, 400)
	accountRequest(t, h, "PATCH", "me", `{"current_password":"wrong","new_password":"replacement"}`, cookie, 403)
	if err := a.bootstrapAdmin("", ""); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, h, "GET", "me", "", cookie, 200)
	body, _ := json.Marshal(map[string]string{"current_password": password, "new_password": "replacement-password"})
	w = accountRequest(t, h, "PATCH", "me", string(body), cookie, 200)
	cookie = w.Result().Cookies()[0]
	accountRequest(t, h, "GET", "workspaces", "", cookie, 200)
	if !a.setupComplete() {
		t.Fatal("setup not completed")
	}
	if err := a.bootstrapAdmin("", ""); err != nil {
		t.Fatal(err)
	}
	accountLogin(t, h, "admin", "replacement-password")
}

func TestBootstrapMarksExistingAdminComplete(t *testing.T) {
	a := testServer(t)
	if _, err := a.createUser("owner", "existing-password"); err != nil {
		t.Fatal(err)
	}
	if err := a.bootstrapAdmin("", ""); err != nil || !a.setupComplete() || a.setupToken != "" {
		t.Fatal("existing install was not marked complete", err)
	}
	if got := a.setupDashboardSettings(config.Defaults()); got.DashboardListen[0] != config.DefaultDashboardListen {
		t.Fatal(got.DashboardListen)
	}
	accountLogin(t, a.api(), "owner", "existing-password")
}

func TestBootstrapEnvironment(t *testing.T) {
	a := testServer(t)
	if err := a.bootstrapAdmin("owner", "seeded-password"); err != nil {
		t.Fatal(err)
	}
	if !a.setupComplete() {
		t.Fatal("setup incomplete")
	}
	c := accountLogin(t, a.api(), "owner", "seeded-password")
	accountRequest(t, a.api(), "GET", "workspaces", "", c, 200)
	if err := a.bootstrapAdmin("other", "different-password"); err != nil {
		t.Fatal(err)
	}
	accountLogin(t, a.api(), "owner", "seeded-password")
}

func TestBootstrapKeepsInvitedUsers(t *testing.T) {
	a := testServer(t)
	if err := a.bootstrapAdmin("owner", "seeded-password"); err != nil {
		t.Fatal(err)
	}
	h := a.api()
	owner := accountLogin(t, h, "owner", "seeded-password")
	accountRequest(t, h, "POST", "users", `{"username":"invited","password":"temporary-pass"}`, owner, 201)
	if err := a.bootstrapAdmin("", ""); err != nil {
		t.Fatal(err)
	}
	accountLogin(t, h, "invited", "temporary-pass")
}
