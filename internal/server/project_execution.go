package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

var errArtifactMissing = errors.New("project artifact is missing or no longer matches its manifest")
var errUnhealthy = errors.New("container did not become healthy")

type projectDispatch struct {
	actor, trigger, delivery string
	promotion                *promotionRequest
	canary                   *canaryPolicy
}

func projectEnvironment(tx *store.Tx, j Record) (store.Environment, error) {
	if j.PreviewID != "" {
		return tx.PreviewEnvironment(j.ProjectID, j.PreviewID)
	}
	if j.EnvironmentID != "" {
		return tx.GetEnvironment(j.ProjectID, j.EnvironmentID)
	}
	return tx.ProductionEnvironment(j.ProjectID)
}

func (a *Server) logPreviousDeployment(out io.Writer, environmentID, failedID string) {
	var active store.Deployment
	err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		active, err = tx.ActiveDeployment(environmentID)
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fmt.Fprintln(out, "No deployment is active yet.")
	case err == nil && active.ID != failedID:
		fmt.Fprintln(out, "Previous deployment remains active.")
	}
}

func projectSnapshot(j Record) store.DeploymentSnapshot {
	hashes := func(inputs map[string]string) map[string]string {
		out := make(map[string]string, len(inputs))
		for key, value := range inputs {
			out[key] = fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
		}
		return out
	}
	strategy := "standard"
	if len(j.ComposeConfig) > 0 {
		strategy = "compose"
	}
	buildHashes := hashes(j.BuildEnv)
	if digest := j.EnvironmentSecrets[envGroupSnapshotMarker]; digest != "" {
		buildHashes[envGroupSnapshotMarker] = digest
	}
	return store.DeploymentSnapshot{
		SourceRevision: j.Commit, SourceRef: j.Branch, SourceArchiveID: j.SourceArchiveID, Strategy: strategy,
		RootDir: j.RootDir, BuildType: j.BuildType, Port: j.Port, Pipeline: j.Pipeline,
		TestCommand: j.TestCommand, NoCache: j.NoCache, EnvHashes: hashes(j.Env), BuildEnvHashes: buildHashes, Limits: j.EnvironmentLimits,
	}
}

