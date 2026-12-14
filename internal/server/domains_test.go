package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func seedCoverage(t *testing.T, a *Server, ws, name string, subdomains bool) WorkspaceDomain {
	t.Helper()
	d, valid := parseDomain(name, subdomains)
	if !valid {
		t.Fatal("invalid fixture domain", name)
	}
	d.ID, d.WorkspaceID, d.Created, d.CreatedBy = randomID(), ws, nowStamp(), "fixture"
	for zone := range d.Policies {
		d.Policies[zone] = policyAll
	}
	if err := a.store.Tx(func(tx *store.Tx) error { return a.insertDomain(tx, d) }); err != nil {
		t.Fatal(err)
	}
	return d
}

func seedClaimedRoute(t *testing.T, a *Server, route Record) {
	t.Helper()
	if err := a.store.Tx(func(tx *store.Tx) error {
		return a.saveEnvironmentRoute(context.Background(), tx, "", route, "", false)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPendingOnboardingRouteBindsToSelectedRoot(t *testing.T) {
	f := newRBACFixture(t)
	seedCoverage(t, f.a, f.workspace.ID, "website.example.test", false)
	body := fmt.Sprintf(`{"project_id":%q,"host":"website.example.test","root_dir":"frontend","force_https":true}`, f.project.ID)
	route := decodeBody[Record](t, accountRequest(t, f.h, "POST", "routes", body, f.alice, 200).Body.Bytes())
	if route.AppID != "" || !route.ForceHTTPS || !f.a.committedEnvironmentRoute(route) {
		t.Fatalf("pending route not claimed: %+v", route)
	}
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		return bindPendingProjectRoutes(tx, f.project, []Record{{ID: "api", RootDir: "backend"}, {ID: "website", RootDir: "frontend"}})
	}); err != nil {
		t.Fatal(err)
	}
	if bound, err := f.a.store.Get(route.ID); err != nil || bound.AppID != "website" || !bound.ForceHTTPS {
		t.Fatalf("bound route: %+v, %v", bound, err)
	}
}

func TestWorkspaceDomains(t *testing.T) {
	f := newRBACFixture(t)
	base := "workspaces/" + f.workspace.ID + "/domains"
	f.assign(t, f.alice, f.bobID, "contributor", scopeWorkspace, f.workspace.ID, 201)
	accountRequest(t, f.h, "POST", base, `{"name":"example.com"}`, f.bob, 403)
	accountRequest(t, f.h, "POST", base, `{"name":"bad_domain"}`, f.alice, 400)
	exact := decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", base, `{"name":"Example.com.","policies":{"apex":"all"}}`, f.alice, 201).Body.Bytes())
	wild := decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", base, `{"name":"*.apps.example.com","policies":{"descendants":"all"}}`, f.alice, 201).Body.Bytes())
	if exact.Name != "example.com" || !exact.Apex || exact.Subdomains || wild.Name != "apps.example.com" || wild.Apex || !wild.Subdomains {
		t.Fatal(exact, wild)
	}
	accountRequest(t, f.h, "POST", base, `{"name":"example.com"}`, f.alice, 409)
	other := f.a.store.List("workspaces", f.rootID)[0]
	accountRequest(t, f.h, "POST", "workspaces/"+other.ID+"/domains", `{"name":"shop.apps.example.com"}`, f.root, 409)
	accountRequest(t, f.h, "POST", "workspaces/"+other.ID+"/domains", `{"name":"other.com","subdomains":true}`, f.root, 201)

	f.a.store.Save(Record{ID: "web", Kind: "apps", Owner: f.aliceID, ProjectID: f.project.ID, Name: "web"})
	route := func(host string, status int) {
		t.Helper()
		accountRequest(t, f.h, "POST", "routes", `{"project_id":"`+f.project.ID+`","container_id":"web","host":"`+host+`","path_prefix":"/"}`, f.bob, status)
	}
	route("example.com", 200)
	route("shop.apps.example.com", 200)
	route("deep.shop.apps.example.com", 200)
	route("apps.example.com", 403)
	route("www.example.com", 403)
	route("x.other.com", 403)
	accountRequest(t, f.h, "POST", "routes", `{"project_id":"`+f.project.ID+`","container_id":"web","host":"anything.test","path_prefix":"/"}`, f.root, 403)

	list := decodeBody[struct {
		Domains   []WorkspaceDomain `json:"domains"`
		CanManage bool              `json:"can_manage"`
	}](t, accountRequest(t, f.h, "GET", base, "", f.bob, 200).Body.Bytes())
	if list.CanManage || len(list.Domains) != 2 || list.Domains[0].Routes != 2 || list.Domains[1].Routes != 1 {
		t.Fatal(list)
	}
	accountRequest(t, f.h, "GET", base, "", f.root, 200)
	accountRequest(t, f.h, "DELETE", base+"/"+wild.ID, "", f.alice, 409)
	for _, r := range f.a.store.List("routes", "") {
		if wild.matches(r.Host) {
			accountRequest(t, f.h, "DELETE", "routes/"+r.ID, "", f.alice, 200)
		}
	}
	accountRequest(t, f.h, "DELETE", base+"/"+wild.ID, "", f.bob, 403)
	accountRequest(t, f.h, "DELETE", base+"/"+wild.ID, "", f.alice, 200)
	var n int
	f.a.store.DB.QueryRow("SELECT count(*) FROM audit_log WHERE action LIKE 'domain.%' AND actor_id=?", f.aliceID).Scan(&n)
	if n != 3 {
		t.Fatal("domain audit entries", n)
	}
}

func TestDomainDelegationAndExclusiveClaims(t *testing.T) {
	f := newRBACFixture(t)
	ws := "workspaces/" + f.workspace.ID + "/domains"
	f.assign(t, f.alice, f.bobID, "contributor", scopeProject, f.project.ID, 201)
	for _, p := range []Record{f.project, f.second} {
		if err := f.a.store.Save(Record{ID: p.ID + "-web", Kind: "apps", Owner: p.Owner, Parent: p.ID, ProjectID: p.ID}); err != nil {
			t.Fatal(err)
		}
	}
	register := func(name string) WorkspaceDomain {
		t.Helper()
		return decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", ws, fmt.Sprintf(`{"name":%q,"subdomains":true}`, name), f.alice, 201).Body.Bytes())
	}
	domain := register("BÜCHER.example.")
	if domain.Name != "xn--bcher-kva.example" || domain.policy("apex") != policyRestricted || !domain.Subdomains {
		t.Fatal(domain)
	}
	base := ws + "/" + domain.ID
	grant := func(project, coverage, kind, pattern string, status int) domainGrant {
		t.Helper()
		body := fmt.Sprintf(`{"project_id":%q,"coverage":%q,"pattern_kind":%q,"pattern":%q}`, project, coverage, kind, pattern)
		res := accountRequest(t, f.h, "POST", base+"/grants", body, f.alice, status)
		if status == 201 {
			return decodeBody[domainGrant](t, res.Body.Bytes())
		}
		return domainGrant{}
	}
	route := func(p Record, cookie *http.Cookie, host, path string, status int) Record {
		t.Helper()
		body := fmt.Sprintf(`{"project_id":%q,"container_id":%q,"host":%q,"path_prefix":%q}`, p.ID, p.ID+"-web", host, path)
		res := accountRequest(t, f.h, "POST", "routes", body, cookie, status)
		if status == 200 {
			return decodeBody[Record](t, res.Body.Bytes())
		}
		return Record{}
	}
	host := "app.bücher.example"
	route(f.project, f.root, host, "/", 403)
	grant(f.project.ID, "descendants", "namespace", "bücher.example", 400)
	wild := grant(f.project.ID, "descendants", "wildcard", "*.BÜCHER.example.", 201)
	grant(f.second.ID, "descendants", "host", host, 201)
	grant(f.project.ID, "apex", "host", "bücher.example", 201)
	grant(f.project.ID, "descendants", "namespace", "preview.bücher.example", 201)
	route(f.project, f.bob, "BÜCHER.example.", "/", 200)
	first := route(f.project, f.bob, host, "/", 200)
	second := route(f.project, f.bob, "APP.BÜCHER.example.", "/api", 200)
	route(f.second, f.alice, host, "/different", 409)
	route(f.project, f.bob, "too.deep.bücher.example", "/", 403)
	route(f.project, f.bob, "a.b.preview.bücher.example", "/", 200)
	accountRequest(t, f.h, "GET", base+"/grants", "", f.bob, 403)
	elig := accountRequest(t, f.h, "GET", "projects/"+f.project.ID+"/eligible-domains", "", f.bob, 200)
	if strings.Contains(elig.Body.String(), f.second.ID) || !strings.Contains(elig.Body.String(), wild.Pattern) {
		t.Fatal(elig.Body.String())
	}
	accountRequest(t, f.h, "POST", ws, `{"name":"app.bücher.example"}`, f.alice, 409)
	accountRequest(t, f.h, "DELETE", "routes/"+first.ID, "", f.bob, 200)
	route(f.second, f.alice, host, "/", 409)
	accountRequest(t, f.h, "DELETE", "routes/"+second.ID, "", f.bob, 200)
	nested := register(host)
	route(f.second, f.alice, host, "/", 403)
	route(f.second, f.alice, "not."+host, "/", 403)
	accountRequest(t, f.h, "DELETE", ws+"/"+nested.ID, "", f.alice, 200)
	taken := route(f.second, f.alice, host, "/", 200)
	blocked := accountRequest(t, f.h, "PATCH", base, `{"policies":{"descendants":"selected"}}`, f.alice, 409)
	if !strings.Contains(blocked.Body.String(), taken.Host) {
		t.Fatal(blocked.Body.String())
	}
	accountRequest(t, f.h, "PATCH", base+"?detach=true", `{"policies":{"descendants":"selected"}}`, f.alice, 200)
	accountRequest(t, f.h, "GET", "routes/"+taken.ID, "", f.alice, 404)
	grant(f.project.ID, "descendants", "host", host, 400)
	grant(f.project.ID, "descendants", "zone", "", 201)
	route(f.project, f.bob, host, "/", 200)
}

func TestPersistentEnvironmentDomainClaim(t *testing.T) {
	f := newRBACFixture(t)
	project := "projects/" + f.project.ID
	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return accountRequest(t, f.h, method, path, body, f.alice, status)
	}
	env := decodeBody[environmentRead](t, call("POST", project+"/environments", `{"name":"Staging"}`, 200).Body.Bytes())
	for _, app := range []Record{
		{ID: "production-web", Kind: "apps", Owner: f.project.Owner, Parent: f.project.ID, ProjectID: f.project.ID},
		{ID: "staging-web", Kind: "apps", Owner: f.project.Owner, Parent: f.project.ID, ProjectID: f.project.ID, EnvironmentID: env.ID, BuildType: "compose", Port: 8080},
	} {
		if err := f.a.store.Save(app); err != nil {
			t.Fatal(err)
		}
	}
	domains := "workspaces/" + f.workspace.ID + "/domains"
	domain := decodeBody[WorkspaceDomain](t, call("POST", domains, `{"name":"example.com","subdomains":true}`, 201).Body.Bytes())
	target := project + "/environments/" + env.ID
	body := `{"container_id":"staging-web","host":"staging.example.com"}`
	call("POST", target+"/routes", body, 403)
	call("POST", domains+"/"+domain.ID+"/grants", fmt.Sprintf(`{"project_id":%q,"environment_id":%q,"coverage":"descendants","pattern_kind":"host","pattern":"staging.example.com"}`, f.project.ID, env.ID), 201)
	if result := call("GET", target+"/eligible-domains", "", 200); !strings.Contains(result.Body.String(), "staging.example.com") {
		t.Fatal(result.Body.String())
	}
	if result := call("GET", project+"/eligible-domains", "", 200); strings.Contains(result.Body.String(), "staging.example.com") {
		t.Fatal(result.Body.String())
	}
	call("POST", target+"/routes", `{"container_id":"production-web","host":"staging.example.com"}`, 400)
	call("POST", target+"/routes", `{"container_id":"staging-web","host":"staging.example.com","port":9090}`, 400)
	route := decodeBody[Record](t, call("POST", target+"/routes", body, 200).Body.Bytes())
	if route.EnvironmentID != env.ID || !f.a.committedEnvironmentRoute(route) {
		t.Fatalf("route was not claimed by Staging: %+v", route)
	}
	call("PATCH", "routes/"+route.ID, `{"container_id":"production-web"}`, 400)
}

