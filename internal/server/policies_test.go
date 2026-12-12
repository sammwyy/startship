package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/config"
)

func TestSecureRequestEnforcesTrustedProxies(t *testing.T) {
	t.Setenv("STARTSHIP_TRUSTED_PROXIES", "")
	a := testServer(t)

	// Untrusted peer spoofing X-Forwarded-Proto: https must NOT be treated as secure.
	untrusted := httptest.NewRequest("GET", "/api/me", nil)
	untrusted.RemoteAddr = "203.0.113.10:54321"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	if a.secureRequest(untrusted) {
		t.Fatal("spoofed X-Forwarded-Proto from untrusted peer should not be secure")
	}

	// Direct TLS is always secure even with no trusted proxies configured.
	directTLS := httptest.NewRequest("GET", "/api/me", nil)
	directTLS.RemoteAddr = "203.0.113.10:54321"
	directTLS.TLS = &tls.ConnectionState{}
	if !a.secureRequest(directTLS) {
		t.Fatal("direct TLS request must be secure")
	}

	// Configure trusted proxy CIDR via runtime setter.
	a.setTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	if a.secureRequest(untrusted) {
		t.Fatal("non-matching peer must still be untrusted")
	}
	trustedReq := httptest.NewRequest("GET", "/api/me", nil)
	trustedReq.RemoteAddr = "10.1.2.3:44321"
	trustedReq.Header.Set("X-Forwarded-Proto", "https, http")
	if !a.secureRequest(trustedReq) {
		t.Fatal("trusted proxy forwarding https must be secure")
	}
	trustedHTTP := httptest.NewRequest("GET", "/api/me", nil)
	trustedHTTP.RemoteAddr = "10.1.2.3:44321"
	trustedHTTP.Header.Set("X-Forwarded-Proto", "http")
	if a.secureRequest(trustedHTTP) {
		t.Fatal("trusted proxy forwarding http must not be secure")
	}

	// End-to-end cookie check: untrusted X-Forwarded-Proto yields Secure=false.
	h := a.api()
	res := setupAndLogin(t, h, map[string]string{"X-Forwarded-Proto": "https"})
	if res.Cookies()[0].Secure {
		t.Fatal("untrusted X-Forwarded-Proto must not set Secure cookie attribute")
	}
}

func TestDashboardDomainAndTrustedProxiesAPI(t *testing.T) {
	f := newRBACFixture(t)
	cfgPath := filepath.Join(t.TempDir(), "startship.toml")
	if err := os.WriteFile(cfgPath, []byte("dashboard_listen = ['127.0.0.1:9000']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.a.routerListeners.settings = config.Daemon{
		DashboardListen: []string{"127.0.0.1:9000"},
		HTTPListen:      []string{":80"},
		HTTPSListen:     []string{":443"},
		DataDir:         f.a.data,
		ACMEDirectory:   "https://acme-v02.api.letsencrypt.org/directory",
		ConfigPath:      cfgPath,
	}

	// Non-admin cannot update dashboard config.
	accountRequest(t, f.h, "PUT", "system/dashboard", `{"dashboard_domain":"panel.example.com"}`, f.alice, 403)

	// Invalid CIDR rejected.
	accountRequest(t, f.h, "PUT", "system/dashboard", `{"trusted_proxies":["not-a-cidr"]}`, f.root, 400)

	// Valid update persists dashboard_domain & trusted_proxies and updates runtime state.
	w := accountRequest(t, f.h, "PUT", "system/dashboard",
		`{"dashboard_domain":"panel.example.com","trusted_proxies":["127.0.0.1/32","10.0.0.0/8"]}`, f.root, 200)
	var cfg dashboardConfig
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.DashboardDomain != "panel.example.com" || len(cfg.TrustedProxies) != 2 || !cfg.HTTPS.Configured || cfg.HTTPS.Status != "acme_unconfigured" {
		t.Fatalf("unexpected dashboard config: %+v", cfg)
	}
	if got := f.a.currentDashboardDomain(); got != "panel.example.com" {
		t.Fatalf("runtime dashboardDomain = %q", got)
	}
	r := httptest.NewRequest("GET", "/api/me", nil)
	r.RemoteAddr = "10.2.3.4:1234"
	r.Header.Set("X-Forwarded-Proto", "https")
	if !f.a.secureRequest(r) {
		t.Fatal("updated trusted_proxies did not take effect live")
	}

	// Verify TOML persistence.
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "panel.example.com") || !strings.Contains(string(raw), "10.0.0.0/8") {
		t.Fatalf("config file missing saved settings:\n%s", string(raw))
	}
}