func (a *Server) persistProjectIntent(ctx context.Context, job *Record, dispatch projectDispatch) error {
	actor := dispatch.actor
	if actor == "" {
		actor = "system"
	}
	trigger := dispatch.trigger
	if trigger == "" {
		trigger = "manual"
		if job.RedeployOf != "" {
			trigger = "redeploy"
		}
	}
	var scope activityScope
	err := a.store.Tx(func(tx *store.Tx) error {
		j := *job
		parentID := j.RedeployOf
		env, err := projectEnvironment(tx, j)
		if err != nil {
			return err
		}
		if dispatch.promotion != nil {
			if err := dispatch.promotion.authorize(tx, env); err != nil {
				return err
			}
			if key := dispatch.promotion.key; key != "" {
				existing, err := tx.DeploymentByDispatch(key)
				if err == nil {
					if existing.EnvironmentID != env.ID || existing.ParentID == nil || *existing.ParentID != j.RedeployOf ||
						existing.DispatchKey == nil {
						return store.ErrConflict
					}
					var previousRebuild bool
					if err := tx.QueryRow("SELECT COALESCE(json_extract(snapshot,'$.rebuild_if_incompatible')='1',false) FROM environment_deployments WHERE id=?", existing.ID).Scan(&previousRebuild); err != nil {
						return err
					}
					if previousRebuild != dispatch.promotion.RebuildIfIncompatible {
						return store.ErrConflict
					}
					old, err := tx.Get(existing.ID)
					if err != nil {
						return err
					}
					*job = old
					return errDuplicatePromotion
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
		}
		if env.State != "enabled" {
			return store.ErrConflict
		}
		if _, err := readCanary(tx, env.ID); !errors.Is(err, sql.ErrNoRows) {
			if err != nil {
				return err
			}
			return errCanaryInProgress
		}
		var uncertain bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM deployment_hook_runs h JOIN environment_deployments d ON d.id=h.deployment_id
			WHERE d.environment_id=? AND h.state='unknown' AND h.decision='')`, env.ID).Scan(&uncertain); err != nil || uncertain {
			if err != nil {
				return err
			}
			return store.ErrConflict
		}
		strategy, err := readStrategy(tx, j.ProjectID)
		if err != nil {
			return err
		}
		if strategy.Kind == "compose" {
			if env.Kind == "preview" {
				return fmt.Errorf("Compose deployments require a persistent environment")
			}
			j.ComposeConfig, err = json.Marshal(strategy.Config)
			if err != nil {
				return err
			}
		}
		var groupSnapshot []byte
		if env.Kind == "persistent" {
			j.EnvironmentTarget = env.ID
			if !env.Production {
				j.Env = nil
			} else {
				j.EnvironmentID = ""
			}
			if env.SourceRef != nil && j.SourceArchiveID == "" {
				j.Branch = *env.SourceRef
			}
			inputs, err := tx.EnvironmentInputs(env.ID)
			if err != nil {
				return err
			}
			if j.Env == nil {
				j.Env = map[string]string{}
			}
			for key, value := range inputs["runtime"] {
				j.Env[key] = value
			}
			j.BuildEnv = inputs["build"]
			j.EnvironmentSecrets, err = snapshotEnvironmentSecrets(tx, env.ID)
			if err != nil {
				return err
			}
			groupSnapshot, err = a.sealGroupSnapshot(tx, env, &j)
			if err != nil {
				return err
			}
			j.EnvironmentBindings, err = tx.EnvironmentBindings(env.ID)
			if err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(env.Limits), &j.EnvironmentLimits); err != nil {
				return err
			}
			if j.RedeployOf != "" {
				parentEnv := env.ID
				if dispatch.promotion != nil {
					parentEnv = dispatch.promotion.SourceEnvironment
				}
				parent, err := tx.GetDeployment(parentEnv, j.RedeployOf)
				if err != nil || parent.ArtifactID == nil || parent.State != "running" && parent.State != "superseded" {
					return errArtifactMissing
				}
				prior, err := tx.Get(j.RedeployOf)
				if err != nil {
					return err
				}
				var priorGroups []byte
				if _, ok := prior.EnvironmentSecrets[envGroupSnapshotMarker]; ok {
					err := tx.QueryRow("SELECT ciphertext FROM deployment_env_group_values WHERE deployment_id=? AND workspace_id=?", prior.ID, env.WorkspaceID).Scan(&priorGroups)
					if errors.Is(err, sql.ErrNoRows) {
						return errArtifactMissing
					}
					if err != nil {
						return err
					}
				}
				if dispatch.promotion != nil {
					artifact, err := tx.GetArtifact(j.ProjectID, *parent.ArtifactID)
					if err != nil {
						return err
					}
					if artifact.State != "available" {
						return errArtifactMissing
					}
					if artifact.Platform != runtime.GOOS+"/"+runtime.GOARCH || artifact.BuildHash != buildCompatibility(j) {
						if !dispatch.promotion.RebuildIfIncompatible || j.GitURL == "" && j.SourceArchiveID == "" {
							return errPromotionBuild
						}
						j.RedeployOf, trigger = "", "promotion_rebuild"
					} else {
						j.GitToken, j.GitURL, j.SourceArchiveID, j.SourceArchive, j.GitHub = "", "", "", "", nil
					}
				} else if trigger == "rollback" || len(prior.ComposeConfig) > 0 {
					j.Env, j.BuildEnv, j.EnvironmentLimits = prior.Env, prior.BuildEnv, prior.EnvironmentLimits
					j.EnvironmentSecrets, j.EnvironmentBindings = prior.EnvironmentSecrets, prior.EnvironmentBindings
					groupSnapshot = priorGroups
				}
				if j.RedeployOf != "" {
					j.ComposeConfig, j.Branch, j.Commit = prior.ComposeConfig, prior.Branch, prior.Commit
				}
			}
		} else {
			j.Env = nil
		}
		d := store.Deployment{
			ID: j.ID, ProjectID: j.ProjectID, EnvironmentID: env.ID, TargetConfigVersion: env.Version,
			Snapshot: projectSnapshot(j), Actor: actor, Trigger: trigger,
		}
		if parentID != "" {
			d.ParentID = &parentID
		}
		if dispatch.delivery != "" {
			key := "github:" + env.ID + ":" + dispatch.delivery
			d.DispatchKey = &key
		}
		if dispatch.promotion != nil && dispatch.promotion.key != "" {
			d.DispatchKey = &dispatch.promotion.key
			d.Snapshot.RebuildIfIncompatible = dispatch.promotion.RebuildIfIncompatible
		}
		if _, err := tx.InsertDeployment(d); err != nil {
			return err
		}
		if len(groupSnapshot) > 0 {
			if _, err := tx.Exec("INSERT INTO deployment_env_group_values(deployment_id,workspace_id,ciphertext) VALUES(?,?,?)", j.ID, env.WorkspaceID, groupSnapshot); err != nil {
				return err
			}
		}
		if dispatch.canary != nil {
			if err := a.reserveCanary(tx, env, j, *dispatch.canary); err != nil {
				return err
			}
		}
		if env.Kind == "persistent" {
			specs, err := tx.HookSpecs(env.ID)
			if err != nil {
				return err
			}
			for _, spec := range specs {
				if j.RedeployOf != "" && trigger != "promotion" && !spec.RollbackCheck {
					continue
				}
				id := randomID()
				if err := tx.InsertHookRun(j.ID, id, id, 1, spec); err != nil {
					return err
				}
			}
		}
		if err := tx.Save(j); err != nil {
			return err
		}
		*job = j
		scope = activityScope{kind: scopeProject, id: j.ProjectID, workspace: env.WorkspaceID}
		return writeAudit(tx, requestSession(ctx), dispatch.actor, "project."+trigger+".requested", j.ID, "system", scope,
			map[string]string{"release_id": j.ID, "environment_id": env.ID})
	})
	if err == nil {
		a.publishActivity(dispatch.actor, scope)
	}
	return err
}

func (a *Server) startProjectIntent(j Record) (store.Deployment, error) {
	var intent store.Deployment
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := projectEnvironment(tx, j)
		if err != nil {
			return err
		}
		intent, err = tx.GetDeployment(env.ID, j.ID)
		if err != nil {
			return err
		}
		canary, err := readCanary(tx, env.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if canary.ID != "" && canary.ID != j.ID {
			return store.ErrConflict
		}
		if err := tx.AcquireLock(store.ExecutionLock{
			EnvironmentID: env.ID, OperationID: j.ID, FencingGeneration: intent.Generation,
			LeaseUntil: time.Now().Add(30 * time.Minute).Unix(),
		}); err != nil {
			return err
		}
		if intent.State == "running" {
			return nil
		}
		return deployment.TransitionIntent(tx, j.ID, []string{"queued"}, "building", "")
	})
	if errors.Is(err, store.ErrConflict) && intent.State == "queued" {
		_ = a.failProjectIntent(j, "environment_locked")
	}
	return intent, err
}

func activateProjectIntent(tx *store.Tx, job Record) error {
	env, err := projectEnvironment(tx, job)
	if err != nil {
		return err
	}
	if err := tx.Activate(env.ID, job.ID); err != nil {
		return err
	}
	scope := activityScope{kind: scopeProject, id: job.ProjectID, workspace: env.WorkspaceID}
	return writeAudit(tx, sessionIdentity{}, "", "project.deployment.completed", job.ID, "system", scope,
		map[string]string{"release_id": job.ID, "environment_id": env.ID})
}

func (a *Server) failProjectIntent(j Record, code string) error {
	var scope activityScope
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := projectEnvironment(tx, j)
		if err != nil {
			return err
		}
		if err := deployment.TransitionIntent(tx, j.ID, []string{"queued", "building", "testing", "pre_deploy", "release", "starting", "activating"}, "failed", code); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE deployment_outputs SET health='failed' WHERE deployment_id=?", j.ID); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM environment_canaries WHERE deployment_id=?", j.ID); err != nil {
			return err
		}
		scope = activityScope{kind: scopeProject, id: j.ProjectID, workspace: env.WorkspaceID}
		return writeAudit(tx, sessionIdentity{}, "", "project.deployment.failed", j.ID, "system", scope,
			map[string]string{"release_id": j.ID, "environment_id": env.ID, "error_code": code})
	})
	if err == nil {
		a.publishActivity("", scope)
	}
	return err
}

func (a *Server) releaseProjectLock(intent store.Deployment) {
	if err := a.store.Tx(func(tx *store.Tx) error {
		var blocked bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM deployment_hook_runs WHERE deployment_id=? AND state IN ('running','unknown') AND decision='')", intent.ID).Scan(&blocked); err != nil || blocked {
			return err
		}
		return tx.ReleaseLock(intent.EnvironmentID, intent.ID, intent.Generation)
	}); err != nil && !errors.Is(err, store.ErrConflict) {
		fmt.Fprintln(os.Stderr, "Release deployment lock:", err)
	}
}

func logicalOutputKey(root string) string {
	return filepath.ToSlash(filepath.Clean(root))
}

func staticDigest(root string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			fmt.Fprintf(h, "dir %q\n", filepath.ToSlash(rel))
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported static artifact entry %q", rel)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintf(h, "file %q %d\n", filepath.ToSlash(rel), info.Size())
		_, err = io.Copy(h, f)
		return err
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

func localImageID(image string) (string, error) {
	out, err := exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", image).Output()
	id := strings.TrimSpace(string(out))
	if err != nil || id == "" {
		return "", errArtifactMissing
	}
	return id, nil
}

func (a *Server) observeOutput(d Record, health string, sealed *store.ArtifactOutput) error {
	return a.store.Tx(func(tx *store.Tx) error { return writeOutput(tx, d, health, sealed) })
}

func writeOutput(tx *store.Tx, d Record, health string, sealed *store.ArtifactOutput) error {
	o := store.DeploymentOutput{ID: d.ID, DeploymentID: d.ReleaseID, LogicalKey: logicalOutputKey(d.RootDir), Kind: "container", Health: health}
	if d.StaticDir != "" || d.Pipeline != nil && d.Pipeline.Deploy.Static {
		o.Kind = "static"
		if d.StaticDir != "" {
			o.RuntimeID = &d.StaticDir
		}
	} else {
		if d.RemoteRuntime != "" {
			o.RuntimeID = &d.RemoteRuntime
		} else if d.Container != "" {
			o.RuntimeID = &d.Container
		}
		if sealed != nil {
			o.ImageDigest = &sealed.ImageID
		}
		if d.IP != "" {
			o.Endpoints = []store.OutputEndpoint{{IP: d.IP, Port: d.Port}}
		}
	}
	return tx.UpsertOutput(o)
}

func (a *Server) sealProjectArtifact(j Record, commit string, outputs []store.ArtifactOutput) error {
	return a.store.Tx(func(tx *store.Tx) error {
		if err := tx.InsertArtifact(store.BuildArtifact{
			ID: j.ID, ProjectID: j.ProjectID, Strategy: "standard", SourceRevision: commit,
			Platform: runtime.GOOS + "/" + runtime.GOARCH, BuildHash: buildCompatibility(j),
			Manifest: store.ArtifactManifest{Version: 1, Outputs: outputs},
		}); err != nil {
			return err
		}
		return tx.LinkArtifact(j.ID, j.ID)
	})
}

func (a *Server) rollbackArtifact(intent store.Deployment, source Record) (store.BuildArtifact, []Record, error) {
	var artifact store.BuildArtifact
	err := a.store.Tx(func(tx *store.Tx) error {
		parent := intent
		var err error
		if source.ID != intent.ID {
			parent, err = reuseParent(tx, intent, source.ID)
		}
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errArtifactMissing
			}
			return err
		}
		if parent.ArtifactID == nil {
			return errArtifactMissing
		}
		artifact, err = tx.GetArtifact(intent.ProjectID, *parent.ArtifactID)
		return err
	})
	if err != nil {
		return artifact, nil, err
	}
	if artifact.State != "available" {
		return artifact, nil, errArtifactMissing
	}
	sources := make(map[string]Record)
	for _, id := range source.ContainerReleases {
		d, err := a.store.Get(id)
		if err == nil && d.ReleaseID == source.ID && d.ProjectID == source.ProjectID && d.Owner == source.Owner {
			sources[logicalOutputKey(d.RootDir)] = d
		}
	}
	records := make([]Record, 0, len(artifact.Manifest.Outputs))
	for _, o := range artifact.Manifest.Outputs {
		d := sources[o.LogicalKey]
		if d.RemoteRuntime != "" {
			return artifact, nil, errArtifactMissing
		}
		valid := d.ID != ""
		if valid && o.Kind == "static" {
			digest, err := staticDigest(d.StaticDir)
			valid = err == nil && digest == o.StaticDigest
		} else if valid {
			id, err := localImageID(o.ImageID)
			valid = err == nil && id == o.ImageID
			d.Image = o.ImageID
		}
		if !valid {
			err := a.store.Tx(func(tx *store.Tx) error {
				_, err := tx.Exec("UPDATE build_artifacts SET state='missing' WHERE id=? AND project_id=?", artifact.ID, artifact.ProjectID)
				return err
			})
			return artifact, nil, errors.Join(errArtifactMissing, err)
		}
		d.RootDir, d.BuildType, d.Port = o.RootDir, o.BuildType, o.Port
		records = append(records, d)
	}
	err = a.store.Tx(func(tx *store.Tx) error { return tx.LinkArtifact(intent.ID, artifact.ID) })
	return artifact, records, err
}

func (a *Server) projectReleaseAvailable(release Record) error {
	var available bool
	err := a.store.DB.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM environment_deployments d JOIN build_artifacts a ON a.id=d.artifact_id AND a.project_id=d.project_id
		WHERE d.id=? AND d.project_id=? AND a.state='available'
		AND NOT EXISTS (SELECT 1 FROM workload_placements p JOIN nodes n ON n.id=p.node_id
			WHERE p.target_kind='deployment' AND p.target_id=d.id AND n.kind='agent'))`, release.ID, release.ProjectID).Scan(&available)
	if err != nil {
		return err
	}
	if !available {
		return errArtifactMissing
	}
	return nil
}

type readyProjectOutput struct {
	release, project, preview, runtime string
}

type readyProjectOutputs map[string]readyProjectOutput

func (outputs readyProjectOutputs) allows(d Record, project, environment string) bool {
	o, ok := outputs[d.ID]
	runtimeID := d.Container
	if d.StaticDir != "" {
		runtimeID = d.StaticDir
	} else if d.RemoteRuntime != "" {
		runtimeID = d.RemoteRuntime
	}
	return ok && o.release == d.ReleaseID && o.project == project && o.preview == environment &&
		runtimeID != "" && o.runtime == runtimeID
}

func (a *Server) readyProjectOutputs() (readyProjectOutputs, error) {
	rows, err := a.store.DB.Query(`SELECT o.id,d.id,e.project_id,CASE WHEN e.production=1 THEN '' ELSE e.id END,o.runtime_id
		FROM active_environment_deployments a
		JOIN environment_deployments d ON d.id=a.deployment_id AND d.state='running'
		JOIN environments e ON e.id=a.environment_id
		JOIN deployment_outputs o ON o.deployment_id=d.id AND o.health='ready'
		WHERE e.state!='archived' AND o.runtime_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	active := make(readyProjectOutputs)
	for rows.Next() {
		var id string
		var output readyProjectOutput
		if err := rows.Scan(&id, &output.release, &output.project, &output.preview, &output.runtime); err != nil {
			return nil, err
		}
		active[id] = output
	}
	return active, rows.Err()
}

func (a *Server) restoreProjectIntents() error {
	fenced, err := a.fenceInterruptedHooks()
	if err != nil {
		return err
	}
	return a.store.Tx(func(tx *store.Tx) error {
		if err := restoreInterruptedHooks(tx, fenced); err != nil {
			return err
		}
		// The pointer and state normally commit together. Preserve a ready active intent.
		if _, err := tx.Exec(`UPDATE environment_deployments AS d SET state='running',finished_at=coalesce(finished_at,unixepoch())
			WHERE state='activating' AND EXISTS (SELECT 1 FROM active_environment_deployments WHERE deployment_id=d.id)
			AND EXISTS (SELECT 1 FROM deployment_outputs WHERE deployment_id=d.id)
			AND NOT EXISTS (SELECT 1 FROM deployment_outputs WHERE deployment_id=d.id AND health!='ready')`); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT d.id,d.state,d.project_id,d.environment_id,e.workspace_id
			FROM environment_deployments d JOIN environments e ON e.id=d.environment_id
			WHERE (d.state IN ('queued','building','testing','pre_deploy','release','starting','activating','unknown')
			  AND NOT EXISTS (SELECT 1 FROM deployment_hook_runs h WHERE h.deployment_id=d.id AND h.state='unknown' AND h.decision=''))
			  OR (d.state='running' AND EXISTS (
				SELECT 1 FROM records r WHERE r.id=d.id AND json_extract(r.body,'$.status')='activating'))`)
		if err != nil {
			return err
		}
		type interruptedIntent struct{ id, state, project, env, workspace string }
		var intents []interruptedIntent
		for rows.Next() {
			var item interruptedIntent
			if err := rows.Scan(&item.id, &item.state, &item.project, &item.env, &item.workspace); err != nil {
				rows.Close()
				return err
			}
			intents = append(intents, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, item := range intents {
			release, err := tx.Get(item.id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if item.state == "running" {
				if release.ID != "" && release.Status == "activating" {
					release.Status = "running"
					if err := tx.Save(release); err != nil {
						return err
					}
				}
				continue
			}
			if err := tx.SetDeploymentState(item.id, []string{item.state}, "failed", "interrupted"); err != nil {
				return err
			}
			if _, err := tx.Exec("DELETE FROM active_environment_deployments WHERE deployment_id=?", item.id); err != nil {
				return err
			}
			if _, err := tx.Exec("DELETE FROM environment_canaries WHERE deployment_id=?", item.id); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE deployment_outputs SET health='failed' WHERE deployment_id=?", item.id); err != nil {
				return err
			}
			if release.ID != "" {
				now := time.Now().UTC()
				release.Status, release.Finished = "failed", &now
				appendDeploymentLog(&release, "\nProject deployment interrupted by restart or a missing container\n")
				if err := tx.Save(release); err != nil {
					return err
				}
			}
			scope := activityScope{kind: scopeProject, id: item.project, workspace: item.workspace}
			if err := writeAudit(tx, sessionIdentity{}, "", "project.deployment.failed", item.id, "system", scope,
				map[string]string{"release_id": item.id, "environment_id": item.env, "error_code": "interrupted"}); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`DELETE FROM execution_locks WHERE NOT EXISTS (
			SELECT 1 FROM deployment_hook_runs h WHERE h.deployment_id=execution_locks.operation_id AND h.state='unknown' AND h.decision='')`)
		return err
	})
}

func (a *Server) updateProjectRuntime(id, ip, health string) error {
	return a.store.Tx(func(tx *store.Tx) error {
		d, err := tx.Get(id)
		if err != nil {
			return err
		}
		return writeProjectRuntime(tx, d, ip, health)
	})
}

func writeProjectRuntime(tx *store.Tx, d Record, ip, health string) error {
	if health == "missing" {
		d.Status = "failed"
		appendDeploymentLog(&d, "container unavailable after restart\n")
	}
	d.IP = ip
	if err := tx.Save(d); err != nil {
		return err
	}
	if d.ReleaseID == "" {
		return nil
	}
	endpoints := []store.OutputEndpoint{}
	if ip != "" {
		endpoints = append(endpoints, store.OutputEndpoint{IP: ip, Port: d.Port})
	}
	value, err := json.Marshal(endpoints)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE deployment_outputs SET health=?,endpoints=? WHERE id=? AND deployment_id=?",
		health, string(value), d.ID, d.ReleaseID)
	return err
}