func TestDomainPolicyMutationRacesRouteCreation(t *testing.T) {
	f := newRBACFixture(t)
	domain := seedCoverage(t, f.a, f.workspace.ID, "race.example", false)
	if err := f.a.store.Save(Record{ID: "app", Kind: "apps", ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	var codes [2]int
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, action := range []struct{ method, path, body string }{
		{"POST", "routes", fmt.Sprintf(`{"project_id":%q,"container_id":"app","host":"race.example"}`, f.project.ID)},
		{"PATCH", "workspaces/" + f.workspace.ID + "/domains/" + domain.ID, `{"policies":{"apex":"restricted"}}`},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(action.method, "/api/"+action.path, strings.NewReader(action.body))
			req.AddCookie(f.alice)
			w := httptest.NewRecorder()
			f.h.ServeHTTP(w, req)
			codes[i] = w.Code
		}()
	}
	close(start)
	wg.Wait()
	if codes != [2]int{200, 409} && codes != [2]int{403, 200} {
		t.Fatal(codes)
	}
}

func TestDetachReleasesClaimWithoutRoutes(t *testing.T) {
	f := newRBACFixture(t)
	if err := f.a.store.Save(Record{ID: f.project.ID + "-web", Kind: "apps", Owner: f.project.Owner, Parent: f.project.ID, ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	domains := "workspaces/" + f.workspace.ID + "/domains"
	domain := decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", domains, `{"name":"example.com","subdomains":true,"policies":{"descendants":"all"}}`, f.alice, 201).Body.Bytes())
	var production string
	if err := f.a.store.DB.QueryRow("SELECT id FROM environments WHERE project_id=? AND production=1", f.project.ID).Scan(&production); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.store.DB.Exec("INSERT INTO host_claims(host,workspace_id,target_kind,target_id,created_at) VALUES('ghost.example.com',?,'environment',?,1)", f.workspace.ID, production); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, f.h, "DELETE", domains+"/"+domain.ID, "", f.alice, 409)
	accountRequest(t, f.h, "DELETE", domains+"/"+domain.ID+"?detach=true", "", f.alice, 200)
	var claims int
	if err := f.a.store.DB.QueryRow("SELECT count(*) FROM host_claims WHERE host='ghost.example.com'").Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("claim kept after detach: %d, err=%v", claims, err)
	}
	accountRequest(t, f.h, "POST", domains, `{"name":"example.com","subdomains":true,"policies":{"descendants":"all"}}`, f.alice, 201)
	body := fmt.Sprintf(`{"project_id":%q,"container_id":%q,"host":"ghost.example.com","path_prefix":"/"}`, f.project.ID, f.project.ID+"-web")
	if route := decodeBody[Record](t, accountRequest(t, f.h, "POST", "routes", body, f.root, 200).Body.Bytes()); route.EnvironmentID != "" || !f.a.committedEnvironmentRoute(route) {
		t.Fatalf("hostname not reusable after detach: %+v", route)
	}
}

func TestDomainCoverageAddedToExistingName(t *testing.T) {
	f := newRBACFixture(t)
	if err := f.a.store.Save(Record{ID: f.project.ID + "-web", Kind: "apps", Owner: f.project.Owner, Parent: f.project.ID, ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	domains := "workspaces/" + f.workspace.ID + "/domains"
	wildcard := decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", domains, `{"name":"*.startship.sh","policies":{"descendants":"all"}}`, f.alice, 201).Body.Bytes())
	body := fmt.Sprintf(`{"project_id":%q,"container_id":%q,"host":"startship.sh","path_prefix":"/"}`, f.project.ID, f.project.ID+"-web")
	accountRequest(t, f.h, "POST", "routes", body, f.alice, 403)

	merged := decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", domains, `{"name":"startship.sh","policies":{"apex":"all"}}`, f.alice, 200).Body.Bytes())
	if merged.ID != wildcard.ID || !merged.Apex || !merged.Subdomains || merged.Policies[coverageApex] != policyAll || merged.Policies[coverageDescendants] != policyAll {
		t.Fatalf("apex not added to the existing domain: %+v", merged)
	}
	if n := len(f.a.domains(f.workspace.ID)); n != 1 {
		t.Fatalf("domains = %d, want 1", n)
	}
	accountRequest(t, f.h, "POST", "routes", body, f.alice, 200)
	accountRequest(t, f.h, "POST", domains, `{"name":"startship.sh"}`, f.alice, 409)
	accountRequest(t, f.h, "POST", domains, `{"name":"*.startship.sh"}`, f.alice, 409)
}