func TestGitSourcePolicyEnforcement(t *testing.T) {
	f := newRBACFixture(t)

	// Default policy blocks file://, localhost, private IP, link-local metadata.
	for _, blocked := range []string{
		"file:///etc/passwd",
		"https://localhost/org/repo.git",
		"https://127.0.0.1/org/repo.git",
		"https://10.0.0.5/org/repo.git",
		"http://169.254.169.254/latest/meta-data",
		"https://100.64.0.1/org/repo.git",
	} {
		body, _ := json.Marshal(map[string]any{"name": "p", "workspace_id": f.workspace.ID, "git_url": blocked})
		accountRequest(t, f.h, "POST", "projects", string(body), f.root, 400)
	}

	// Public HTTPS repo is allowed at config time.
	body, _ := json.Marshal(map[string]any{"name": "public-app", "workspace_id": f.workspace.ID, "git_url": "https://git.example.com/org/repo.git"})
	accountRequest(t, f.h, "POST", "projects", string(body), f.root, 200)

	// Defense-in-depth DNS check blocks host resolving to private/link-local IP at clone time.
	f.a.lookupNetIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	if err := f.a.validateGitSource("https://rebind.example.com/org/repo.git", true); err == nil {
		t.Fatal("expected DNS private/link-local resolution to be blocked")
	}

	// Non-admin cannot modify platform policies.
	accountRequest(t, f.h, "PUT", "system/policies", `{"git_source":{"allow_local":true}}`, f.alice, 403)

	// Admin opts in to allow_local and allow_private_network.
	w := accountRequest(t, f.h, "PUT", "system/policies", `{"git_source":{"allow_local":true,"allow_private_network":true}}`, f.root, 200)
	var pol PlatformPolicies
	if err := json.Unmarshal(w.Body.Bytes(), &pol); err != nil || !pol.GitSource.AllowLocal || !pol.GitSource.AllowPrivateNetwork {
		t.Fatalf("unexpected policies response: %+v (%v)", pol, err)
	}

	// Now local and private repos are permitted.
	if err := f.a.validateGitSource("file:///srv/repos/app.git", true); err != nil {
		t.Fatalf("expected file:// allowed after opt-in: %v", err)
	}
	if err := f.a.validateGitSource("https://10.0.0.5/org/repo.git", true); err != nil {
		t.Fatalf("expected private IP allowed after opt-in: %v", err)
	}
}

