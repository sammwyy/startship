package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/compose"
	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/server/environments"
	"github.com/sammwyy/startship/internal/store"
)

func composeProjectName(id string) string { return "startship-env-" + id }

func (a *Server) composeArtifactPath(id string) string {
	return filepath.Join(a.data, "compose-artifacts", id, "release.json")
}

func saveComposeModel(path string, model compose.Model) (string, error) {
	var data bytes.Buffer
	if err := compose.WriteModel(&data, model); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data.Bytes())), nil
}

const encryptedComposePrefix = "startship-encrypted-compose\n"

func (a *Server) saveEncryptedComposeModel(path, id string, model compose.Model) (string, error) {
	var data bytes.Buffer
	if err := compose.WriteModel(&data, model); err != nil {
		return "", err
	}
	box, err := a.environmentCipher(false)
	if err != nil {
		return "", err
	}
	sealed := append([]byte(encryptedComposePrefix), environments.SealValue(box, "env-compose:"+id, data.Bytes())...)
	if err := os.WriteFile(path, sealed, 0600); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(sealed)), nil
}

func (a *Server) composeModelBytes(id string) ([]byte, error) {
	data, err := os.ReadFile(a.composeArtifactPath(id))
	if err != nil || !bytes.HasPrefix(data, []byte(encryptedComposePrefix)) {
		return data, err
	}
	box, err := a.environmentCipher(false)
	if err != nil {
		return nil, err
	}
	return environments.OpenValue(box, "env-compose:"+id, data[len(encryptedComposePrefix):])
}

func (a *Server) buildComposeProject(job Record, intent store.Deployment) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	out := a.newDeploymentLog(job.ID, "", job.GitToken)
	defer out.Flush()
	groups, err := a.deploymentGroupValues(job)
	if err == nil {
		out.SetRedactions(groups.Redactions())
	}
	if err == nil {
		err = a.executeComposeProject(ctx, job, intent, out, a.deploymentTimer(job, out))
	}
	if err != nil {
		code := "compose_failed"
		if errors.Is(err, errArtifactMissing) {
			code = "artifact_missing"
		} else if errors.Is(err, deployment.ErrHookBlocked) {
			code = "hook_failed"
		}
		fmt.Fprintf(out, "Compose deployment failed: %v\n", err)
		_ = a.failProjectIntent(job, code)
	}
}

