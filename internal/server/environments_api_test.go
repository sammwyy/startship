package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestEnvironmentReadAPI(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	get := func(path string, cookie *http.Cookie, code int) []byte {
		return accountRequest(t, f.h, "GET", path, "", cookie, code).Body.Bytes()
	}
	envs := decodeBody[[]environmentRead](t, get(base, f.alice, 200))
	if len(envs) != 1 || !envs[0].Production || envs[0].Name != "Production" {
		t.Fatalf("environments = %+v", envs)
	}
	env := envs[0]
	envPath := base + "/" + env.ID
	if got := decodeBody[environmentRead](t, get(envPath, f.alice, 200)); got.ID != env.ID || got.ProjectID != f.project.ID {
		t.Fatalf("environment = %+v", got)
	}
	history := envPath + "/deployments"
	if got := string(get(history, f.alice, 200)); strings.TrimSpace(got) != `{"deployments":[]}` {
		t.Fatalf("empty history = %s", got)
	}
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		for _, id := range []string{"aa", "bb"} {
			if _, err := tx.InsertDeployment(store.Deployment{ID: id, EnvironmentID: env.ID, ProjectID: f.project.ID, CreatedAt: 1,
				Snapshot: store.DeploymentSnapshot{SourceRef: "main", EnvHashes: map[string]string{"SECRET": "secret-digest"}, TestCommand: "secret-command"}}); err != nil {
				return err
			}
		}
		if err := tx.InsertArtifact(store.BuildArtifact{ID: "artifact", ProjectID: f.project.ID, Strategy: "standard",
			Manifest: store.ArtifactManifest{Version: 1, Outputs: []store.ArtifactOutput{{LogicalKey: ".", Kind: "container", ImageID: "sha256:fixture"}}}}); err != nil {
			return err
		}
		if err := tx.LinkArtifact("aa", "artifact"); err != nil {
			return err
		}
		if err := tx.UpsertOutput(store.DeploymentOutput{ID: "output", DeploymentID: "aa", LogicalKey: ".", Kind: "container", Health: "ready"}); err != nil {
			return err
		}
		if err := tx.SetDeploymentState("aa", []string{"queued"}, "activating", ""); err != nil {
			return err
		}
		if err := tx.Activate(env.ID, "aa"); err != nil {
			return err
		}
		return tx.SetDeploymentState("bb", []string{"queued"}, "failed", "interrupted")
	}); err != nil {
		t.Fatal(err)
	}
	page := decodeBody[deploymentPage](t, get(history+"?limit=1", f.alice, 200))
	if len(page.Deployments) != 1 || page.NextCursor == "" || page.Deployments[0].ID != "aa" ||
		!page.Deployments[0].Active || len(page.Deployments[0].Outputs) != 1 || page.Deployments[0].ArtifactID == nil {
		t.Fatalf("first page = %+v", page)
	}
	next := decodeBody[deploymentPage](t, get(history+"?limit=1&cursor="+page.NextCursor, f.alice, 200))
	if len(next.Deployments) != 1 || next.NextCursor != "" || next.Deployments[0].ID != "bb" ||
		next.Deployments[0].Active || next.Deployments[0].ErrorCode == nil || *next.Deployments[0].ErrorCode != "interrupted" {
		t.Fatalf("second page = %+v", next)
	}
	for _, suffix := range []string{"?limit=0", "?limit=101", "?cursor=!"} {
		get(history+suffix, f.alice, 400)
	}
	raw := get(history+"/aa", f.alice, 200)
	detail := decodeBody[deploymentDetailRead](t, raw)
	if detail.ArtifactManifest == nil || len(detail.ArtifactManifest.Outputs) != 1 || detail.Snapshot.SourceRef != "main" ||
		len(detail.Snapshot.EnvNames) != 1 || strings.Contains(string(raw), "secret-") {
		t.Fatalf("deployment detail = %s", raw)
	}
	get(history+"/aa", f.bob, 404)
	other := f.a.store.List("workspaces", f.bobID)[0]
	otherProject := decodeBody[Record](t, accountRequest(t, f.h, "POST", "projects",
		fmt.Sprintf(`{"name":"other","workspace_id":%q}`, other.ID), f.root, 200).Body.Bytes())
	otherBase := "projects/" + otherProject.ID + "/environments"
	otherEnv := decodeBody[[]environmentRead](t, get(otherBase, f.root, 200))[0]
	get(otherBase+"/"+env.ID, f.root, 404)
	get(base+"/"+otherEnv.ID, f.root, 404)
	get(otherBase+"/"+otherEnv.ID+"/deployments/aa", f.root, 404)
	accountRequest(t, f.h, "POST", base, "{}", f.alice, 400)

	_, token := mintToken(t, f.h, f.root, fmt.Sprintf(`{"name":"environments","workspaces":[%q],"access":"operate"}`, f.workspace.ID))
	if got := bearerCall(t, f.h, "GET", history+"/aa", "", token, 200).Body.Bytes(); string(got) != string(raw) {
		t.Fatalf("token detail = %s, want %s", got, raw)
	}
	bearerCall(t, f.h, "GET", otherBase, "", token, 404)

	_, mcpToken := mintToken(t, f.h, f.root, fmt.Sprintf(`{"name":"mcp","workspaces":[%q],"access":"operate","mcp":true}`, f.workspace.ID))
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_environments","arguments":{"project":%q}}}`, f.project.ID)
	mcp := bearerCall(t, f.h, "POST", "mcp", body, mcpToken, 200).Body.Bytes()
	var response struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct{ Text string }
		}
	}
	if err := json.Unmarshal(mcp, &response); err != nil || response.Result.IsError ||
		len(response.Result.Content) != 1 || !strings.Contains(response.Result.Content[0].Text, env.ID) {
		t.Fatalf("MCP environments = %s, %v", mcp, err)
	}
	for _, item := range []struct{ name, want string }{
		{"environment_status", "deployments"},
		{"list_compose_outputs", "output"},
	} {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":{"project":%q,"environment":"Production","deployment":"aa"}}}`, item.name, f.project.ID)
		raw := bearerCall(t, f.h, "POST", "mcp", body, mcpToken, 200).Body.Bytes()
		if err := json.Unmarshal(raw, &response); err != nil || response.Result.IsError ||
			len(response.Result.Content) != 1 || !strings.Contains(response.Result.Content[0].Text, item.want) {
			t.Fatalf("%s = %s", item.name, raw)
		}
	}
}
