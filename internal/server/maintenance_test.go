package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/router"
)

func TestMaintenanceAPIAndRouterSync(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	envs := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", base, "", f.alice, 200).Body.Bytes())
	if len(envs) != 1 || !envs[0].Production {
		t.Fatalf("environments = %+v", envs)
	}
	env := envs[0]
	maintPath := base + "/" + env.ID + "/maintenance"

	// Set up a running upstream and a route for Production.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "live-app-ok")
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	port, _ := strconv.Atoi(u.Port())

	seedCoverage(t, f.a, f.workspace.ID, "maint.example.test", false)
	app := Record{ID: "app-maint", Kind: "apps", Owner: f.aliceID, Parent: f.project.ID, ProjectID: f.project.ID, Name: "web", Port: port, Active: "dep-maint"}
	dep := Record{ID: "dep-maint", Kind: "deployments", Parent: app.ID, ProjectID: f.project.ID, AppID: app.ID, Status: "running", IP: u.Hostname()}
	for _, rec := range []Record{app, dep} {
		if err := f.a.store.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	accountRequest(t, f.h, "POST", "routes",
		fmt.Sprintf(`{"project_id":%q,"container_id":%q,"host":"maint.example.test","path_prefix":"/","port":%d}`, f.project.ID, app.ID, port),
		f.root, 200)

	// Normal request reaches upstream before maintenance is enabled.
	req := httptest.NewRequest("GET", "http://maint.example.test/", nil)
	req.Host = "maint.example.test"
	req.RemoteAddr = "198.51.100.20:5555"
	w := httptest.NewRecorder()
	f.a.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "live-app-ok" {
		t.Fatalf("before maintenance: status=%d body=%q", w.Code, w.Body.String())
	}

	// Default GET shows disabled.
	initial := decodeBody[maintenanceResponse](t, accountRequest(t, f.h, "GET", maintPath, "", f.alice, 200).Body.Bytes())
	if initial.Maintenance.Enabled || initial.Maintenance.BypassTokenConfigured {
		t.Fatalf("unexpected initial state: %+v", initial)
	}

	// Invalid CIDR rejected with 400.
	accountRequest(t, f.h, "PUT", maintPath, `{"enabled":true,"bypass_cidrs":["bad-cidr"]}`, f.alice, 400)

	// Enable maintenance with headline, message, retry_after, CIDR, and token.
	updateBody := fmt.Sprintf(`{
		"version": %d,
		"enabled": true,
		"headline": "Planned database migration",
		"message": "Read-only upgrade in progress.",
		"retry_after_seconds": 180,
		"eta": "15 minutes",
		"bypass_cidrs": ["203.0.113.5"],
		"bypass_token": "ops-bypass-42"
	}`, initial.Version)
	updated := decodeBody[maintenanceResponse](t, accountRequest(t, f.h, "PUT", maintPath, updateBody, f.alice, 200).Body.Bytes())
	if !updated.Maintenance.Enabled || updated.Maintenance.Headline != "Planned database migration" || updated.Maintenance.BypassToken != "ops-bypass-42" || !updated.Maintenance.BypassTokenConfigured {
		t.Fatalf("unexpected updated maintenance: %+v", updated)
	}

	// Stale version returns 409 Conflict.
	accountRequest(t, f.h, "PUT", maintPath, fmt.Sprintf(`{"version":%d,"enabled":false}`, initial.Version), f.alice, 409)

	// Unauthorized user (bob) cannot read or mutate.
	accountRequest(t, f.h, "GET", maintPath, "", f.bob, 404)
	accountRequest(t, f.h, "PUT", maintPath, `{"enabled":false}`, f.bob, 404)

	// Public visitor now receives branded 503 Maintenance page.
	wMaint := httptest.NewRecorder()
	f.a.ServeHTTP(wMaint, req)
	if wMaint.Code != 503 || wMaint.Header().Get("Retry-After") != "180" || !strings.Contains(wMaint.Body.String(), "Planned database migration") {
		t.Fatalf("during maintenance: status=%d retry=%q body=%s", wMaint.Code, wMaint.Header().Get("Retry-After"), wMaint.Body.String())
	}

	// Bypass by IP allowlist reaches live app.
	reqIP := httptest.NewRequest("GET", "http://maint.example.test/", nil)
	reqIP.Host = "maint.example.test"
	reqIP.RemoteAddr = "203.0.113.5:5555"
	wIP := httptest.NewRecorder()
	f.a.ServeHTTP(wIP, reqIP)
	if wIP.Code != 200 || wIP.Body.String() != "live-app-ok" || wIP.Header().Get(router.MaintenanceBypassHeader) != "1" {
		t.Fatalf("IP bypass: status=%d body=%q", wIP.Code, wIP.Body.String())
	}

	// Bypass by token header reaches live app.
	reqTok := httptest.NewRequest("GET", "http://maint.example.test/", nil)
	reqTok.Host = "maint.example.test"
	reqTok.RemoteAddr = "198.51.100.20:5555"
	reqTok.Header.Set(router.MaintenanceBypassHeader, "ops-bypass-42")
	wTok := httptest.NewRecorder()
	f.a.ServeHTTP(wTok, reqTok)
	if wTok.Code != 200 || wTok.Body.String() != "live-app-ok" {
		t.Fatalf("token bypass: status=%d body=%q", wTok.Code, wTok.Body.String())
	}

	// Disable maintenance (partial update preserves existing headline/message).
	off := decodeBody[maintenanceResponse](t, accountRequest(t, f.h, "PUT", maintPath, `{"enabled":false}`, f.alice, 200).Body.Bytes())
	if off.Maintenance.Enabled || off.Maintenance.Headline != "Planned database migration" {
		t.Fatalf("after off: %+v", off)
	}

	// Public visitor reaches live app again immediately.
	wAfter := httptest.NewRecorder()
	f.a.ServeHTTP(wAfter, req)
	if wAfter.Code != 200 || wAfter.Body.String() != "live-app-ok" {
		t.Fatalf("after maintenance off: status=%d body=%q", wAfter.Code, wAfter.Body.String())
	}
}
