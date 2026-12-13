package server

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGitOpsReconcilesWorkspaceFromGit(t *testing.T) {
	f := newRBACFixture(t)
	endpoint := "workspaces/" + f.workspace.ID + "/gitops"
	defaults := decodeBody[gitOpsView](t, accountRequest(t, f.h, "GET", endpoint, "", f.alice, 200).Body.Bytes())
	if defaults.Config.Enabled || defaults.Config.Mode != "detect" || defaults.Config.Path != "startship.yaml" || defaults.Config.IntervalSeconds != 300 {
		t.Fatalf("unexpected default configuration: %+v", defaults.Config)
	}
	accountRequest(t, f.h, "GET", endpoint, "", f.bob, 404)
	accountRequest(t, f.h, "POST", endpoint+"/sync", "", f.alice, 409)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=GitOps fixture", "-c", "user.email=gitops@example.test"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "--initial-branch=main")
	file := filepath.Join(repo, "startship.yaml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "startship.yaml")
		git("commit", "-m", "Change desired configuration")
	}
	write("apiVersion: startship.io/v1alpha1\nkind: StackBlueprint\nprojects:\n  - key: reconciled\n    name: reconciled\n    port: 8080\n")
	cfg := gitOpsConfig{RepositoryURL: (&url.URL{Scheme: "file", Path: repo}).String(), Enabled: true}
	set := func(status int) {
		t.Helper()
		body, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		accountRequest(t, f.h, "PUT", endpoint, string(body), f.alice, status)
	}
	set(400)
	accountRequest(t, f.h, "PUT", "system/policies", `{"git_source":{"allow_local":true}}`, f.root, 200)
	set(200)
	get := func() gitOpsStatus {
		t.Helper()
		return decodeBody[gitOpsView](t, accountRequest(t, f.h, "GET", endpoint, "", f.alice, 200).Body.Bytes()).Status
	}
	tick := func() {
		t.Helper()
		var workers sync.WaitGroup
		f.a.dispatchGitOps(context.Background(), &workers, time.Now())
		workers.Wait()
	}
	schedule := func() { accountRequest(t, f.h, "POST", endpoint+"/sync", "", f.alice, 202) }
	tick()
	detected := get()
	if detected.Result != "drift" || detected.Drift.Create == 0 || detected.LastCommit == "" || detected.LastSuccess == "" ||
		slices.Contains(f.projects(t, f.alice), "reconciled") {
		t.Fatalf("detect should report drift without creating a project: %+v", detected)
	}
	cfg.Mode = "apply"
	set(200)
	tick()
	if got := get(); got.Result != "applied" || got.LastCommit != detected.LastCommit {
		t.Fatalf("apply did not reconcile the existing commit: %+v", got)
	}
	var project Record
	for _, candidate := range f.a.store.List("projects", f.workspace.Owner) {
		if candidate.Name == "reconciled" {
			project = candidate
		}
	}
	if project.Port != 8080 || !slices.Contains(f.projects(t, f.alice), "web") {
		t.Fatalf("requested project not applied or omitted project pruned: %+v", project)
	}
	schedule()
	tick()
	if got := get(); got.Result != "in_sync" {
		t.Fatalf("identical desired/live state not in sync: %+v", got)
	}
	if err := f.a.store.Update(project.ID, func(r *Record) { r.Port = 8081 }); err != nil {
		t.Fatal(err)
	}
	schedule()
	tick()
	repaired, err := f.a.store.Get(project.ID)
	if got := get(); err != nil || repaired.Port != 8080 || got.Result != "applied" || got.LastCommit != detected.LastCommit {
		t.Fatalf("changed live state was not repaired at the same commit: %+v, port=%d, err=%v", got, repaired.Port, err)
	}
	var audits int
	if err := f.a.store.DB.QueryRow("SELECT count(*) FROM audit_log WHERE workspace_id=? AND action='gitops.apply' AND source='system'", f.workspace.ID).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("expected only two GitOps writes in the audit log: %d, %v", audits, err)
	}
	write("this-is-not-a-blueprint: do-not-leak\n")
	schedule()
	tick()
	if got := get(); got.Result != "error" || got.LastCommit == detected.LastCommit || got.LastSuccess == "" || strings.Contains(got.Error, "do-not-leak") {
		t.Fatalf("unexpected invalid manifest status: %+v", got)
	}
	state, err := f.a.gitOpsState(f.workspace.ID)
	if err != nil || state.NextRun < time.Now().Add(9*time.Minute).Unix() {
		t.Fatalf("invalid manifest did not back off: %+v, %v", state, err)
	}
	accountRequest(t, f.h, "PATCH", endpoint, `{"enabled":false}`, f.alice, 200)
	accountRequest(t, f.h, "POST", endpoint+"/sync", "", f.alice, 409)
}

func TestGitOpsRejectsUnsafeManifestPaths(t *testing.T) {
	for _, p := range []string{"", ".", "../startship.yaml", "/startship.yaml", "a/../startship.yaml", "a\\startship.yaml", ":startship.yaml"} {
		if validGitOpsPath(p) {
			t.Errorf("accepted unsafe manifest path %q", p)
		}
	}
	if !validGitOpsPath("infra/startship.yaml") {
		t.Fatal("rejected a nested manifest path")
	}
}
