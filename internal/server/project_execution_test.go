package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

func seedProduction(t *testing.T, a *Server, projectID string) {
	t.Helper()
	err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.Get(projectID)
		if err != nil {
			return err
		}
		return store.CreateProductionEnvironment(tx, p)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seedPreview(t *testing.T, a *Server, previewID string) {
	t.Helper()
	err := a.store.Tx(func(tx *store.Tx) error {
		preview, err := tx.Get(previewID)
		if err != nil {
			return err
		}
		project, err := tx.Get(preview.ProjectID)
		if err != nil {
			return err
		}
		expires := time.Now().Add(time.Hour).Unix()
		return tx.CreateEnvironment(store.Environment{
			ID: preview.ID, ProjectID: project.ID, WorkspaceID: project.Parent, Name: "preview/" + previewSlug(preview.Branch),
			Kind: "preview", RefKind: "branch", SourceRef: &preview.Branch, State: "enabled", ExpiresAt: &expires,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seedProjectOutput(t *testing.T, a *Server, project, preview, release, revision, imageID string, activate bool) {
	t.Helper()
	err := a.store.Tx(func(tx *store.Tx) error {
		j, err := tx.Get(release)
		if err != nil {
			return err
		}
		j.ProjectID, j.PreviewID = project, preview
		if err := tx.Save(j); err != nil {
			return err
		}
		env, err := projectEnvironment(tx, j)
		if err != nil {
			return err
		}
		if _, err := tx.InsertDeployment(store.Deployment{ID: j.ID, ProjectID: project, EnvironmentID: env.ID, TargetConfigVersion: env.Version}); err != nil {
			return err
		}
		d, err := tx.Get(revision)
		if err != nil {
			return err
		}
		d.ReleaseID, d.PreviewID, d.ProjectID = release, preview, project
		if err := tx.Save(d); err != nil {
			return err
		}
		output := store.ArtifactOutput{LogicalKey: logicalOutputKey(d.RootDir), RootDir: d.RootDir, Port: d.Port, BuildType: d.BuildType, Kind: "container", ImageID: imageID}
		if d.StaticDir != "" {
			output.Kind = "static"
			output.StaticDigest = "sha256:fixture"
		}
		if err := tx.InsertArtifact(store.BuildArtifact{ID: j.ID, ProjectID: project, Strategy: "standard",
			Manifest: store.ArtifactManifest{Version: 1, Outputs: []store.ArtifactOutput{output}}}); err != nil {
			return err
		}
		if err := tx.LinkArtifact(j.ID, j.ID); err != nil {
			return err
		}
		if err := writeOutput(tx, d, "ready", &output); err != nil {
			return err
		}
		if err := tx.SetDeploymentState(j.ID, []string{"queued"}, "activating", ""); err != nil {
			return err
		}
		if activate {
			return tx.Activate(env.ID, j.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProjectIntentRestore(t *testing.T) {
	a := testServer(t)
	p := Record{ID: "p", Kind: "projects", GitURL: "file:///unused", GitToken: "private-token", Env: map[string]string{"SECRET": "secret-value"}}
	if err := a.store.Save(p); err != nil {
		t.Fatal(err)
	}
	seedProduction(t, a, p.ID)
	queue := make(chan string, 1)
	deploymentChannels(a)["project:"+p.ID] = queue
	job, err := a.enqueueProjectWith(t.Context(), p, Record{}, projectDispatch{trigger: "webhook", delivery: "delivery"})
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := a.store.DB.QueryRow("SELECT snapshot FROM environment_deployments WHERE id=?", <-queue).Scan(&raw); err != nil ||
		!strings.Contains(raw, "SECRET") || strings.Contains(raw, "secret-value") || strings.Contains(raw, "private-token") {
		t.Fatalf("queued snapshot: %s, %v", raw, err)
	}
	intent, err := a.startProjectIntent(job)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.observeOutput(Record{ID: "output", ReleaseID: job.ID}, "starting", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.startProjectIntent(job); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate worker: %v", err)
	}
	if err := a.restoreProjectIntents(); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Tx(func(tx *store.Tx) error {
		d, err := tx.GetDeployment(intent.EnvironmentID, job.ID)
		if err != nil || d.State != "failed" || d.ErrorCode == nil || *d.ErrorCode != "interrupted" {
			t.Fatalf("intent: %+v, %v", d, err)
		}
		var count int
		if err := tx.QueryRow("SELECT COUNT(*) FROM execution_locks").Scan(&count); err != nil || count != 0 {
			t.Fatalf("locks: %d, %v", count, err)
		}
		out, err := tx.DeploymentOutputs(job.ID)
		if err != nil || len(out) != 1 || out[0].Health != "failed" {
			t.Fatalf("outputs: %+v, %v", out, err)
		}
		r, err := tx.Get(job.ID)
		if err != nil || r.Status != "failed" {
			t.Fatalf("compatibility release: %+v, %v", r, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectRoutesRequireActiveReadyOutput(t *testing.T) {
	a := testServer(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("observed"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Record{
		{ID: "ws", Kind: "workspaces"},
		{ID: "p", Kind: "projects", Parent: "ws", WorkspaceID: "ws", Active: "release"},
		{ID: "app", Kind: "apps", ProjectID: "p", Active: "output"},
		{ID: "release", Kind: "releases", ProjectID: "p", Status: "running"},
		{ID: "output", Kind: "deployments", AppID: "app", ReleaseID: "release", StaticDir: dir, Status: "running"},
	} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	seedProduction(t, a, "p")
	seedCoverage(t, a, "ws", "project.local", false)
	seedClaimedRoute(t, a, Record{ID: "route", Kind: "routes", ProjectID: "p", AppID: "app", Host: "project.local", PathPrefix: "/"})
	served := func(want bool) {
		t.Helper()
		a.refresh()
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://project.local/", nil))
		if got := w.Body.String() == "observed"; got != want {
			t.Fatalf("route served=%v, want %v: %d %s", got, want, w.Code, w.Body)
		}
	}
	served(false)
	seedProjectOutput(t, a, "p", "", "release", "output", "", true)
	served(true)
	if err := a.updateProjectRuntime("output", "", "missing"); err != nil {
		t.Fatal(err)
	}
	served(false)
}

func TestStaleProjectActivationKeepsCurrentRelease(t *testing.T) {
	a := testServer(t)
	for _, r := range []Record{
		{ID: "project", Kind: "projects", Active: "new"},
		{ID: "app", Kind: "apps", ProjectID: "project", Active: "new-output"},
		{ID: "old", Kind: "releases", ProjectID: "project", Status: "starting"},
		{ID: "new", Kind: "releases", ProjectID: "project", Status: "running"},
		{ID: "old-output", Kind: "deployments", AppID: "app", Status: "ready", StaticDir: "/old"},
		{ID: "new-output", Kind: "deployments", AppID: "app", Status: "running", StaticDir: "/new"},
	} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	seedProduction(t, a, "project")
	seedProjectOutput(t, a, "project", "", "old", "old-output", "", false)
	if err := a.store.Tx(func(tx *store.Tx) error { return tx.SetDeploymentState("old", []string{"activating"}, "starting", "") }); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Tx(func(tx *store.Tx) error { return tx.SetDeploymentState("old", []string{"starting"}, "queued", "") }); err != nil {
		t.Fatal(err)
	}
	seedProjectOutput(t, a, "project", "", "new", "new-output", "", true)
	if err := a.store.Tx(func(tx *store.Tx) error {
		return deployment.TransitionIntent(tx, "old", []string{"queued"}, "activating", "")
	}); err != nil {
		t.Fatal(err)
	}
	app, _ := a.store.Get("app")
	if err := a.activateProject("project", "old", []Record{app}, []string{"old-output"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale activation: %v", err)
	}
	project, _ := a.store.Get("project")
	app, _ = a.store.Get("app")
	if project.Active != "new" || app.Active != "new-output" {
		t.Fatalf("stale activation changed active records: %s, %s", project.Active, app.Active)
	}
}

func TestProjectAPICreatesAndDeletesProduction(t *testing.T) {
	f := newRBACFixture(t)
	response := accountRequest(t, f.h, "POST", "projects", `{"name":"New Project","workspace_id":"`+f.workspace.ID+`","auto_deploy":true}`, f.root, 200)
	p := decodeBody[Record](t, response.Body.Bytes())
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		e, err := tx.ProductionEnvironment(p.ID)
		if err != nil || !e.AutoDeploy || e.Name != "Production" || e.WorkspaceID != f.workspace.ID || e.RefKind != "default" || e.State != "enabled" {
			t.Fatalf("Production: %+v, %v", e, err)
		}
		var strategy string
		if err := tx.QueryRow("SELECT kind FROM project_deploy_strategies WHERE project_id=?", p.ID).Scan(&strategy); err != nil || strategy != "standard" {
			t.Fatalf("strategy: %q, %v", strategy, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, f.h, "DELETE", "projects/"+p.ID, "", f.root, 200)
	var count int
	if err := f.a.store.DB.QueryRow("SELECT COUNT(*) FROM environments WHERE project_id=?", p.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("project targets after DELETE: %d %v", count, err)
	}
}

func TestProjectAPIDeletesRoutedProject(t *testing.T) {
	f := newRBACFixture(t)
	project := f.project
	base := "workspaces/" + f.workspace.ID + "/domains"
	domain := decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", base, `{"name":"delete.example"}`, f.alice, 201).Body.Bytes())
	accountRequest(t, f.h, "POST", base+"/"+domain.ID+"/grants",
		`{"coverage":"apex","pattern_kind":"host","pattern":"delete.example","project_id":"`+project.ID+`"}`, f.alice, 201)
	for _, record := range []Record{
		{ID: "owned-container", Kind: "apps", Owner: f.aliceID, Parent: project.ID, ProjectID: project.ID},
		{ID: "release-to-retire", Kind: "releases", Owner: f.aliceID, Parent: project.ID, ProjectID: project.ID, Status: "running"},
		{ID: "output-to-retire", Kind: "deployments", Owner: f.aliceID, Parent: "owned-container", AppID: "owned-container", Status: "running"},
	} {
		if err := f.a.store.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	route := decodeBody[Record](t, accountRequest(t, f.h, "POST", "routes",
		`{"project_id":"`+project.ID+`","container_id":"owned-container","host":"delete.example","path_prefix":"/"}`, f.alice, 200).Body.Bytes())
	f.assign(t, f.root, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)
	accountRequest(t, f.h, "DELETE", "projects/"+project.ID, "", f.bob, 403)
	accountRequest(t, f.h, "DELETE", "projects/"+project.ID, "", f.alice, 200)
	for _, id := range []string{project.ID, route.ID, "owned-container", "release-to-retire", "output-to-retire"} {
		if _, err := f.a.store.Get(id); err == nil {
			t.Errorf("record %s remained after project deletion", id)
		}
	}
	var claims, grants int
	if err := f.a.store.DB.QueryRow(`SELECT (SELECT count(*) FROM host_claims WHERE host=?),
		(SELECT count(*) FROM domain_grants WHERE project_id=?)`, domain.Name, project.ID).Scan(&claims, &grants); err != nil || claims != 0 || grants != 0 {
		t.Fatalf("after deletion: %d host claims, %d grants, err=%v", claims, grants, err)
	}
	accountRequest(t, f.h, "GET", base+"/"+domain.ID+"/grants", "", f.alice, 200)
}
