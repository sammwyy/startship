package server

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestBlueprintRoundTrip(t *testing.T) {
	f := newRBACFixture(t)
	projectPath := "projects/" + f.project.ID
	accountRequest(t, f.h, "PATCH", projectPath, `{"git_url":"https://user:token@example.test/repo?key=sensitive","git_token":"private-token","root_dir":"app","port":4000}`, f.alice, 200)
	envs := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", projectPath+"/environments", "", f.alice, 200).Body.Bytes())
	accountRequest(t, f.h, "PUT", projectPath+"/environments/"+envs[0].ID+"/secrets/PRIVATE", `{"value":"encrypted-secret"}`, f.alice, 200)
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		return tx.ReplaceEnvironmentInputs(envs[0].ID, map[string]map[string]string{
			"build": {"ARG": "private-build"}, "runtime": {"MODE": "private-mode"},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveService(Service{ID: "cache", WorkspaceID: f.workspace.ID, Name: "cache", Engine: "redis", Version: "7.4", VolumeID: "data", Config: map[string]string{"password": "private-cache"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveVolume(Volume{ID: "data", WorkspaceID: f.workspace.ID, Name: "cache-data", ServiceID: "cache"}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveConnection(Connection{ID: "cache-link", WorkspaceID: f.workspace.ID, From: Endpoint{"project", f.project.ID}, To: Endpoint{"service", "cache"}, Alias: "cache"}); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, f.h, "POST", projectPath+"/environments/"+envs[0].ID+"/service-bindings", `{"service_id":"cache","alias":"cache","confirm_shared_credentials":true}`, f.alice, 200)
	path := projectPath + "/blueprint"
	res := accountRequest(t, f.h, "GET", path, "", f.alice, 200)
	yml := res.Body.String()
	if res.Header().Get("Content-Disposition") != `attachment; filename="startship.yaml"` ||
		yml != accountRequest(t, f.h, "GET", path, "", f.alice, 200).Body.String() {
		t.Fatal("manifest attachment is not deterministic")
	}
	for _, s := range []string{"private-token", "private-cache", "encrypted-secret", "private-build", "private-mode", "user:token", "sensitive", f.project.ID, "name: web"} {
		if strings.Contains(yml, s) {
			t.Errorf("manifest exposed %q", s)
		}
	}
	workspace := "workspaces/" + f.workspace.ID + "/blueprint"
	workspaceManifest := accountRequest(t, f.h, "GET", workspace, "", f.alice, 200).Body.String()
	if !strings.Contains(workspaceManifest, "name: web") {
		t.Fatal("workspace export omitted its second project")
	}
	request := blueprintRequest{YAML: yml, Prefix: "copy-"}
	preview := blueprintTestRequest(t, f, workspace+"/validate", request, 200)
	if preview.CanApply || len(preview.RequiredSecrets) != 6 || len(preview.Changes) != 6 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	blueprintTestRequest(t, f, workspace+"/apply", request, 409)
	if got := len(f.projects(t, f.alice)); got != 2 {
		t.Fatalf("dry run or rejected apply created projects: %d", got)
	}
	request.Secrets = map[string]string{}
	for _, key := range preview.RequiredSecrets {
		request.Secrets[key] = "restored-" + key
	}
	var dockerCalls []string
	f.a.dockerService = func(args ...string) (string, error) {
		dockerCalls = append(dockerCalls, strings.Join(args, " "))
		return "ok", nil
	}
	if result := blueprintTestRequest(t, f, workspace+"/apply", request, 201); !result.CanApply {
		t.Fatal(result)
	}
	var copied Record
	for _, p := range f.a.store.List("projects", f.aliceID) {
		if p.Name == "copy-api" {
			copied = p
		}
	}
	if copied.ID == "" || copied.GitURL != "https://example.test/repo" || copied.Port != 4000 ||
		copied.GitToken != request.Secrets["project-1.git_token"] || copied.Env["KEY"] != request.Secrets["project-1.env.KEY"] {
		t.Fatal("project configuration or credentials were not restored")
	}
	var secrets map[string]string
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		e, err := tx.ProductionEnvironment(copied.ID)
		if err != nil {
			return err
		}
		inputs, err := tx.EnvironmentInputs(e.ID)
		if err != nil {
			return err
		}
		if inputs["build"]["ARG"] != request.Secrets["project-1.environment-1.build.ARG"] || inputs["runtime"]["MODE"] != request.Secrets["project-1.environment-1.runtime.MODE"] {
			return errors.New("environment inputs not restored")
		}
		secrets, err = snapshotEnvironmentSecrets(tx, e.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runtime, err := f.a.runtimeEnvironmentSecrets(Record{EnvironmentSecrets: secrets, EnvironmentTarget: decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", "projects/"+copied.ID+"/environments", "", f.alice, 200).Body.Bytes())[0].ID})
	if err != nil || runtime["PRIVATE"] != request.Secrets["project-1.environment-1.secrets.PRIVATE"] {
		t.Fatal("encrypted secret was not restored")
	}
	connections := f.a.connections(f.workspace.ID)
	if len(connections) != 2 || !slices.ContainsFunc(connections, func(c Connection) bool { return c.From.ID == copied.ID && c.To.ID != "cache" }) {
		t.Fatal("connection did not resolve to the imported resources")
	}
	if len(dockerCalls) != 1 || !strings.HasPrefix(dockerCalls[0], "volume create startship-vol-") {
		t.Fatalf("unexpected Docker activity: %v", dockerCalls)
	}
}

func TestBlueprintConflictAndRollback(t *testing.T) {
	f := newRBACFixture(t)
	path := "workspaces/" + f.workspace.ID + "/blueprint"
	yml := `apiVersion: startship.io/v1alpha1
kind: StackBlueprint
projects:
  - {key: api, name: api}
volumes:
  - {key: one, name: one, project: api, mount_path: /data}
  - {key: two, name: two}
`
	request := blueprintRequest{YAML: yml}
	if preview := blueprintTestRequest(t, f, path+"/validate", request, 200); preview.CanApply || preview.Changes[0].Action != "conflict" {
		t.Fatal(preview)
	}
	request.Conflict = "skip"
	if preview := blueprintTestRequest(t, f, path+"/validate", request, 200); !preview.CanApply || preview.Changes[2].Action != "skip" {
		t.Fatal(preview)
	}
	request.Conflict = "rename"
	if preview := blueprintTestRequest(t, f, path+"/validate", request, 200); !preview.CanApply || preview.Changes[0].Name != "api-2" {
		t.Fatal(preview)
	}
	var calls [][]string
	f.a.dockerService = func(args ...string) (string, error) {
		calls = append(calls, args)
		if len(calls) == 2 {
			return "", errors.New("second volume failed")
		}
		return "ok", nil
	}
	blueprintTestRequest(t, f, path+"/apply", request, 500)
	if len(calls) != 3 || calls[2][1] != "rm" || calls[2][2] != calls[0][2] {
		t.Fatalf("volume rollback: %v", calls)
	}
	if len(f.projects(t, f.alice)) != 2 || len(listResources[Volume](f.a, "volumes", f.workspace.ID)) != 0 {
		t.Fatal("failed import left database records")
	}
}

func TestBlueprintAuthorization(t *testing.T) {
	f := newRBACFixture(t)
	f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)
	path := "workspaces/" + f.workspace.ID + "/blueprint"
	accountRequest(t, f.h, "GET", path, "", f.bob, 403)
	accountRequest(t, f.h, "POST", path+"/validate", `{"yaml":"apiVersion: startship.io/v1alpha1\nkind: StackBlueprint\nprojects: [{key: a, name: a}]"}`, f.bob, 403)
}

func blueprintTestRequest(t *testing.T, f rbacFixture, path string, req blueprintRequest, status int) blueprintPreview {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return decodeBody[blueprintPreview](t, accountRequest(t, f.h, "POST", path, string(body), f.alice, status).Body.Bytes())
}
