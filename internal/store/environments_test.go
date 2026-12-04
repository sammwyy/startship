package store

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func saveProjectEnv(t *testing.T, tx *Tx) (Record, Environment) {
	t.Helper()
	project := Record{ID: "project", Kind: "projects", Parent: "workspace"}
	env := Environment{ID: "production", ProjectID: project.ID, WorkspaceID: project.Parent,
		Name: "Production", Kind: "persistent", Production: true, RefKind: "default", State: "enabled"}
	if err := tx.Save(project); err != nil {
		t.Fatal(err)
	}
	if err := tx.CreateEnvironment(env); err != nil {
		t.Fatal(err)
	}
	return project, env
}

func TestEnvironmentScopeAndProjectMove(t *testing.T) {
	s := testStore(t)
	if err := s.Tx(func(tx *Tx) error {
		if _, err := tx.ProductionEnvironment("project"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("empty production lookup: %v", err)
		}
		project, prod := saveProjectEnv(t, tx)
		app := Record{ID: "app", Kind: "apps", Parent: project.Parent}
		if err := tx.Save(app); err != nil {
			return err
		}
		bad := prod
		bad.ID, bad.Name, bad.ProjectID = "bad", "Bad", app.ID
		if err := tx.CreateEnvironment(bad); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("non-project environment scope: %v", err)
		}
		bad.ProjectID, bad.WorkspaceID = project.ID, "other"
		if err := tx.CreateEnvironment(bad); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("mismatched workspace scope: %v", err)
		}
		if _, err := tx.Exec(`INSERT INTO environments(id,project_id,workspace_id,name,kind,ref_kind,state,created_at)
			VALUES('bad',?,'other','Bad','persistent','default','enabled',1)`, project.ID); err == nil {
			t.Fatal("SQL allowed cross-workspace environment")
		}
		bad.WorkspaceID = project.Parent
		if err := tx.CreateEnvironment(bad); !errors.Is(err, ErrConflict) {
			t.Fatalf("second Production: %v", err)
		}
		bad.Name, bad.Production = "production", false
		if err := tx.CreateEnvironment(bad); !errors.Is(err, ErrConflict) {
			t.Fatalf("same name with different capitalization: %v", err)
		}
		project.Parent = "new-workspace"
		if err := tx.Save(project); err != nil {
			return err
		}
		got, err := tx.ProductionEnvironment(project.ID)
		if err != nil || got.WorkspaceID != project.Parent || got.Version != 1 || got.ID != prod.ID {
			t.Fatalf("moved environment: %+v, %v", got, err)
		}
		list, err := tx.EnvironmentsForProject(project.ID)
		if err != nil || !reflect.DeepEqual(list, []Environment{got}) {
			t.Fatalf("listed environments: %+v, %v", list, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDeploymentStateAndActivation(t *testing.T) {
	s := testStore(t)
	if err := s.Tx(func(tx *Tx) error {
		project, env := saveProjectEnv(t, tx)
		if _, err := tx.ActiveDeployment(env.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("empty active lookup: %v", err)
		}
		snapshot := DeploymentSnapshot{BuildType: "dockerfile", RootDir: "app"}
		insert := func(id string, createdAt int64) Deployment {
			d, err := tx.InsertDeployment(Deployment{ID: id, ProjectID: project.ID, EnvironmentID: env.ID,
				Snapshot: snapshot, Actor: "actor", Trigger: "manual", TargetConfigVersion: 1, CreatedAt: createdAt})
			if err != nil || d.State != "queued" || !reflect.DeepEqual(d.Snapshot, snapshot) {
				t.Fatalf("insert deployment %s: %+v %v", id, d, err)
			}
			return d
		}
		first, second, third := insert("z", 1), insert("b", 2), insert("c", 2)
		if first.Generation != 1 || second.Generation != 2 || third.Generation != 3 {
			t.Fatalf("generations: %d %d %d", first.Generation, second.Generation, third.Generation)
		}
		change := func(d Deployment, from, to string) error {
			return tx.SetDeploymentState(d.ID, []string{from}, to, "")
		}
		if err := change(first, "queued", "building"); err != nil {
			return err
		}
		if err := change(second, "queued", "building"); !errors.Is(err, ErrConflict) {
			t.Fatalf("second busy deployment: %v", err)
		}
		if err := change(first, "queued", "starting"); !errors.Is(err, ErrConflict) {
			t.Fatalf("incorrect source state: %v", err)
		}
		if err := change(first, "building", "queued"); err != nil {
			return err
		}
		activate := func(d Deployment) error {
			if err := change(d, "queued", "activating"); err != nil {
				return err
			}
			if err := tx.Activate(env.ID, d.ID); !errors.Is(err, ErrConflict) {
				t.Fatalf("activation with no outputs: %v", err)
			}
			o := DeploymentOutput{ID: "out-" + d.ID, DeploymentID: d.ID, LogicalKey: "site", Kind: "static", Health: "starting"}
			if err := tx.UpsertOutput(o); err != nil {
				return err
			}
			if err := tx.Activate(env.ID, d.ID); !errors.Is(err, ErrConflict) {
				t.Fatalf("activation with non-ready output: %v", err)
			}
			o.ID, o.Health, o.Endpoints = "retry-"+o.ID, "ready", []OutputEndpoint{{IP: "127.0.0.1", Port: 80}}
			if err := tx.UpsertOutput(o); err != nil {
				return err
			}
			outputs, err := tx.DeploymentOutputs(d.ID)
			if err != nil || len(outputs) != 1 || outputs[0].ID == o.ID || outputs[0].Health != "ready" || !reflect.DeepEqual(outputs[0].Endpoints, o.Endpoints) {
				t.Fatalf("observed outputs: %+v, %v", outputs, err)
			}
			return tx.Activate(env.ID, d.ID)
		}
		if err := activate(second); err != nil {
			return err
		}
		if err := activate(first); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale activation: %v", err)
		}
		if err := tx.SetDeploymentState(first.ID, []string{"activating"}, "failed", "stale_generation"); err != nil {
			return err
		}
		if err := activate(third); err != nil {
			return err
		}
		active, err := tx.ActiveDeployment(env.ID)
		if err != nil || active.ID != third.ID || active.State != "running" || active.FinishedAt == nil {
			t.Fatalf("active deployment: %+v, %v", active, err)
		}
		previous, err := tx.GetDeployment(env.ID, second.ID)
		if err != nil || previous.State != "superseded" {
			t.Fatalf("previous deployment: %+v, %v", previous, err)
		}
		failed, err := tx.GetDeployment(env.ID, first.ID)
		if err != nil || failed.ErrorCode == nil || *failed.ErrorCode != "stale_generation" || failed.FinishedAt == nil {
			t.Fatalf("failed deployment: %+v, %v", failed, err)
		}
		page, err := tx.ListDeployments(env.ID, 1, nil)
		if err != nil || len(page) != 1 || page[0].ID != second.ID {
			t.Fatalf("first page: %+v, %v", page, err)
		}
		page, err = tx.ListDeployments(env.ID, 10, &DeploymentCursor{CreatedAt: page[0].CreatedAt, ID: page[0].ID})
		if err != nil || len(page) != 2 || page[0].ID != third.ID || page[1].ID != first.ID {
			t.Fatalf("remaining history: %+v, %v", page, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactLinksLocksAndProjectCleanup(t *testing.T) {
	s := testStore(t)
	if err := s.Tx(func(tx *Tx) error {
		project, env := saveProjectEnv(t, tx)
		other := Record{ID: "other-project", Kind: "projects", Parent: project.Parent}
		if err := tx.Save(other); err != nil {
			return err
		}
		a := BuildArtifact{ID: "artifact", ProjectID: project.ID, Strategy: "standard"}
		if err := tx.InsertArtifact(a); err == nil {
			t.Fatal("sealed an empty artifact")
		}
		a.Manifest = ArtifactManifest{Version: 1, Outputs: []ArtifactOutput{{LogicalKey: "site", Kind: "static", StaticDigest: "sha256:123"}}}
		if err := tx.InsertArtifact(a); err != nil {
			return err
		}
		got, err := tx.GetArtifact(project.ID, a.ID)
		if err != nil || got.State != "available" || !reflect.DeepEqual(got.Manifest, a.Manifest) {
			t.Fatalf("artifact: %+v, %v", got, err)
		}
		a.Manifest.Outputs[0].StaticDigest = "sha256:456"
		if err := tx.InsertArtifact(a); !errors.Is(err, ErrConflict) {
			t.Fatalf("replaced sealed manifest: %v", err)
		}
		a.ID, a.ProjectID = "other-artifact", other.ID
		if err := tx.InsertArtifact(a); err != nil {
			return err
		}
		if _, err := tx.GetArtifact(project.ID, a.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("cross-project artifact lookup: %v", err)
		}
		d, err := tx.InsertDeployment(Deployment{ID: "deploy", ProjectID: project.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if err := tx.LinkArtifact(d.ID, a.ID); !errors.Is(err, ErrConflict) {
			t.Fatalf("linked cross-project artifact: %v", err)
		}
		if err := tx.LinkArtifact(d.ID, got.ID); err != nil {
			return err
		}
		next, err := tx.InsertDeployment(Deployment{ID: "next-deploy", ProjectID: project.ID, EnvironmentID: env.ID, ParentID: &d.ID, ArtifactID: &got.ID})
		if err != nil {
			return err
		}
		lock := ExecutionLock{EnvironmentID: env.ID, OperationID: d.ID, FencingGeneration: d.Generation, AcquiredAt: 1, LeaseUntil: 2}
		if err := tx.AcquireLock(lock); err != nil {
			return err
		}
		nextLock := ExecutionLock{EnvironmentID: env.ID, OperationID: next.ID, FencingGeneration: next.Generation, AcquiredAt: 3, LeaseUntil: 4}
		if err := tx.AcquireLock(nextLock); !errors.Is(err, ErrConflict) {
			t.Fatalf("took existing lock after lease expiry: %v", err)
		}
		if err := tx.ReleaseLock(env.ID, d.ID, next.Generation); !errors.Is(err, ErrConflict) {
			t.Fatalf("released with incorrect fence: %v", err)
		}
		if err := tx.ReleaseLock(env.ID, d.ID, d.Generation); err != nil {
			return err
		}
		if err := tx.AcquireLock(nextLock); err != nil {
			return err
		}
		if err := tx.SetDeploymentState(d.ID, []string{"queued"}, "activating", ""); err != nil {
			return err
		}
		if err := tx.UpsertOutput(DeploymentOutput{ID: "output", DeploymentID: d.ID, LogicalKey: "site", Kind: "static", Health: "ready"}); err != nil {
			return err
		}
		if err := tx.Activate(env.ID, d.ID); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO project_deploy_strategies(project_id,kind,config) VALUES(?,'standard','{}')", project.ID); err != nil {
			return err
		}
		if err := tx.Delete(project); err == nil {
			t.Fatal("project deletion bypassed target cleanup")
		}
		if err := tx.DeleteProjectTargets(project.ID); err != nil {
			return err
		}
		if err := tx.Delete(project); err != nil {
			return err
		}
		for _, table := range []string{"deployment_outputs", "active_environment_deployments", "environment_deployments",
			"execution_locks", "environments", "project_deploy_strategies"} {
			var count int
			if err := tx.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
				return fmt.Errorf("remaining %s: %d, %v", table, count, err)
			}
		}
		if _, err := tx.GetArtifact(project.ID, got.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("deleted project artifact remains: %v", err)
		}
		_, err = tx.GetArtifact(other.ID, a.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