func (a *Server) executeComposeProject(ctx context.Context, job Record, intent store.Deployment, out *deployment.LogWriter, timer *deploymentStageTimer) error {
	if !compose.Probe(ctx).Available {
		return errors.New(compose.Unavailable)
	}
	var cfg composeStrategy
	if err := json.Unmarshal(job.ComposeConfig, &cfg); err != nil {
		return err
	}
	projectName := composeProjectName(intent.EnvironmentID)
	var artifact store.BuildArtifact
	var err error
	mode := "compose/reuse"
	if intent.ArtifactID == nil && job.RedeployOf == "" {
		mode = "compose/build"
		timer.start(stageSource)
	} else {
		timer.start(stageArtifact)
	}
	if intent.ArtifactID != nil {
		artifact, err = a.previousComposeArtifact(intent, intent.ID)
	} else if job.RedeployOf == "" {
		artifact, err = a.prepareComposeArtifact(ctx, job, cfg, projectName, out, timer)
	} else {
		artifact, err = a.previousComposeArtifact(intent, job.RedeployOf)
	}
	if err != nil {
		return err
	}
	err = a.store.Tx(func(tx *store.Tx) error {
		if err := tx.LinkArtifact(job.ID, artifact.ID); err != nil {
			return err
		}
		r, err := tx.Get(job.ID)
		if err != nil {
			return err
		}
		r.Commit = artifact.SourceRevision
		if err := tx.Save(r); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	timer.start(stageApply)
	if err := a.runBlockingHooks(ctx, job, intent, artifact.Manifest.Outputs); err != nil {
		return err
	}
	path := a.composeArtifactPath(artifact.ID)
	values, joins, err := a.environmentRuntime(job)
	if err != nil {
		return err
	}
	groups, err := a.deploymentGroupValues(job)
	if err != nil {
		return err
	}
	for name, value := range withGroupRuntime(job, groups).Env {
		if _, exists := values[name]; !exists {
			values[name] = value
		}
	}
	out.AddRedactions(values)
	data, err := a.composeModelBytes(artifact.ID)
	if err != nil {
		return err
	}
	model, err := activationModel(data, values, joins, job.EnvironmentLimits)
	if err != nil {
		return err
	}
	err = a.store.Tx(func(tx *store.Tx) error {
		_, err = tx.Exec(`UPDATE deployment_outputs SET health='unknown',endpoints='[]'
			WHERE deployment_id=(SELECT deployment_id FROM active_environment_deployments WHERE environment_id=?)`, intent.EnvironmentID)
		return err
	})
	if err != nil {
		return err
	}
	a.refresh()
	fmt.Fprintln(out, "Applying Compose topology in place; named volumes are retained")
	if err := compose.RunModel(ctx, filepath.Dir(path), projectName, model, out, "--ansi", "never", "up", "--detach",
		"--remove-orphans", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "90"); err != nil {
		fmt.Fprintln(out, "Compose did not become ready. Routes are offline until a successful deployment; storage is not rolled back.")
		return err
	}
	containers, revisions, err := a.observeComposeProject(ctx, job, projectName, path, model, artifact, out)
	if err != nil {
		return err
	}
	if err := timer.activating(job, timingOutputProfile(mode, artifact.Manifest.Outputs)); err != nil {
		return err
	}
	if err := a.activateProject(job.ProjectID, job.ID, containers, revisions); err != nil {
		return err
	}
	fmt.Fprintln(out, "Compose deployment is active")
	a.runPostHooks(ctx, job, intent, artifact.Manifest.Outputs, out)
	return nil
}

func composeActivationModel(path string, values map[string]string, joins []netJoin, limits store.EnvironmentLimits) (compose.Model, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return activationModel(data, values, joins, limits)
}

func activationModel(data []byte, values map[string]string, joins []netJoin, limits store.EnvironmentLimits) (compose.Model, error) {
	model, err := compose.ReadModel(data)
	if err != nil {
		return nil, err
	}
	for _, raw := range model.Services() {
		service := raw.(map[string]any)
		env, _ := service["environment"].(map[string]any)
		if env == nil {
			env = map[string]any{}
		}
		for key, value := range values {
			env[key] = value
		}
		service["environment"] = env
		if limits.MemoryMB > 0 {
			service["mem_limit"] = strconv.Itoa(limits.MemoryMB) + "m"
		}
		if limits.CPUs > 0 {
			service["cpus"] = limits.CPUs
		}
		if limits.PidsLimit > 0 {
			service["pids_limit"] = limits.PidsLimit
		}
		if len(joins) == 0 {
			continue
		}
		networks, _ := service["networks"].(map[string]any)
		if networks == nil {
			networks = map[string]any{"default": nil}
		}
		external, _ := model["networks"].(map[string]any)
		if external == nil {
			external = map[string]any{}
		}
		for _, join := range joins {
			networks[join.Network] = nil
			external[join.Network] = map[string]any{"name": join.Network, "external": true}
		}
		model["networks"], service["networks"] = external, networks
	}
	return model, nil
}

func (a *Server) prepareComposeArtifact(ctx context.Context, job Record, cfg composeStrategy, name string, out io.Writer, timer *deploymentStageTimer) (store.BuildArtifact, error) {
	path := a.composeArtifactPath(job.ID)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return store.BuildArtifact{}, err
	}
	keep := false
	defer func() {
		if !keep {
			os.RemoveAll(dir)
		}
	}()
	checkout := filepath.Join(dir, "source")
	source := job
	source.ID, source.Kind = job.ProjectID, "projects"
	if err := a.clone(source, checkout, out); err != nil {
		return store.BuildArtifact{}, err
	}
	commit, err := a.sourceRevision(job, checkout)
	if err != nil {
		return store.BuildArtifact{}, err
	}
	if err := os.RemoveAll(filepath.Join(checkout, ".git")); err != nil {
		return store.BuildArtifact{}, err
	}
	groups, err := a.deploymentGroupValues(job)
	if err != nil {
		return store.BuildArtifact{}, err
	}
	model, err := compose.Render(ctx, checkout, name, cfg.Config, mergeGroupBuild(groups, job.BuildEnv))
	if err != nil {
		return store.BuildArtifact{}, err
	}
	if err := checkComposeIngress(model, cfg); err != nil {
		return store.BuildArtifact{}, err
	}
	services := model.Services()
	for key, raw := range services {
		service := raw.(map[string]any)
		delete(service, "profiles")
		if _, builds := service["build"]; builds {
			service["image"] = "startship-compose-" + job.ID + "-" + strings.ToLower(key)
		}
	}
	run := func(args ...string) error {
		if len(groups.Build) > 0 {
			return compose.RunModel(ctx, dir, name, model, out, args...)
		}
		return compose.Run(ctx, dir, name, path, nil, out, out, args...)
	}
	if len(groups.Build) == 0 {
		if _, err := saveComposeModel(path, model); err != nil {
			return store.BuildArtifact{}, err
		}
	}
	timer.start(stageCompose)
	fmt.Fprintln(out, "Pulling Compose service images")
	if err := run("--ansi", "never", "pull", "--ignore-buildable"); err != nil {
		return store.BuildArtifact{}, err
	}
	fmt.Fprintln(out, "Building Compose services")
	args := []string{"--ansi", "never", "build"}
	if job.NoCache {
		args = append(args, "--no-cache")
	}
	if err := run(args...); err != nil {
		return store.BuildArtifact{}, err
	}
	outputs := make([]store.ArtifactOutput, 0, len(services))
	for _, key := range slices.Sorted(maps.Keys(services)) {
		service := services[key].(map[string]any)
		image, _ := service["image"].(string)
		id, err := localImageID(image)
		if err != nil {
			return store.BuildArtifact{}, fmt.Errorf("could not pin image for Compose service %s", key)
		}
		port := 0
		if cfg.Service == key {
			port = cfg.Port
		}
		outputs = append(outputs, store.ArtifactOutput{LogicalKey: key, RootDir: key, Kind: "container", ImageID: id, Port: port, BuildType: "compose"})
		service["image"] = id
		delete(service, "build")
		service["security_opt"] = []any{"no-new-privileges:true"}
	}
	delete(model, "name")
	for _, kind := range []string{"networks", "volumes", "configs", "secrets"} {
		items, _ := model[kind].(map[string]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			delete(item, "name")
		}
	}
	var digest string
	if len(groups.Build) > 0 {
		digest, err = a.saveEncryptedComposeModel(path, job.ID, model)
	} else {
		digest, err = saveComposeModel(path, model)
	}
	if err != nil {
		return store.BuildArtifact{}, err
	}
	artifact := store.BuildArtifact{ID: job.ID, ProjectID: job.ProjectID, Strategy: "compose", SourceRevision: commit,
		Platform: runtime.GOOS + "/" + runtime.GOARCH, BuildHash: buildCompatibility(job),
		Manifest: store.ArtifactManifest{Version: 1, Outputs: outputs, ComposeConfigDigest: digest}}
	if err := a.store.Tx(func(tx *store.Tx) error { return tx.InsertArtifact(artifact) }); err != nil {
		return store.BuildArtifact{}, err
	}
	keep = true
	return artifact, nil
}

func (a *Server) previousComposeArtifact(intent store.Deployment, id string) (store.BuildArtifact, error) {
	var artifact store.BuildArtifact
	err := a.store.Tx(func(tx *store.Tx) error {
		d := intent
		var err error
		if id != intent.ID {
			d, err = reuseParent(tx, intent, id)
		}
		if err != nil {
			return err
		}
		if d.ArtifactID == nil {
			return errArtifactMissing
		}
		artifact, err = tx.GetArtifact(intent.ProjectID, *d.ArtifactID)
		return err
	})
	if err != nil {
		return artifact, err
	}
	if artifact.Strategy != "compose" || artifact.State != "available" {
		return artifact, errArtifactMissing
	}
	data, err := os.ReadFile(a.composeArtifactPath(artifact.ID))
	if err != nil || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != artifact.Manifest.ComposeConfigDigest {
		return artifact, errArtifactMissing
	}
	for _, output := range artifact.Manifest.Outputs {
		if id, err := localImageID(output.ImageID); err != nil || id != output.ImageID {
			return artifact, errArtifactMissing
		}
	}
	return artifact, nil
}

func (a *Server) observeComposeProject(ctx context.Context, job Record, name, path string, model compose.Model, artifact store.BuildArtifact, out io.Writer) ([]Record, []string, error) {
	var ps bytes.Buffer
	if err := compose.RunModelOutput(ctx, filepath.Dir(path), name, model, &ps, out, "ps", "--all", "--quiet"); err != nil {
		return nil, nil, err
	}
	type observation struct{ id, state string }
	observed := map[string]observation{}
	for _, id := range strings.Fields(ps.String()) {
		state, err := a.serviceDocker("inspect", "--format",
			`{{index .Config.Labels "com.docker.compose.project"}} {{index .Config.Labels "com.docker.compose.service"}} {{.State.Status}} {{.State.ExitCode}} {{.Image}}{{if .State.Health}} {{.State.Health.Status}}{{end}}`, id)
		if err != nil {
			return nil, nil, err
		}
		fields := strings.Fields(state)
		if len(fields) < 5 || fields[0] != name {
			return nil, nil, fmt.Errorf("unexpected Compose container identity")
		}
		service := fields[1]
		if _, exists := observed[service]; exists {
			return nil, nil, fmt.Errorf("service %s has multiple containers; replicas are not supported", service)
		}
		if fields[2] != "running" && !(fields[2] == "exited" && fields[3] == "0") || len(fields) == 6 && fields[5] != "healthy" {
			return nil, nil, fmt.Errorf("Compose service %s is not ready", service)
		}
		observed[service] = observation{id: id, state: fields[2] + " " + fields[4]}
	}
	var apps []Record
	var revisions []string
	ingress := name + "-ingress"
	existing := a.store.List("apps", job.Owner)
	for _, spec := range artifact.Manifest.Outputs {
		item, ok := observed[spec.LogicalKey]
		if !ok || !strings.HasSuffix(item.state, " "+spec.ImageID) {
			return nil, nil, fmt.Errorf("Compose service %s did not start with the sealed image", spec.LogicalKey)
		}
		app := Record{ID: randomID(), Kind: "apps", Owner: job.Owner, Parent: job.ProjectID, ProjectID: job.ProjectID,
			Name: spec.LogicalKey, RootDir: spec.LogicalKey, BuildType: "compose", Port: spec.Port, EnvironmentID: job.EnvironmentID, ReleaseID: job.ID, Created: time.Now().UTC()}
		for _, old := range existing {
			if old.ProjectID == job.ProjectID && old.EnvironmentID == job.EnvironmentID && old.BuildType == "compose" && old.RootDir == app.RootDir {
				app.ID, app.Created = old.ID, old.Created
				break
			}
		}
		d := Record{ID: randomID(), Kind: "deployments", Owner: app.Owner, Parent: app.ID, AppID: app.ID, ProjectID: job.ProjectID,
			EnvironmentID: app.EnvironmentID, ReleaseID: job.ID, Name: app.Name, RootDir: app.RootDir, BuildType: "compose",
			Status: "ready", Container: item.id, Image: spec.ImageID, Commit: artifact.SourceRevision, Port: app.Port, Created: time.Now().UTC()}
		if spec.Port != 0 {
			if !strings.HasPrefix(item.state, "running ") {
				return nil, nil, fmt.Errorf("ingress service %s is not running", spec.LogicalKey)
			}
			if err := ensureNetwork(ingress, out); err != nil {
				return nil, nil, err
			}
			if _, err := containerIP(item.id, ingress); err != nil {
				if err := command("", out, "docker", "network", "connect", ingress, item.id); err != nil {
					return nil, nil, err
				}
			}
			d.Network = ingress
			var err error
			d.IP, err = containerIP(item.id, ingress)
			if err != nil {
				return nil, nil, err
			}
		}
		if err := a.store.Tx(func(tx *store.Tx) error {
			if _, err := tx.Get(app.ID); errors.Is(err, sql.ErrNoRows) {
				if err := tx.Save(app); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			if err := tx.Save(d); err != nil {
				return err
			}
			return writeOutput(tx, d, "ready", &spec)
		}); err != nil {
			return nil, nil, err
		}
		apps = append(apps, app)
		revisions = append(revisions, d.ID)
	}
	err := a.store.Update(job.ID, func(r *Record) { r.ContainerReleases = revisions })
	return apps, revisions, err
}
