package server

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestEnvironmentRollbackPreview(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	get := func(path string, cookie *http.Cookie, code int) []byte {
		return accountRequest(t, f.h, "GET", path, "", cookie, code).Body.Bytes()
	}

	envs := decodeBody[[]environmentRead](t, get(base, f.alice, 200))
	if len(envs) != 1 || !envs[0].Production {
		t.Fatalf("unexpected environments: %+v", envs)
	}
	prod := envs[0]
	staging := decodeBody[environmentRead](t, accountRequest(t, f.h, "POST", base, `{"name":"Staging"}`, f.alice, 200).Body.Bytes())

	// Attach a persistent project volume, a connected database service, and a route to Production.
	vol := Volume{ID: "vol-uploads", WorkspaceID: f.workspace.ID, Name: "uploads", ProjectID: f.project.ID, MountPath: "/data/uploads", SizeBytes: 4096}
	if err := f.a.saveVolume(vol); err != nil {
		t.Fatal(err)
	}
	svc := Service{
		ID:          "svc-pg",
		WorkspaceID: f.workspace.ID,
		Name:        "primary-db",
		Engine:      "postgresql",
		Version:     "17",
		Config:      map[string]string{"POSTGRES_PASSWORD": "super-secret-db-password"},
		Status:      "running",
	}
	if err := f.a.saveService(svc); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveConnection(Connection{
		ID:          "conn-db",
		WorkspaceID: f.workspace.ID,
		From:        Endpoint{Kind: "project", ID: f.project.ID},
		To:          Endpoint{Kind: "service", ID: svc.ID},
		Alias:       "db",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.store.Save(Record{
		ID:        "route-prod",
		Kind:      "routes",
		Owner:     f.project.Owner,
		Parent:    f.project.ID,
		ProjectID: f.project.ID,
		Host:      "app.example.test",
	}); err != nil {
		t.Fatal(err)
	}

	// Seed v1 (superseded, rollback target), v2 (actual live), and v3 (latest failed, distinct from live).
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		if err := tx.Save(Record{
			ID:                 "rel-v1",
			Kind:               "releases",
			Owner:              f.project.Owner,
			Parent:             f.project.ID,
			ProjectID:          f.project.ID,
			Status:             "superseded",
			Commit:             "1111111aaaaaaaa",
			Branch:             "main",
			Env:                map[string]string{"APP_MODE": "v1-secret-val", "OLD_ONLY": "legacy-val"},
			EnvironmentSecrets: map[string]string{"API_TOKEN": "sec-ver-1"},
			EnvironmentLimits:  store.EnvironmentLimits{MemoryMB: 512, CPUs: 1},
		}); err != nil {
			return err
		}
		if err := tx.Save(Record{
			ID:                 "rel-v2",
			Kind:               "releases",
			Owner:              f.project.Owner,
			Parent:             f.project.ID,
			ProjectID:          f.project.ID,
			Status:             "running",
			Commit:             "2222222bbbbbbbb",
			Branch:             "main",
			Env:                map[string]string{"APP_MODE": "v2-secret-val", "NEW_ONLY": "fresh-val"},
			EnvironmentSecrets: map[string]string{"API_TOKEN": "sec-ver-2"},
			EnvironmentLimits:  store.EnvironmentLimits{MemoryMB: 1024, CPUs: 2},
		}); err != nil {
			return err
		}
		if err := tx.Save(Record{
			ID:        "rel-v3-failed",
			Kind:      "releases",
			Owner:     f.project.Owner,
			Parent:    f.project.ID,
			ProjectID: f.project.ID,
			Status:    "failed",
			Commit:    "3333333cccccccc",
			Branch:    "main",
		}); err != nil {
			return err
		}

		for _, dep := range []store.Deployment{
			{
				ID: "rel-v1", EnvironmentID: prod.ID, ProjectID: f.project.ID, CreatedAt: 100,
				Snapshot: store.DeploymentSnapshot{
					SourceRevision: "1111111aaaaaaaa", SourceRef: "main", Strategy: "standard", BuildType: "dockerfile", Port: 3000,
					EnvHashes:   map[string]string{"APP_MODE": "hash-v1-secret", "OLD_ONLY": "hash-old-secret"},
					TestCommand: "secret-test-cmd",
					Limits:      store.EnvironmentLimits{MemoryMB: 512, CPUs: 1},
				},
			},
			{
				ID: "rel-v2", EnvironmentID: prod.ID, ProjectID: f.project.ID, CreatedAt: 200,
				Snapshot: store.DeploymentSnapshot{
					SourceRevision: "2222222bbbbbbbb", SourceRef: "main", Strategy: "standard", BuildType: "dockerfile", Port: 3000,
					EnvHashes:   map[string]string{"APP_MODE": "hash-v2-secret", "NEW_ONLY": "hash-new-secret"},
					TestCommand: "secret-test-cmd",
					Limits:      store.EnvironmentLimits{MemoryMB: 1024, CPUs: 2},
				},
			},
			{
				ID: "rel-v3-failed", EnvironmentID: prod.ID, ProjectID: f.project.ID, CreatedAt: 300,
				Snapshot: store.DeploymentSnapshot{
					SourceRevision: "3333333cccccccc", SourceRef: "main", Strategy: "standard", BuildType: "dockerfile", Port: 3000,
				},
			},
		} {
			if _, err := tx.InsertDeployment(dep); err != nil {
				return err
			}
		}

		for _, art := range []struct{ id, dep, rev string }{
			{"art-v1", "rel-v1", "1111111aaaaaaaa"},
			{"art-v2", "rel-v2", "2222222bbbbbbbb"},
		} {
			if err := tx.InsertArtifact(store.BuildArtifact{
				ID: art.id, ProjectID: f.project.ID, Strategy: "standard", SourceRevision: art.rev,
				Manifest: store.ArtifactManifest{Version: 1, Outputs: []store.ArtifactOutput{
					{LogicalKey: ".", Kind: "container", ImageID: "sha256:" + art.id, BuildType: "dockerfile", Port: 3000},
				}},
			}); err != nil {
				return err
			}
			if err := tx.LinkArtifact(art.dep, art.id); err != nil {
				return err
			}
			if err := tx.UpsertOutput(store.DeploymentOutput{
				ID: "out-" + art.dep, DeploymentID: art.dep, LogicalKey: ".", Kind: "container", Health: "ready",
			}); err != nil {
				return err
			}
		}

		if err := tx.SetDeploymentState("rel-v1", []string{"queued"}, "activating", ""); err != nil {
			return err
		}
		if err := tx.Activate(prod.ID, "rel-v1"); err != nil {
			return err
		}
		if err := tx.SetDeploymentState("rel-v2", []string{"queued"}, "activating", ""); err != nil {
			return err
		}
		if err := tx.Activate(prod.ID, "rel-v2"); err != nil {
			return err
		}
		if err := tx.SetDeploymentState("rel-v3-failed", []string{"queued"}, "failed", "build_failed"); err != nil {
			return err
		}
		return tx.ReplaceHookSpecs(prod.ID, []store.HookSpec{
			{ID: "h1", Phase: "pre_deploy", Ordinal: 1, Name: "verify-schema", Argv: []string{"/bin/check"}, TimeoutSeconds: 30, RollbackCheck: true},
			{ID: "h2", Phase: "release", Ordinal: 1, Name: "run-migrations", Argv: []string{"/bin/migrate"}, TimeoutSeconds: 60, RollbackCheck: false},
		})
	}); err != nil {
		t.Fatal(err)
	}

	// Count deployments before preview to assert zero mutations.
	var beforeDeps int
	if err := f.a.store.DB.QueryRow("SELECT COUNT(*) FROM environment_deployments WHERE environment_id=?", prod.ID).Scan(&beforeDeps); err != nil {
		t.Fatal(err)
	}

	previewPath := fmt.Sprintf("%s/%s/deployments/rel-v1/rollback-preview", base, prod.ID)
	raw := get(previewPath, f.alice, 200)
	got := decodeBody[rollbackPreviewResponse](t, raw)

	// Verify live is v2 (NOT latest failed v3), target is v1, and latest_failed is v3.
	if got.Environment.ID != prod.ID || got.Environment.Name != "Production" || !got.Environment.Production {
		t.Fatalf("unexpected environment: %+v", got.Environment)
	}
	if got.Live == nil || got.Live.ID != "rel-v2" || got.Live.SourceRevision != "2222222bbbbbbbb" {
		t.Fatalf("expected live to be rel-v2, got %+v", got.Live)
	}
	if got.Target.ID != "rel-v1" || got.Target.SourceRevision != "1111111aaaaaaaa" || got.Target.OutputCount != 1 {
		t.Fatalf("unexpected target: %+v", got.Target)
	}
	if got.LatestFailed == nil || got.LatestFailed.ID != "rel-v3-failed" || got.LatestFailed.State != "failed" {
		t.Fatalf("expected latest_failed to be rel-v3-failed, got %+v", got.LatestFailed)
	}
	if !got.CanRollback || got.SameAsLive || len(got.Blockers) != 0 {
		t.Fatalf("unexpected rollback eligibility: can=%v same=%v blockers=%v", got.CanRollback, got.SameAsLive, got.Blockers)
	}

	// Verify config/secret diff names and limits change, with zero secrets leaked.
	if !got.Changes.ConfigAuthorized || !got.Changes.LimitsChanged {
		t.Fatalf("unexpected changes flags: %+v", got.Changes)
	}
	if got.Changes.EnvDiff == nil ||
		!slices.Equal(got.Changes.EnvDiff.Added, []string{"OLD_ONLY"}) ||
		!slices.Equal(got.Changes.EnvDiff.Removed, []string{"NEW_ONLY"}) ||
		!slices.Equal(got.Changes.EnvDiff.Changed, []string{"APP_MODE"}) {
		t.Fatalf("unexpected env diff: %+v", got.Changes.EnvDiff)
	}
	if got.Changes.SecretDiff == nil || !slices.Equal(got.Changes.SecretDiff.Changed, []string{"API_TOKEN"}) {
		t.Fatalf("unexpected secret diff: %+v", got.Changes.SecretDiff)
	}

	// Verify what stays current (volumes, connected service, routes, rollback-check hooks).
	if len(got.StaysCurrent.Volumes) != 1 || got.StaysCurrent.Volumes[0].Name != "uploads" || got.StaysCurrent.Volumes[0].MountPath != "/data/uploads" {
		t.Fatalf("unexpected volumes: %+v", got.StaysCurrent.Volumes)
	}
	if len(got.StaysCurrent.Services) != 1 || got.StaysCurrent.Services[0].Name != "primary-db" || got.StaysCurrent.Services[0].Alias != "db" {
		t.Fatalf("unexpected services: %+v", got.StaysCurrent.Services)
	}
	if got.StaysCurrent.RouteCount != 1 {
		t.Fatalf("expected route_count=1, got %d", got.StaysCurrent.RouteCount)
	}
	if !got.StaysCurrent.HooksAuthorized || len(got.StaysCurrent.RollbackHooks) != 1 ||
		got.StaysCurrent.RollbackHooks[0].Name != "verify-schema" || got.StaysCurrent.SkippedHookCount != 1 {
		t.Fatalf("unexpected hooks: %+v", got.StaysCurrent)
	}

	// Ensure NO secrets, hashes, passwords, or test commands appear in the response.
	bodyStr := string(raw)
	for _, secret := range []string{
		"super-secret-db-password",
		"v1-secret-val",
		"v2-secret-val",
		"hash-v1-secret",
		"hash-v2-secret",
		"sec-ver-1",
		"sec-ver-2",
		"secret-test-cmd",
		"/bin/check",
		"/bin/migrate",
	} {
		if strings.Contains(bodyStr, secret) {
			t.Fatalf("rollback preview leaked sensitive value %q: %s", secret, bodyStr)
		}
	}

	// Confirm zero mutations after preview.
	var afterDeps int
	if err := f.a.store.DB.QueryRow("SELECT COUNT(*) FROM environment_deployments WHERE environment_id=?", prod.ID).Scan(&afterDeps); err != nil {
		t.Fatal(err)
	}
	if afterDeps != beforeDeps {
		t.Fatalf("preview mutated deployments: before=%d after=%d", beforeDeps, afterDeps)
	}

	// Cross-environment isolation: asking Staging for Production's deployment returns 404.
	get(fmt.Sprintf("%s/%s/deployments/rel-v1/rollback-preview", base, staging.ID), f.alice, 404)

	// Non-GET method is rejected.
	accountRequest(t, f.h, "POST", previewPath, `{}`, f.alice, 405)

	// Server safeguard on actual rollback still requires confirm_compatibility: true.
	rollbackPath := fmt.Sprintf("%s/%s/deployments/rel-v1/rollback", base, prod.ID)
	accountRequest(t, f.h, "POST", rollbackPath, `{}`, f.alice, 400)

	// Role with project.view only (no deploy) gets 403.
	viewerRole := decodeBody[Role](t, accountRequest(t, f.h, "POST", "roles",
		`{"name":"Release Viewer","permissions":["project.view"]}`, f.root, 200).Body.Bytes())
	f.assign(t, f.root, f.bobID, viewerRole.ID, scopeProject, f.project.ID, 201)
	get(previewPath, f.bob, 403)

	// Role with project.view + deploy ONLY (no project.environment, no deployment_hooks.manage):
	// gets 200, sees live/target releases and blockers, but NO env var names, secret names, or hook names.
	deployerRole := decodeBody[Role](t, accountRequest(t, f.h, "POST", "roles",
		`{"name":"Deployer Only","permissions":["project.view","deploy"]}`, f.root, 200).Body.Bytes())
	f.assign(t, f.root, f.bobID, deployerRole.ID, scopeProject, f.project.ID, 201)
	limitedRaw := get(previewPath, f.bob, 200)
	limited := decodeBody[rollbackPreviewResponse](t, limitedRaw)
	if limited.Changes.ConfigAuthorized || limited.Changes.EnvDiff != nil || limited.Changes.SecretDiff != nil {
		t.Fatalf("deployer without project.environment saw config diff: %+v", limited.Changes)
	}
	if limited.StaysCurrent.HooksAuthorized || len(limited.StaysCurrent.RollbackHooks) != 0 {
		t.Fatalf("deployer without deployment_hooks.manage saw hooks: %+v", limited.StaysCurrent)
	}
	for _, hidden := range []string{"APP_MODE", "OLD_ONLY", "NEW_ONLY", "API_TOKEN", "verify-schema", "run-migrations"} {
		if strings.Contains(string(limitedRaw), hidden) {
			t.Fatalf("unauthorized preview leaked %q: %s", hidden, limitedRaw)
		}
	}

	// Missing artifact blocker: previewing the failed deployment reports can_rollback=false.
	failedPreview := decodeBody[rollbackPreviewResponse](t, get(
		fmt.Sprintf("%s/%s/deployments/rel-v3-failed/rollback-preview", base, prod.ID), f.alice, 200))
	if failedPreview.CanRollback || len(failedPreview.Blockers) == 0 {
		t.Fatalf("expected failed deployment to be blocked from rollback: %+v", failedPreview)
	}
}

