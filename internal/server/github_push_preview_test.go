package server

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/store"
)

func TestGitHubPushPreview(t *testing.T) {
	f := newRBACFixture(t)
	project, err := f.a.store.Get(f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	project.Branch, project.AutoDeploy, project.Previews = "main", true, true
	project.GitURL = "https://github.com/org/demo.git"
	project.WebhookFilters = &store.WebhookFilters{IncludePaths: []string{"src/**"}}
	save := func(record Record) {
		t.Helper()
		if err := f.a.store.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	save(project)
	endpoint := "projects/" + project.ID + "/source/push-preview"
	post := func(t *testing.T, body string, status int) *pushPreviewResponse {
		t.Helper()
		w := accountRequest(t, f.h, http.MethodPost, endpoint, body, f.alice, status)
		if status != 200 {
			return nil
		}
		res := decodeBody[pushPreviewResponse](t, w.Body.Bytes())
		return &res
	}

	t.Run("visibility and invalid input", func(t *testing.T) {
		accountRequest(t, f.h, http.MethodPost, endpoint, `{"branch":"main"}`, f.bob, 404)
		accountRequest(t, f.h, http.MethodGet, endpoint, "", f.alice, 405)
		post(t, `{"branch":"refs/heads/  "}`, 400)
		post(t, `{"branch":"main","draft":{"webhook_filters":{"include_paths":["src/["]}}}`, 400)
		post(t, `{"branch":`, 400)
	})

	t.Run("comparison without mutation", func(t *testing.T) {
		before, err := f.a.store.Get(project.ID)
		if err != nil {
			t.Fatal(err)
		}
		queue := make(chan string, 8)
		deploymentChannels(f.a)["project:"+project.ID] = queue
		res := post(t, `{"branch":" refs/heads/main ","changed_paths":[" "," docs/guide.md "],
			"commit_message":"Update guide","draft":{"webhook_filters":{"include_paths":["docs/**"]}}}`, 200)
		if res.Saved.Filter.Allowed || res.Saved.Production.Eligible || res.Saved.Production.Outcome != "skipped" ||
			res.Saved.Filter.ReasonCode != "path_filter" || !strings.Contains(res.Saved.Filter.Detail, "src/**") ||
			!res.Draft.Filter.Allowed || !res.Draft.Production.Eligible || res.Draft.Production.Outcome != "would_deploy" ||
			!res.Comparison.Changed || !res.Comparison.FilterChanged || !res.Comparison.ProductionChanged {
			t.Fatalf("unexpected comparison: %+v", res)
		}
		noChange := post(t, `{"branch":"main","changed_paths":[""," "]}`, 200)
		if noChange.Comparison.Changed || !strings.Contains(noChange.Saved.Filter.Detail, "no changed files") {
			t.Fatalf("expected unchanged result for empty paths: %+v", noChange)
		}
		after, err := f.a.store.Get(project.ID)
		if err != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("preview modified project (read error: %v)", err)
		}
		if len(queue) != 0 || len(f.a.store.List("releases", "")) != 0 || len(f.a.store.List("deployments", "")) != 0 {
			t.Fatal("preview queued or created a deployment")
		}
		_, status, _ := getProjectSourceStatus(t, f.h, project.ID, f.alice)
		if status.Latest != nil || status.Evidence != "none" {
			t.Fatal("preview recorded a push", status)
		}
	})

	t.Run("filters independent of production eligibility", func(t *testing.T) {
		res := post(t, `{"branch":"feature/ui","changed_paths":["src/view.tsx"],"draft":{"auto_deploy":false}}`, 200)
		if !res.Saved.Filter.Allowed || res.Saved.Production.ReasonCode != "branch_mismatch" ||
			res.Saved.Production.TrackedBranch != "main" || res.Saved.Production.Eligible ||
			len(res.Saved.OtherTargets) != 1 || res.Saved.OtherTargets[0].Kind != "preview" ||
			len(res.Draft.OtherTargets) != 0 || !res.Comparison.Changed || res.Comparison.FilterChanged || res.Comparison.ProductionChanged {
			t.Fatalf("unexpected feature-branch result: %+v", res)
		}
		res = post(t, `{"branch":"main","changed_paths":["src/view.tsx"],"draft":{"auto_deploy":false}}`, 200)
		if !res.Draft.Filter.Allowed || res.Draft.Production.Eligible || res.Draft.Production.ReasonCode != "auto_deploy_disabled" ||
			!res.Saved.Production.Eligible || res.Comparison.FilterChanged || !res.Comparison.ProductionChanged {
			t.Fatalf("unexpected auto-deploy-off result: %+v", res)
		}
		res = post(t, `{"branch":"main","changed_paths":["src/view.tsx"],"commit_message":"Update [SKIP CI]",
			"draft":{"webhook_filters":{"include_paths":["src/**"],"skip_markers":[]}}}`, 200)
		if res.Saved.Filter.ReasonCode != "skip_marker" || !res.Draft.Production.Eligible {
			t.Fatalf("expected explicit empty markers to clear the default: %+v", res)
		}
		if len(f.a.previews(project.ID)) != 0 {
			t.Fatal("preview simulation created a preview target")
		}
	})

	t.Run("persistent targets take precedence over branch previews", func(t *testing.T) {
		ref := "feature/ui"
		err := f.a.store.Tx(func(tx *store.Tx) error {
			return tx.CreateEnvironment(store.Environment{
				ID: randomID(), ProjectID: project.ID, WorkspaceID: f.workspace.ID, Name: "Staging",
				Kind: "persistent", SourceRef: &ref, RefKind: "branch", AutoDeploy: true, State: "enabled",
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		res := post(t, `{"branch":"feature/ui","changed_paths":["src/view.tsx"],"draft":{"auto_deploy":false}}`, 200)
		want := pushPreviewTarget{"environment", "Staging", true, "Would deploy"}
		if len(res.Saved.OtherTargets) != 1 || res.Saved.OtherTargets[0] != want ||
			len(res.Draft.OtherTargets) != 1 || res.Draft.OtherTargets[0] != want || res.Comparison.Changed {
			t.Fatalf("expected environment auto-deploy independent of project toggle: %+v", res)
		}
		res = post(t, `{"branch":"feature/ui","changed_paths":["docs/view.md"]}`, 200)
		if len(res.Saved.OtherTargets) != 0 {
			t.Fatalf("expected no fallback to a preview when environment filters reject: %+v", res)
		}
	})

	t.Run("active declarative filters", func(t *testing.T) {
		withActive := project
		withActive.Active = randomID()
		revision := randomID()
		save(Record{ID: withActive.Active, Kind: "releases", ContainerReleases: []string{revision}})
		deployment := Record{ID: revision, Kind: "deployments", Pipeline: &pipeline.Pipeline{Deploy: pipeline.Deploy{
			WatchPatterns: []string{"site/**"}, WatchSource: "startship.yaml",
		}}}
		save(deployment)
		save(withActive)
		defer save(project)
		res := post(t, `{"branch":"main","changed_paths":["src/view.tsx"],"draft":{"webhook_filters":{}}}`, 200)
		if res.Saved.Filter.ReasonCode != "watch_patterns" || res.Draft.Filter.ReasonCode != "watch_patterns" || res.Comparison.Changed {
			t.Fatalf("expected active watch rules to apply regardless of dashboard includes: %+v", res)
		}
		deployment.Pipeline.Deploy.WatchSource = "external"
		save(deployment)
		res = post(t, `{"branch":"main","changed_paths":["src/view.tsx"],"draft":{"webhook_filters":{"include_paths":[]}}}`, 200)
		if !res.Saved.Production.Eligible || res.Draft.Filter.ReasonCode != "watch_patterns" || !res.Comparison.ProductionChanged {
			t.Fatalf("clearing includes should restore external watch rules: %+v", res)
		}
	})

	t.Run("source cannot deploy", func(t *testing.T) {
		noSource := project
		noSource.GitURL = ""
		save(noSource)
		defer save(project)
		res := post(t, `{"branch":"main","changed_paths":["src/view.tsx"]}`, 200)
		if !res.Saved.Filter.Allowed || res.Saved.Production.Eligible || res.Saved.Production.ReasonCode != "source_unconfigured" {
			t.Fatalf("expected no eligible deployment without Git source: %+v", res)
		}
		noSource.SourceArchive = "source.zip"
		save(noSource)
		res = post(t, `{"branch":"main","changed_paths":["src/view.tsx"]}`, 200)
		if !res.Saved.Filter.Allowed || res.Saved.Production.Eligible || res.Saved.Production.ReasonCode != "zip_source" {
			t.Fatalf("expected ZIP source to skip deployment: %+v", res)
		}
	})

	t.Run("tag and disabled production", func(t *testing.T) {
		setProduction := func(ref, kind, state string) {
			t.Helper()
			err := f.a.store.Tx(func(tx *store.Tx) error {
				env, err := tx.ProductionEnvironment(project.ID)
				if err != nil {
					return err
				}
				env.SourceRef, env.RefKind, env.State = &ref, kind, state
				return tx.UpdateEnvironment(env)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		setProduction("v1.0", "tag", "enabled")
		res := post(t, `{"branch":"v1.0","changed_paths":["src/view.tsx"]}`, 200)
		if !res.Saved.Filter.Allowed || res.Saved.Production.Eligible || res.Saved.Production.ReasonCode != "production_pinned_tag" ||
			res.Saved.Production.RefKind != "tag" || res.Saved.Production.TrackedBranch != "v1.0" {
			t.Fatalf("unexpected tag-pinned result: %+v", res)
		}
		setProduction("main", "branch", "disabled")
		res = post(t, `{"branch":"main","changed_paths":["src/view.tsx"]}`, 200)
		if !res.Saved.Filter.Allowed || res.Saved.Production.Eligible || res.Saved.Production.ReasonCode != "production_disabled" ||
			res.Saved.Production.State != "disabled" {
			t.Fatalf("unexpected disabled-production result: %+v", res)
		}
	})
}
