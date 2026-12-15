package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sammwyy/startship/internal/detect"
	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var exposedPort = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(\d+)`)

func runnable(dir, kind string) bool {
	if kind != "node" {
		return kind != ""
	}
	if detect.ProcfileWeb(dir) != "" {
		return true
	}
	var p struct {
		Scripts map[string]string
	}
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return false
	}
	return p.Scripts["start"] != ""
}

// Workspace manifests are not servers; stop descending after finding a runnable root.
type pipelineCandidate struct {
	RootDir           string                    `json:"root_dir"`
	BuildType         string                    `json:"build_type"`
	Port              int                       `json:"port"`
	Template          string                    `json:"template"`
	Pipeline          *pipeline.Pipeline        `json:"pipeline"`
	External          []pipeline.ExternalConfig `json:"external_config,omitempty"`
	CheckStaticOutput bool                      `json:"check_static_output,omitempty"`
}

func resolvedCandidate(dir, root, kind string, p Record) (pipelineCandidate, error) {
	return declarativeCandidate(dir, root, kind, p, nil, nil)
}

func declarativeCandidate(dir, root, kind string, p Record, external []pipeline.ExternalConfig, native pipeline.Settings) (pipelineCandidate, error) {
	var resolved pipeline.Pipeline
	var err error
	originalKind := kind
	if v, ok := native["build_type"].(string); ok {
		kind = v
	}
	if kind == "" {
		kind = "custom"
	}
	if kind == originalKind && p.BuildType != "" && p.BuildType != "auto" && p.Pipeline != nil {
		resolved = *p.Pipeline
	} else {
		if (p.BuildType == "" || p.BuildType == "auto") && !externalEngine(p.Pipeline) && !pipeline.HasDeclarativeBuild(external, native) {
			resolved, err = pipeline.ResolveAutomatic(kind, dir)
		} else {
			resolved, err = pipeline.Resolve(kind, dir)
		}
		if err != nil && !pipeline.HasDeclarativeBuild(external, native) {
			return pipelineCandidate{}, err
		}
		if p.Pipeline != nil {
			resolved.Test = p.Pipeline.Test
			if externalEngine(p.Pipeline) {
				port := resolved.Deploy.Port
				resolved.Deploy = p.Pipeline.Deploy
				if resolved.Deploy.Port == 0 {
					resolved.Deploy.Port = port
				}
			}
		} else if p.TestCommand != "" {
			resolved.Test.Commands = []string{p.TestCommand}
		}
	}
	if p.Port != 0 {
		resolved.Deploy.Port = p.Port
	}
	if p.Pipeline != nil {
		resolved.Deploy.HealthTimeout = p.Pipeline.Deploy.HealthTimeout
		resolved.Deploy.HealthDisabled = p.Pipeline.Deploy.HealthDisabled
		resolved.Build.Engine = p.Pipeline.Build.Engine
		if p.Pipeline.Deploy.Port != 0 {
			resolved.Deploy.Port = p.Pipeline.Deploy.Port
		}
		if p.Pipeline.Deploy.HealthPath != "" {
			resolved.Deploy.HealthPath = p.Pipeline.Deploy.HealthPath
			resolved.Deploy.ExpectStatus = p.Pipeline.Deploy.ExpectStatus
		}
	}
	if !externalEngine(&resolved) && kind == "dockerfile" && p.Port == 0 && (p.Pipeline == nil || p.Pipeline.Deploy.Port == 0) {
		b, _ := os.ReadFile(filepath.Join(dir, resolved.Build.Dockerfile))
		if match := exposedPort.FindSubmatch(b); len(match) > 1 {
			resolved.Deploy.Port, _ = strconv.Atoi(string(match[1]))
		}
	}
	if len(external) != 0 || len(native) != 0 {
		manual := pipeline.Settings{}
		if p.Port != 0 {
			manual["deploy.port"] = p.Port
		}
		if p.Pipeline != nil {
			saved := pipeline.PipelineSettings(*p.Pipeline)
			if p.BuildType != "" && p.BuildType != "auto" {
				manual = saved
				manual["deploy.static"] = p.Pipeline.Deploy.Static
				if p.Port != 0 {
					manual["deploy.port"] = resolved.Deploy.Port
				}
			} else {
				for _, field := range []string{"build.engine", "deploy.port", "deploy.health_path", "deploy.expect_status", "deploy.health_timeout", "deploy.health_disabled", "deploy.restart_policy", "deploy.watch_patterns"} {
					if saved[field] != nil {
						manual[field] = saved[field]
					}
				}
				if externalEngine(p.Pipeline) {
					for _, field := range []string{"deploy.command", "deploy.artifact", "deploy.static"} {
						if saved[field] != nil {
							manual[field] = saved[field]
						}
					}
				}
			}
		}
		if p.WebhookFilters != nil && p.WebhookFilters.IncludePaths != nil {
			manual["deploy.watch_patterns"] = p.WebhookFilters.IncludePaths
		}
		resolved, err = pipeline.ResolveSettings(resolved, external, manual, native, p.Env)
	} else {
		err = resolved.Validate()
	}
	return pipelineCandidate{RootDir: root, BuildType: kind, Port: resolved.Deploy.Port, Template: kind, Pipeline: &resolved, External: external}, err
}

func projectCandidates(checkout string, p Record) ([]pipelineCandidate, error) {
	return discoverProjectCandidates(checkout, p, false)
}

func discoverProjectCandidates(checkout string, p Record, preview bool) ([]pipelineCandidate, error) {
	root, err := checkoutRoot(checkout, p.RootDir)
	if err != nil {
		return nil, err
	}
	repository, err := pipeline.ReadNative(checkout)
	if err != nil {
		return nil, err
	}
	resolve := func(path, relative string, kind string) (pipelineCandidate, bool, error) {
		external := pipeline.ReadExternal(path)
		native := pipeline.NativeSettings(repository, relative)
		if path != checkout {
			local, err := pipeline.ReadNative(path)
			if err != nil {
				return pipelineCandidate{}, false, err
			}
			if len(local) != 0 {
				if native == nil {
					native = pipeline.Settings{}
				}
				maps.Copy(native, pipeline.NativeSettings(local, "."))
			}
		}
		checkStaticOutput := (p.BuildType == "" || p.BuildType == "auto") && kind == "node" &&
			len(external) == 0 && len(native) == 0 && !externalEngine(p.Pipeline) && nodeStaticCandidate(path)
		buildable := p.BuildType != "" && p.BuildType != "auto" || runnable(path, kind) || pipeline.HasDeclarativeBuild(external, native) || checkStaticOutput
		if !buildable && (!preview || len(external) == 0) {
			return pipelineCandidate{}, false, nil
		}
		candidate, err := declarativeCandidate(path, relative, kind, p, external, native)
		candidate.CheckStaticOutput = checkStaticOutput
		return candidate, buildable, err
	}
	if p.BuildType != "" && p.BuildType != "auto" {
		c, _, err := resolve(root, filepath.Clean(p.RootDir), p.BuildType)
		return []pipelineCandidate{c}, err
	}
	var found []pipelineCandidate
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if rel != "." && (strings.HasPrefix(entry.Name(), ".") || strings.Contains("|node_modules|vendor|target|dist|build|", "|"+entry.Name()+"|") || strings.Count(filepath.ToSlash(rel), "/") >= 3) {
			return filepath.SkipDir
		}
		kind := pipeline.DetectTemplate(path)
		rel, _ = filepath.Rel(checkout, path)
		c, buildable, err := resolve(path, rel, kind)
		if err != nil {
			return err
		}
		if c.Pipeline != nil {
			found = append(found, c)
		}
		if buildable {
			return filepath.SkipDir
		}
		return nil
	})
	if err == nil && len(found) == 0 && !preview {
		err = fmt.Errorf("no runnable containers detected; add a Dockerfile, supported server entrypoint, or static index.html, or choose a pipeline in Configuration → Pipeline")
	}
	return found, err
}

func (a *Server) enqueueProject(p Record, next Record) (Record, error) {
	return a.enqueueProjectWith(context.Background(), p, next, projectDispatch{})
}

func (a *Server) enqueueProjectWith(ctx context.Context, p Record, next Record, dispatch projectDispatch) (Record, error) {
	if next.RedeployOf == "" && p.GitURL == "" && p.SourceArchiveID == "" {
		return Record{}, fmt.Errorf("configure the project's source before deploying")
	}
	next.ID, next.Kind, next.Owner, next.Parent, next.ProjectID = randomID(), "releases", p.Owner, p.ID, p.ID
	next.Status, next.Created, next.Name = "queued", time.Now().UTC(), p.Name
	next.GitURL, next.GitToken, next.Branch = detect.ScrubGitURL(p.GitURL), p.GitToken, p.Branch
	next.GitHub = p.GitHub
	next.SourceArchiveID, next.SourceArchive = p.SourceArchiveID, p.SourceArchive
	next.RootDir, next.BuildType, next.Port, next.Env, next.TestCommand, next.WebhookFilters = p.RootDir, p.BuildType, p.Port, maps.Clone(p.Env), p.TestCommand, p.WebhookFilters
	if p.Pipeline != nil {
		b, _ := json.Marshal(p.Pipeline)
		_ = json.Unmarshal(b, &next.Pipeline)
	}
	if next.RootDir == "" {
		next.RootDir = "."
	}
	if next.Branch == "" && next.SourceArchiveID == "" {
		next.Branch = "main"
	}
	if err := a.persistProjectIntent(ctx, &next, dispatch); err != nil {
		if errors.Is(err, errDuplicatePromotion) {
			return next, nil
		}
		return next, err
	}
	if err := a.queueProject(next); err != nil {
		_ = a.failProjectIntent(next, "queue_full")
		return next, err
	}
	return next, nil
}

func (a *Server) queueProject(next Record) error {
	key := "project:" + next.ProjectID
	if next.EnvironmentID != "" {
		key += ":" + next.EnvironmentID
	}
	if a.deployments.Enqueue(key, next.ID, a.buildProject) {
		return nil
	}
	return fmt.Errorf("project deployment queue full")
}

func (a *Server) buildProject(id string) {
	job, err := a.store.Get(id)
	if err != nil {
		return
	}
	intent, err := a.startProjectIntent(job)
	if err != nil {
		return
	}
	defer a.releaseProjectLock(intent)
	if intent.State == "running" {
		if artifact, err := a.loadDeploymentArtifact(intent); err == nil {
			logger := a.newDeploymentLog(id, "", "")
			defer logger.Flush()
			a.runPostHooks(context.Background(), job, intent, artifact.Manifest.Outputs, logger)
		}
		return
	}
	nodeID, placementErr := a.preferredDeploymentNode(intent)
	if intent.Trigger == "canary" && (nodeID != "" || len(job.ComposeConfig) != 0) {
		_ = a.failProjectIntent(job, "canary_requires_local_standard")
		return
	}
	if placementErr != nil {
		_ = a.failProjectIntent(job, "placement_unavailable")
		return
	}
	if nodeID != "" {
		a.buildRemoteProject(job, intent, nodeID)
		return
	}
	if len(job.ComposeConfig) > 0 {
		a.buildComposeProject(job, intent)
		return
	}
	p := job
	p.ID, p.Kind = job.ProjectID, "projects"
	logger := a.newDeploymentLog(id, "", job.GitToken)
	defer logger.Flush()
	var containers []Record
	var revisions []string
	var project Record
	code := "build_failed"
	sealed := false
	defer func() {
		if err == nil {
			return
		}
		fmt.Fprintf(logger, "Project deployment failed: %v\n", err)
		a.logPreviousDeployment(logger, intent.EnvironmentID, job.ID)
		for _, revision := range revisions {
			d, _ := a.store.Get(revision)
			if d.Container != "" {
				command("", nil, "docker", "rm", "-f", d.Container)
			}
			if d.StaticDir != "" && d.RedeployOf == "" && !sealed {
				os.RemoveAll(d.StaticDir)
			}
			a.store.Update(revision, func(r *Record) { r.Status = "failed" })
		}
		now := time.Now().UTC()
		if updateErr := a.failProjectIntent(job, code); updateErr == nil && job.PreviewID == "" && job.EnvironmentID == "" && project.ID != "" {
			go a.dispatchNotification(project, deployFailed, now)
		}
		if job.PreviewID != "" {
			if preview, e := a.store.Get(job.PreviewID); e != nil {
				for _, revision := range revisions {
					d, e := a.store.Get(revision)
					if e == nil {
						a.store.Delete(d)
					}
				}
				a.store.Delete(job)
			} else if preview.Active == "" {
				a.store.Update(preview.ID, func(r *Record) { r.Status = "failed" })
			}
		}
	}()
	if job.PreviewID != "" {
		if _, e := a.store.Get(job.PreviewID); e != nil {
			err = fmt.Errorf("preview no longer exists")
			return
		}
	}
	if project, err = a.store.Get(p.ID); err != nil || project.Owner != p.Owner {
		project = Record{}
		err = fmt.Errorf("project no longer exists")
		return
	}
	checkout, commit := "", job.Commit
	var plan []pipelineCandidate
	var artifacts []Record
	var artifact store.BuildArtifact
	timer := a.deploymentTimer(job, logger)
	path := "standard"
	if intent.ArtifactID != nil {
		path += "/sealed"
		timer.start(stageArtifact)
		artifact, artifacts, err = a.rollbackArtifact(intent, job)
		if err != nil {
			code = "artifact_missing"
			return
		}
		sealed = true
		for _, d := range artifacts {
			c, e := a.store.Get(d.AppID)
			if e != nil {
				err = e
				return
			}
			c.Env = maps.Clone(job.Env)
			c.EnvironmentLimits = job.EnvironmentLimits
			revisions = append(revisions, d.ID)
			containers = append(containers, c)
		}
	} else if job.RedeployOf != "" {
		path += "/redeploy"
		timer.start(stageArtifact)
		source, e := a.store.Get(job.RedeployOf)
		if e != nil {
			err = e
			return
		}
		artifact, artifacts, err = a.rollbackArtifact(intent, source)
		if err != nil {
			if errors.Is(err, errArtifactMissing) {
				code = "artifact_missing"
			}
			return
		}
		commit = artifact.SourceRevision
		for _, d := range artifacts {
			port := d.Port
			if p.Port != 0 {
				port = p.Port
			}
			plan = append(plan, pipelineCandidate{RootDir: d.RootDir, BuildType: d.BuildType, Port: port, Pipeline: d.Pipeline})
		}
		fmt.Fprintf(logger, "Redeploying project release %.8s without rebuilding\n", source.ID)
	} else {
		path += "/build"
		timer.start(stageSource)
		checkout = filepath.Join(a.data, "builds", id)
		if err = os.MkdirAll(filepath.Dir(checkout), 0700); err != nil {
			return
		}
		defer os.RemoveAll(checkout)
		if err = a.clone(p, checkout, logger); err != nil {
			code = "source_unavailable"
			return
		}
		commit, err = a.sourceRevision(p, checkout)
		if err != nil {
			code = "source_unavailable"
			return
		}
		plan, err = projectCandidates(checkout, p)
		if err != nil {
			return
		}
		if err = os.RemoveAll(filepath.Join(checkout, ".git")); err != nil {
			return
		}
	}
	if !sealed {
		if job.RedeployOf != "" {
			timer.start(stagePrepare)
		} else {
			timer.start(stageBuild)
		}
	}
	a.store.Update(id, func(r *Record) { r.Commit = commit })
	fmt.Fprintf(logger, "Detected %d container(s); building one project deployment at %s\n", len(plan), commit)
	existing := a.store.List("apps", p.Owner)
	skippedReadiness := false
	var outputs []store.ArtifactOutput
	if sealed {
		outputs = artifact.Manifest.Outputs
	}
	for i, candidate := range plan {
		c := Record{ID: randomID(), Kind: "apps", Owner: p.Owner, Parent: p.ID, ProjectID: p.ID, Name: p.Name, Created: time.Now().UTC()}
		if candidate.RootDir != "." {
			c.Name = filepath.ToSlash(candidate.RootDir)
		}
		for _, old := range existing {
			if old.ProjectID == p.ID && old.EnvironmentID == job.EnvironmentID && filepath.Clean(old.RootDir) == filepath.Clean(candidate.RootDir) {
				c.ID, c.Created = old.ID, old.Created
				break
			}
		}
		c.RootDir, c.BuildType, c.Port, c.Env, c.TestCommand = candidate.RootDir, candidate.BuildType, candidate.Port, maps.Clone(p.Env), p.TestCommand
		c.Pipeline = candidate.Pipeline
		c.EnvironmentID, c.BuildEnv, c.EnvironmentLimits = job.EnvironmentID, job.BuildEnv, job.EnvironmentLimits
		c.PreviewID = job.PreviewID
		c.ReleaseID = id
		if _, e := a.store.Get(c.ID); e != nil && job.PreviewID == "" {
			if err = a.store.Save(c); err != nil {
				return
			}
		}
		d := Record{ID: randomID(), Kind: "deployments", Owner: p.Owner, Parent: c.ID, AppID: c.ID, ProjectID: p.ID, ReleaseID: id, Status: "queued", Created: time.Now().UTC(), RootDir: c.RootDir, BuildType: c.BuildType, Port: c.Port, Name: c.Name, NoCache: job.NoCache}
		d.Pipeline = c.Pipeline
		d.PreviewID = job.PreviewID
		d.EnvironmentID = job.EnvironmentID
		if job.RedeployOf != "" {
			source := artifacts[i]
			d.RedeployOf, d.Image, d.StaticDir, d.Commit = source.ID, source.Image, source.StaticDir, source.Commit
		}
		if err = a.store.Tx(func(tx *store.Tx) error {
			if err := tx.Save(d); err != nil {
				return err
			}
			if candidate.CheckStaticOutput {
				return nil
			}
			return writeOutput(tx, d, "starting", nil)
		}); err != nil {
			return
		}
		revisions = append(revisions, d.ID)
		containers = append(containers, c)
		a.store.Update(id, func(r *Record) { r.ContainerReleases = append([]string(nil), revisions...) })
		fmt.Fprintf(logger, "\n--- Container %s · %s · :%d ---\n", c.Name, c.BuildType, c.Port)
		logger.Flush()
		if err = a.buildContainer(c, d.ID, checkout, commit, true, candidate.CheckStaticOutput); err != nil {
			if errors.Is(err, errUnhealthy) {
				code = "unhealthy"
			}
			return
		}
		built, e := a.store.Get(d.ID)
		if e != nil || built.Status != "prepared" {
			err = fmt.Errorf("container %s did not prepare an artifact", c.Name)
			return
		}
		output := store.ArtifactOutput{LogicalKey: logicalOutputKey(built.RootDir), RootDir: built.RootDir, BuildType: built.BuildType, Port: built.Port, Kind: "container"}
		switch {
		case job.RedeployOf != "":
			output = artifact.Manifest.Outputs[i]
		case built.StaticDir != "":
			output.Kind = "static"
			output.StaticDigest, err = staticDigest(built.StaticDir)
		default:
			output.ImageID, err = localImageID(built.Image)
		}
		if err != nil {
			return
		}
		outputs = append(outputs, output)
		if err = a.observeOutput(built, "starting", &output); err != nil {
			return
		}
	}
	if job.RedeployOf == "" && !sealed {
		if err = a.sealProjectArtifact(job, commit, outputs); err != nil {
			return
		}
		sealed = true
	}
	if intent.Trigger == "canary" {
		path += "/canary"
	}
	if len(outputs) > 0 && !slices.ContainsFunc(outputs, func(output store.ArtifactOutput) bool { return output.Kind != "static" }) {
		timer.start(stageStatic)
	} else {
		timer.start(stageStartup)
	}
	if err = a.runBlockingHooks(context.Background(), job, intent, outputs); err != nil {
		code = "hook_failed"
		return
	}
	for i, id := range revisions {
		d, loadErr := a.store.Get(id)
		if loadErr != nil {
			err = loadErr
			return
		}
		c := containers[i]
		c.EnvironmentTarget, c.EnvironmentSecrets, c.EnvironmentBindings = job.EnvironmentTarget, job.EnvironmentSecrets, job.EnvironmentBindings
		c.Pipeline, c.Port = d.Pipeline, d.Port
		out := a.newDeploymentLog(id, job.ID, "")
		defer out.Flush()
		if d.StaticDir != "" {
			err = a.activate(c, id)
		} else {
			err = a.startRelease(c, id, outputs[i].ImageID, d.Network, out)
		}
		if err != nil {
			fmt.Fprintf(out, "Container failed: %v\n", err)
			if checkout != "" && len(revisions) == 1 && job.PreviewID == "" && d.StaticDir == "" {
				a.logStaticOutputOnRuntimeFailure(checkout, d, out)
			}
			code = "unhealthy"
			return
		}
		d, err = a.store.Get(id)
		if err != nil {
			return
		}
		if err = a.observeOutput(d, "ready", &outputs[i]); err != nil {
			return
		}
		if d.StaticDir == "" && readinessDisabled(d) {
			fmt.Fprintln(out, "Readiness check disabled; container started")
			skippedReadiness = true
		} else {
			fmt.Fprintln(out, "Container healthy; ready for project activation")
		}
		out.Flush()
	}
	if err = timer.activating(job, timingOutputProfile(path, outputs)); err != nil {
		return
	}
	if job.PreviewID != "" {
		err = a.activatePreview(job, revisions)
	} else if intent.Trigger == "canary" {
		err = a.stageCanary(job, revisions)
	} else {
		err = a.activateProject(p.ID, id, containers, revisions)
	}
	if err == nil {
		a.runPostHooks(context.Background(), job, intent, outputs, logger)
		if intent.Trigger == "canary" {
			fmt.Fprintln(logger, "Canary release ready; stable remains active")
			return
		}
		if skippedReadiness {
			fmt.Fprintln(logger, "Project deployment activated (readiness checks skipped); all containers switched together")
		} else {
			fmt.Fprintln(logger, "Project deployment healthy; all containers switched together")
		}
		if job.PreviewID == "" && job.EnvironmentID == "" {
			go a.dispatchNotification(project, deploySucceeded, time.Now().UTC())
		}
	}
}

func (a *Server) activateProject(projectID, releaseID string, containers []Record, revisions []string) (err error) {
	return a.activateProjectRelease(projectID, releaseID, containers, revisions, "")
}

func (a *Server) activateProjectRelease(projectID, releaseID string, containers []Record, revisions []string, canaryActor string) (err error) {
	defer func() {
		if err == nil {
			if job, e := a.store.Get(releaseID); e == nil && job.PreviewID == "" {
				a.maintenanceAfterActivate(projectID, job.EnvironmentID)
			}
		}
	}()
	state := a.projectSleepState(projectID)
	state.mu.Lock()
	defer state.mu.Unlock()
	var retired []Record
	currentRuntimes := map[string]bool{}
	err = a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.Get(projectID)
		if err != nil {
			return err
		}
		job, err := tx.Get(releaseID)
		if err != nil {
			return err
		}
		if canaryActor != "" {
			if err := a.prepareCanaryPromotion(tx, job, canaryActor); err != nil {
				return err
			}
		}
		var changes []Record
		if len(containers) != len(revisions) {
			return fmt.Errorf("container plan does not match observed outputs")
		}
		wanted := map[string]bool{}
		now := time.Now().UTC()
		for i, c := range containers {
			wanted[c.ID] = true
			d, e := tx.Get(revisions[i])
			if e != nil {
				return e
			}
			if (d.Status != "ready" && !(canaryActor != "" && d.Status == "running" && !d.MaintenanceStopped)) || d.ReleaseID != releaseID || d.AppID != c.ID {
				return fmt.Errorf("container is not ready")
			}
			if canaryActor != "" {
				c, e = tx.Get(c.ID)
				if e != nil {
					return e
				}
			}
			c.Port, c.BuildType, c.Pipeline = d.Port, d.BuildType, d.Pipeline
			d.Status, d.Finished, c.Active = "running", &now, d.ID
			currentRuntimes[d.Container] = true
			changes = append(changes, c, d)
		}
		apps, err := tx.List("apps", p.Owner)
		if err != nil {
			return err
		}
		for _, old := range apps {
			if old.ProjectID != projectID || old.EnvironmentID != job.EnvironmentID {
				continue
			}
			if old.Active != "" {
				d, e := tx.Get(old.Active)
				if e == nil {
					d.Status = "superseded"
					changes = append(changes, d)
					retired = append(retired, d)
				}
			}
			if !wanted[old.ID] {
				old.Active = ""
				changes = append(changes, old)
			}
		}
		previousID := p.Active
		if job.EnvironmentID != "" {
			active, err := tx.ActiveDeployment(job.EnvironmentID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			previousID = active.ID
		}
		if previousID != "" {
			previous, e := tx.Get(previousID)
			if e == nil && previous.Kind == "releases" {
				previous.Status = "superseded"
				changes = append(changes, previous)
			}
		}
		job.Status, job.Finished = "running", &now
		changes = append(changes, job)
		if job.EnvironmentID == "" {
			p.Active, p.Sleeping, p.UptimeSince = releaseID, false, now.UnixMilli()
			changes = append(changes, p)
			if err = closeUptimeIncident(tx, p.ID, p.UptimeSince); err != nil {
				return err
			}
		}
		for _, record := range changes {
			if err = tx.Save(record); err != nil {
				return err
			}
		}
		if job.EnvironmentID == "" {
			if err := bindPendingProjectRoutes(tx, p, containers); err != nil {
				return err
			}
		}
		return activateProjectIntent(tx, job)
	})
	if err != nil {
		return err
	}
	a.publishActivity("", a.auditScope(scopeProject, projectID))
	a.projectActivity(projectID)
	a.refresh()
	for _, d := range retired {
		if d.RemoteRuntime != "" {
			a.retireRemoteDeployment(d.ReleaseID)
			continue
		}
		if d.Container != "" && !currentRuntimes[d.Container] {
			command("", nil, "docker", "rm", "-f", d.Container)
		}
	}
	return nil
}

func (a *Server) projectDeployAPI(w http.ResponseWriter, r *http.Request, p Record, uid, action string) {
	var options struct {
		NoCache      bool   `json:"no_cache"`
		DeploymentID string `json:"deployment_id"`
	}
	if err := decode(w, r, &options); err != nil && err != io.EOF {
		fail(w, 400, "invalid deployment options")
		return
	}
	next := Record{NoCache: options.NoCache}
	if action == "redeploy" {
		id := options.DeploymentID
		if id == "" {
			id = p.Active
		}
		source, err := a.store.Get(id)
		if err != nil || source.Kind != "releases" || source.Owner != p.Owner || source.ProjectID != p.ID {
			fail(w, 404, "project release not found")
			return
		}
		if source.PreviewID != "" || source.EnvironmentID != "" {
			fail(w, 409, "use the release's environment to redeploy it")
			return
		}
		if source.Status != "running" && source.Status != "superseded" {
			fail(w, 409, "only successful project releases can be redeployed")
			return
		}
		next.RedeployOf, next.Commit = source.ID, source.Commit
	}
	d, err := a.enqueueProjectWith(r.Context(), p, next, projectDispatch{actor: uid, trigger: map[string]string{"deploy": "manual", "redeploy": "redeploy"}[action]})
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	reply(w, 202, publicRecord(d))
}

func (a *Server) containerRecord(c Record) apiRecord {
	result := publicRecord(c)
	if c.Active != "" {
		if d, err := a.store.Get(c.Active); err == nil {
			result.Status, result.Container, result.Image, result.Commit, result.ReleaseID = d.Status, d.Container, d.Image, d.Commit, d.ReleaseID
		}
	}
	// Configuration belongs to the project, not to this read-only runtime view.
	result.Env, result.TestCommand, result.AutoDeploy = nil, "", false
	return result
}

func (a *Server) containerLogs(w http.ResponseWriter, r *http.Request, c Record) {
	text, err := a.containerLogText(r.Context(), c)
	if err != nil {
		fail(w, 502, "runtime logs unavailable")
		return
	}
	reply(w, 200, map[string]string{"log": text})
}
func (a *Server) containerLogText(parent context.Context, c Record) (string, error) {
	d, err := a.store.Get(c.Active)
	if err != nil {
		return "Container is not deployed yet.", nil
	}
	if d.StaticDir != "" {
		return "Static container: files are served directly; no runtime process logs.", nil
	}
	if d.Container == "" {
		return "No runtime output available.", nil
	}
	if r, err := a.store.Get(d.ReleaseID); err == nil && len(r.EnvironmentBindings) != 0 {
		return "Runtime logs are unavailable for deployments using shared service credentials.", nil
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	output := new(runtimeLogTail)
	cmd := exec.CommandContext(ctx, "docker", "logs", "--tail", "200", d.Container)
	cmd.Stdout, cmd.Stderr = output, output
	err = cmd.Run()
	text := output.text()
	if release, releaseErr := a.store.Get(d.ReleaseID); releaseErr == nil && len(release.EnvironmentSecrets) > 0 {
		if output.truncated {
			return "Logs are unavailable because truncated runtime output cannot be safely redacted.", err
		}
		secrets, secretErr := a.runtimeEnvironmentSecrets(release)
		if secretErr != nil {
			return "Logs are unavailable because a runtime secret cannot be redacted.", nil
		}
		text = deployment.RedactRuntimeValues(text, secrets)
	}
	return boundRuntimeLogText(text), err
}

func (a *Server) protectedRuntimeLogs(d Record) bool {
	r, err := a.store.Get(d.ReleaseID)
	return err == nil && (len(r.EnvironmentSecrets) != 0 || len(r.EnvironmentBindings) != 0)
}