func TestEnvironmentRollbackPreviewStagingAndBlockers(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	get := func(path string, cookie *http.Cookie, code int) []byte {
		return accountRequest(t, f.h, "GET", path, "", cookie, code).Body.Bytes()
	}

	// Attach a Production project volume so we can verify Staging does NOT list it.
	if err := f.a.saveVolume(Volume{
		ID: "vol-prod-only", WorkspaceID: f.workspace.ID, Name: "prod-data", ProjectID: f.project.ID, MountPath: "/var/data",
	}); err != nil {
		t.Fatal(err)
	}

	staging := decodeBody[environmentRead](t, accountRequest(t, f.h, "POST", base, `{"name":"Staging"}`, f.alice, 200).Body.Bytes())

	if err := f.a.store.Tx(func(tx *store.Tx) error {
		if _, err := tx.InsertDeployment(store.Deployment{
			ID: "stg-v1", EnvironmentID: staging.ID, ProjectID: f.project.ID, CreatedAt: 100,
			Snapshot: store.DeploymentSnapshot{SourceRevision: "aaaa111", SourceRef: "staging", Strategy: "standard"},
		}); err != nil {
			return err
		}
		if err := tx.InsertArtifact(store.BuildArtifact{
			ID: "art-stg-1", ProjectID: f.project.ID, Strategy: "standard", SourceRevision: "aaaa111",
			Manifest: store.ArtifactManifest{Version: 1, Outputs: []store.ArtifactOutput{
				{LogicalKey: ".", Kind: "container", ImageID: "sha256:stg1"},
			}},
		}); err != nil {
			return err
		}
		if err := tx.LinkArtifact("stg-v1", "art-stg-1"); err != nil {
			return err
		}
		if err := tx.UpsertOutput(store.DeploymentOutput{
			ID: "out-stg-1", DeploymentID: "stg-v1", LogicalKey: ".", Kind: "container", Health: "ready",
		}); err != nil {
			return err
		}
		if err := tx.SetDeploymentState("stg-v1", []string{"queued"}, "activating", ""); err != nil {
			return err
		}
		return tx.Activate(staging.ID, "stg-v1")
	}); err != nil {
		t.Fatal(err)
	}

	previewPath := fmt.Sprintf("%s/%s/deployments/stg-v1/rollback-preview", base, staging.ID)
	got := decodeBody[rollbackPreviewResponse](t, get(previewPath, f.alice, 200))
	if got.Environment.ID != staging.ID || got.Environment.Production {
		t.Fatalf("expected Staging non-production environment: %+v", got.Environment)
	}
	if !got.SameAsLive || !got.CanRollback {
		t.Fatalf("expected same_as_live=true and can_rollback=true: %+v", got)
	}
	if len(got.StaysCurrent.Volumes) != 0 {
		t.Fatalf("non-production Staging should not list Production project volumes: %+v", got.StaysCurrent.Volumes)
	}

	// Disabling the environment surfaces a blocker without mutating anything.
	accountRequest(t, f.h, "PATCH", fmt.Sprintf("%s/%s", base, staging.ID),
		fmt.Sprintf(`{"version":%d,"state":"disabled"}`, staging.Version), f.alice, 200)
	disabled := decodeBody[rollbackPreviewResponse](t, get(previewPath, f.alice, 200))
	if disabled.CanRollback || len(disabled.Blockers) == 0 {
		t.Fatalf("expected disabled environment blocker: %+v", disabled)
	}
}
