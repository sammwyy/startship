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
	accountRequest(t, f.h, "PATCH", projectPath, `{"git_url":"https://example.test/repo","git_token":"private-token","root_dir":"app","port":4000}`, f.alice, 200)
	if err := f.a.store.Update(f.project.ID, func(r *Record) { r.GitURL = "https://user:token@example.test/repo?key=sensitive" }); err != nil {
		t.Fatal(err)
	}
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

func TestBlueprintExtendedRoundTripAndSync(t *testing.T) {
	source, target := newRBACFixture(t), newRBACFixture(t)
	for i, f := range []rbacFixture{source, target} {
		f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)
		f.a.dockerService = func(args ...string) (string, error) { return "ok", nil }
		f.a.recipes = nil
		integration := []string{"source-integration", "target-integration"}[i]
		err := f.a.store.Tx(func(tx *store.Tx) error {
			key, err := f.a.sealSecret(tx, nil, "blueprint-test", "test-key")
			if err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO github_app_registration VALUES(1,1,'client','app',?,?,NULL,0)", key, key); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO github_integrations(id,workspace_id,registration_id,installation_id,account_id,account_login,account_type,status,connected_at,connected_actor)
				VALUES(?,?,1,5,1,'org','Organization','active',0,'actor')`, integration, f.workspace.ID); err != nil {
				return err
			}
			_, err = tx.Exec("INSERT INTO github_repositories(integration_id,repository_id,full_name,default_branch,private,available) VALUES(?,4,'org/repo','main',1,1)", integration)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	path := func(f rbacFixture) string { return "workspaces/" + f.workspace.ID + "/blueprint" }
	const yml = `apiVersion: startship.io/v1alpha1
kind: StackBlueprint
projects:
  - key: p
    name: stack-api
    port: 8080
    github: {account: org, repository: org/repo}
    environments:
      - name: Production
        production: true
        access: [{subject_type: user, subject: bob, permission: logs.view}]
services:
  - key: cache
    name: stack-cache
    engine: redis
    version: "7.4"
    config: {password: "${secret:redis.password}"}
domains:
  - name: stack.example.test
    policies: {apex: selected, descendants: all}
    grants: [{project: p, environment: Production, coverage: apex, pattern_kind: zone}]
apps:
  - key: game
    name: stack-game
    recipe: minecraft
    config: {eula: "TRUE"}
    ports: {game: 25575}
backups:
  destinations:
    - {key: local, name: Local snapshots, kind: local, enabled: true}
  policies:
    - {service: cache, destination: local, enabled: true, keep_count: 5, keep_days: 14}
`
	first := blueprintRequest{YAML: yml, Secrets: map[string]string{"redis.password": "fixture-redis-secret"}}
	blueprintTestRequest(t, source, path(source)+"/apply", first, 201)
	exported := accountRequest(t, source.h, "GET", path(source), "", source.alice, 200).Body.String()
	for _, field := range []string{"domains:", "access:", "backups:", "apps:", "github:"} {
		if !strings.Contains(exported, field) {
			t.Errorf("missing %s", field)
		}
	}
	for _, value := range []string{"fixture-redis-secret", "source-integration", source.bobID} {
		if strings.Contains(exported, value) {
			t.Errorf("export leaked %q", value)
		}
	}
	manifest, err := parseBlueprint(exported)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Projects = slices.DeleteFunc(manifest.Projects, func(p blueprintProject) bool { return p.Name != "stack-api" })
	data, err := marshalBlueprint(manifest)
	if err != nil {
		t.Fatal(err)
	}
	req := blueprintRequest{YAML: string(data), Mode: "sync"}
	preview := blueprintTestRequest(t, target, path(target)+"/validate", req, 200)
	req.Secrets = map[string]string{}
	for _, key := range preview.RequiredSecrets {
		switch key {
		case "app.stack-game.config.eula":
			req.Secrets[key] = "TRUE"
		case "app.stack-game.config.version":
			req.Secrets[key] = "latest"
		case "app.stack-game.config.memory":
			req.Secrets[key] = "2G"
		default:
			req.Secrets[key] = "fixture-redis-secret"
		}
	}
	blueprintTestRequest(t, target, path(target)+"/apply", req, 201)
	req.Secrets = nil
	preview = blueprintTestRequest(t, target, path(target)+"/validate", req, 200)
	if !preview.CanApply || len(preview.RequiredSecrets) != 0 {
		t.Fatalf("no-op sync requested secrets: %+v", preview)
	}
	for _, c := range preview.Changes {
		if c.Action != "unchanged" {
			t.Errorf("second sync: %+v", c)
		}
	}
	noOp := blueprintTestRequest(t, target, path(target)+"/apply", req, 201)
	if !slices.Equal(noOp.Changes, preview.Changes) {
		t.Fatalf("applying the no-op disagreed with its diff: %+v", noOp)
	}
	req.YAML = strings.Replace(req.YAML, "port: 8080", "port: 9090", 1)
	req.YAML = strings.Replace(req.YAML, "keep_count: 5", "keep_count: 8", 1)
	result := blueprintTestRequest(t, target, path(target)+"/apply", req, 201)
	for _, kind := range []string{"project", "backup policy"} {
		if !slices.ContainsFunc(result.Changes, func(c blueprintChange) bool { return c.Kind == kind && c.Action == "update" }) {
			t.Errorf("no update for %s: %+v", kind, result)
		}
	}
	projects := target.a.store.List("projects", "")
	index := slices.IndexFunc(projects, func(p Record) bool { return p.Name == "stack-api" })
	if index < 0 || projects[index].Port != 9090 || projects[index].GitHub == nil || projects[index].GitHub.IntegrationID != "target-integration" {
		t.Fatal("project config did not reconcile against the target GitHub integration")
	}
}

func blueprintTestRequest(t *testing.T, f rbacFixture, path string, req blueprintRequest, status int) blueprintPreview {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return decodeBody[blueprintPreview](t, accountRequest(t, f.h, "POST", path, string(body), f.alice, status).Body.Bytes())
}