func TestDomainPlatformPoliciesAndDNSVerification(t *testing.T) {
	f := newRBACFixture(t)
	project := Record{ID: randomID(), Kind: "projects", Owner: f.rootID, Parent: f.workspace.ID, WorkspaceID: f.workspace.ID, Name: "web", GitURL: "https://example.com/web.git", Branch: "main"}
	if err := f.a.store.Save(project); err != nil {
		t.Fatal(err)
	}
	seedProduction(t, f.a, project.ID)
	app := Record{ID: randomID(), Kind: "apps", Owner: f.rootID, Parent: project.ID, ProjectID: project.ID, Name: "web", Port: 8080}
	if err := f.a.store.Save(app); err != nil {
		t.Fatal(err)
	}

	// 1. Enable require_dns_verification.
	accountRequest(t, f.h, "PUT", "system/policies", `{"domains":{"require_dns_verification":true,"restrict_project_domains":true,"admin_bypass":false}}`, f.root, 200)

	// Add workspace domain (starts unverified with TXT token).
	w := accountRequest(t, f.h, "POST", "workspaces/"+f.workspace.ID+"/domains",
		`{"name":"verified.example.com","subdomains":true,"policies":{"apex":"all","descendants":"all"}}`, f.root, 201)
	var dom WorkspaceDomain
	if err := json.Unmarshal(w.Body.Bytes(), &dom); err != nil {
		t.Fatal(err)
	}
	if dom.Verified || dom.VerificationRecord != "_startship-challenge.verified.example.com" || !strings.HasPrefix(dom.VerificationToken, "startship-verify=") {
		t.Fatalf("unexpected created domain: %+v", dom)
	}

	// Route attachment fails while unverified.
	routeBody, _ := json.Marshal(map[string]any{"project_id": project.ID, "app_id": app.ID, "host": "verified.example.com", "port": 8080})
	accountRequest(t, f.h, "POST", "routes", string(routeBody), f.root, 403)

	// Wrong TXT record fails verification with 422.
	f.a.lookupTXT = func(ctx context.Context, name string) ([]string, error) {
		return []string{"wrong-token"}, nil
	}
	accountRequest(t, f.h, "POST", "workspaces/"+f.workspace.ID+"/domains/"+dom.ID+"/verify", "", f.root, 422)

	// Matching TXT record verifies domain and unlocks route attachment.
	f.a.lookupTXT = func(ctx context.Context, name string) ([]string, error) {
		if name != dom.VerificationRecord {
			return nil, nil
		}
		return []string{dom.VerificationToken}, nil
	}
	vw := accountRequest(t, f.h, "POST", "workspaces/"+f.workspace.ID+"/domains/"+dom.ID+"/verify", "", f.root, 200)
	var verifiedDom WorkspaceDomain
	if err := json.Unmarshal(vw.Body.Bytes(), &verifiedDom); err != nil || !verifiedDom.Verified || verifiedDom.VerifiedAt == "" {
		t.Fatalf("domain should be verified: %+v", verifiedDom)
	}
	accountRequest(t, f.h, "POST", "routes", string(routeBody), f.root, 200)

	// 2. Disable restrict_project_domains (and require_dns_verification) -> project can attach any unused domain.
	accountRequest(t, f.h, "PUT", "system/policies", `{"domains":{"require_dns_verification":false,"restrict_project_domains":false,"admin_bypass":false}}`, f.root, 200)
	freeRoute, _ := json.Marshal(map[string]any{"project_id": project.ID, "app_id": app.ID, "host": "anything.example.org", "port": 8080})
	accountRequest(t, f.h, "POST", "routes", string(freeRoute), f.root, 200)

	// 3. Re-enable restrict_project_domains + require_dns_verification, and enable admin_bypass.
	accountRequest(t, f.h, "PUT", "system/policies", `{"domains":{"require_dns_verification":true,"restrict_project_domains":true,"admin_bypass":true}}`, f.root, 200)
	// Admin can attach any unused domain without DNS verification or workspace registration.
	bypassRoute, _ := json.Marshal(map[string]any{"project_id": project.ID, "app_id": app.ID, "host": "admin-bypass.example.net", "port": 8080})
	accountRequest(t, f.h, "POST", "routes", string(bypassRoute), f.root, 200)
}

