package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestEnvironmentAccessRestrictsInheritedRights(t *testing.T) {
	f := newRBACFixture(t)
	f.assign(t, f.alice, f.bobID, "contributor", scopeProject, f.project.ID, 201)
	base := "projects/" + f.project.ID
	call := func(method, path, body string, cookie *http.Cookie, status int) []byte {
		t.Helper()
		return accountRequest(t, f.h, method, path, body, cookie, status).Body.Bytes()
	}
	prod := decodeBody[[]environmentRead](t, call("GET", base+"/environments", "", f.bob, 200))[0]
	stage := decodeBody[environmentRead](t, call("POST", base+"/environments", `{"name":"Staging"}`, f.root, 200))
	prodPath, stagePath := base+"/environments/"+prod.ID, base+"/environments/"+stage.ID
	policy := func(path string) environmentAccessPolicy {
		return decodeBody[environmentAccessPolicy](t, call("GET", path+"/access", "", f.root, 200))
	}
	call("GET", prodPath+"/access", "", f.bob, 403)
	release := Record{ID: "staging-release", Kind: "releases", ProjectID: f.project.ID, Owner: f.project.Owner, EnvironmentID: stage.ID, Log: "test log"}
	if err := f.a.store.Save(release); err != nil {
		t.Fatal(err)
	}
	sub := &liveSub{Topic: "release_log", ReleaseID: release.ID}
	if _, _, why := f.a.liveAccess(f.bobID, sub); why != "" {
		t.Fatalf("initial log access: %s", why)
	}
	ver := policy(prodPath).Version
	call("PUT", prodPath+"/access", fmt.Sprintf(`{"version":%d,"denies":[],"allow":["deploy"]}`, ver), f.root, 400)
	rules := fmt.Sprintf(`{"version":%d,"denies":[{"subject_type":"role","subject_id":"contributor","permission":"deploy"},{"subject_type":"user","subject_id":%q,"permission":"project.environment"}]}`, ver, f.bobID)
	call("PUT", prodPath+"/access", rules, f.root, 200)
	call("PUT", prodPath+"/access", rules, f.root, 409)
	call("POST", base+"/deploy", "{}", f.bob, 403)
	call("POST", prodPath+"/deployments", "{}", f.bob, 403)
	call("GET", prodPath+"/inputs", "", f.bob, 403)
	call("GET", stagePath+"/inputs", "", f.bob, 200)
	ver = policy(stagePath).Version
	call("PUT", stagePath+"/access", fmt.Sprintf(`{"version":%d,"denies":[{"subject_type":"user","subject_id":%q,"permission":"project.view"}]}`, ver, f.bobID), f.root, 200)
	call("GET", stagePath+"/deployments", "", f.bob, 404)
	call("GET", "releases/"+release.ID, "", f.bob, 404)
	if out := call("GET", "releases?project_id="+f.project.ID, "", f.bob, 200); strings.Contains(string(out), release.ID) {
		t.Fatalf("aggregate history leaked a restricted release: %s", out)
	}
	if _, _, why := f.a.liveAccess(f.bobID, sub); why != "forbidden" {
		t.Fatalf("restricted log access: %q", why)
	}
	data, _, _, why := f.a.liveData(t.Context(), f.bobID, &liveSub{Topic: "environments", ProjectID: f.project.ID})
	if visible, _ := data.([]environmentRead); why != "" || len(visible) != 1 || visible[0].ID != prod.ID {
		t.Fatalf("live environments = %+v, %s", data, why)
	}
	call("GET", stagePath+"/deployments", "", f.root, 200)
}