func TestDomainPolicyPUTRefreshesRoutesWithClaimProvenance(t *testing.T) {
	for _, kind := range []string{targetEnvironment, targetRecipeApp} {
		t.Run(kind, func(t *testing.T) {
			f := newRBACFixture(t)
			path, success := "routes", http.StatusOK
			routeBody := func(host string) string {
				return fmt.Sprintf(`{"project_id":%q,"app_id":"policy-web","host":%q,"force_https":true}`, f.project.ID, host)
			}
			if kind == targetEnvironment {
				app := Record{ID: "policy-web", Kind: "apps", ProjectID: f.project.ID, Port: 8080}
				if err := f.a.store.Save(app); err != nil {
					t.Fatal(err)
				}
			} else {
				app := recipeApp{ID: "policy-web", WorkspaceID: f.workspace.ID, Name: "web", Recipe: builtinRecipes["gitea"]}
				if err := f.a.saveRecipeApp(app); err != nil {
					t.Fatal(err)
				}
				path, success = "workspaces/"+f.workspace.ID+"/apps/"+app.ID+"/domains", http.StatusCreated
				routeBody = func(host string) string {
					return fmt.Sprintf(`{"endpoint":"web","host":%q,"force_https":true}`, host)
				}
			}
			seedCoverage(t, f.a, f.workspace.ID, "covered.example", true)
			put := func(domains string) {
				t.Helper()
				accountRequest(t, f.h, "PUT", "system/policies", `{"domains":`+domains+`}`, f.root, http.StatusOK)
			}
			assertRoutes := func(want int, hosts ...string) {
				t.Helper()
				for _, host := range hosts {
					res := httptest.NewRecorder()
					f.a.publicRouter().ServeHTTP(res, httptest.NewRequest("GET", "http://"+host+"/", nil))
					if res.Code != want {
						t.Errorf("route for %s: got %d, want %d", host, res.Code, want)
					}
				}
			}
			claim := func(actor *http.Cookie, host string, status int, bypass bool) *httptest.ResponseRecorder {
				t.Helper()
				resp := accountRequest(t, f.h, "POST", path, routeBody(host), actor, status)
				if status == success {
					var got bool
					if err := f.a.store.DB.QueryRow("SELECT admin_bypass FROM host_claims WHERE host=?", host).Scan(&got); err != nil || got != bypass {
						t.Fatalf("admin_bypass for %s: got %t, want %t (err=%v)", host, got, bypass, err)
					}
				}
				return resp
			}

			put(`{"restrict_project_domains":false,"admin_bypass":true}`)
			claim(f.alice, "user.uncovered.example", success, false)
			claim(f.alice, "user.covered.example", success, false)
			claim(f.root, "admin-normal.uncovered.example", success, false)
			adminNormal := claim(f.root, "admin-normal.covered.example", success, false)
			normal := []string{"user.uncovered.example", "user.covered.example", "admin-normal.uncovered.example", "admin-normal.covered.example"}
			assertRoutes(http.StatusMovedPermanently, normal...)

			put(`{"restrict_project_domains":true,"require_dns_verification":true}`)
			assertRoutes(http.StatusNotFound, normal...)
			claim(f.alice, "denied.uncovered.example", http.StatusForbidden, false)
			claim(f.alice, "denied.covered.example", http.StatusForbidden, false)
			claim(f.root, "admin.uncovered.example", success, true)
			claim(f.root, "admin.covered.example", success, true)
			bypassed := []string{"admin.uncovered.example", "admin.covered.example"}
			assertRoutes(http.StatusMovedPermanently, bypassed...)

			put(`{"admin_bypass":false}`)
			assertRoutes(http.StatusNotFound, bypassed...)
			put(`{"admin_bypass":true}`)
			assertRoutes(http.StatusMovedPermanently, bypassed...)
			assertRoutes(http.StatusNotFound, normal...)

			if kind == targetEnvironment {
				route := decodeBody[Record](t, adminNormal.Body.Bytes())
				accountRequest(t, f.h, "PATCH", "routes/"+route.ID, `{"path_prefix":"/"}`, f.alice, http.StatusForbidden)
				accountRequest(t, f.h, "PATCH", "routes/"+route.ID, `{"path_prefix":"/"}`, f.root, success)
				assertRoutes(http.StatusMovedPermanently, route.Host)
			}

			put(`{"restrict_project_domains":false,"require_dns_verification":false,"admin_bypass":false}`)
			assertRoutes(http.StatusMovedPermanently, normal...)
			assertRoutes(http.StatusMovedPermanently, bypassed...)
		})
	}
}
