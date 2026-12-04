package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sammwyy/startship/internal/detect"
	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/store"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
		Main    string
	}
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return false
	}
	if p.Scripts["start"] != "" || detect.ProcfileWeb(dir) != "" {
		return true
	}
	return false
}

// Workspace manifests are not servers; stop descending after finding a runnable root.
type pipelineCandidate struct {
	RootDir   string             `json:"root_dir"`
	BuildType string             `json:"build_type"`
	Port      int                `json:"port"`
	Template  string             `json:"template"`
	Pipeline  *pipeline.Pipeline `json:"pipeline"`
}

func resolvedCandidate(dir, root, kind string, p Record) (pipelineCandidate, error) {
	var resolved pipeline.Pipeline
	var err error
	if p.BuildType != "" && p.BuildType != "auto" && p.Pipeline != nil {
		resolved = *p.Pipeline
	} else {
		resolved, err = pipeline.Resolve(kind, dir)
		if err != nil {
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
	return pipelineCandidate{RootDir: root, BuildType: kind, Port: resolved.Deploy.Port, Template: kind, Pipeline: &resolved}, resolved.Validate()
}

func projectCandidates(checkout string, p Record) ([]pipelineCandidate, error) {
	root, err := checkoutRoot(checkout, p.RootDir)
	if err != nil {
		return nil, err
	}
	if p.BuildType != "" && p.BuildType != "auto" {
		c, err := resolvedCandidate(root, filepath.Clean(p.RootDir), p.BuildType, p)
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
		if !runnable(path, kind) {
			return nil
		}
		rel, _ = filepath.Rel(checkout, path)
		c, err := resolvedCandidate(path, rel, kind, p)
		if err != nil {
			return err
		}
		found = append(found, c)
		return filepath.SkipDir
	})
	if err == nil && len(found) == 0 {
		err = fmt.Errorf("no runnable containers detected; add a Dockerfile, supported server entrypoint, or static index.html")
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
	next.GitURL, next.GitToken, next.Branch = p.GitURL, p.GitToken, p.Branch
	next.GitHub = p.GitHub
	next.SourceArchiveID, next.SourceArchive = p.SourceArchiveID, p.SourceArchive
	next.RootDir, next.BuildType, next.Port, next.Env, next.TestCommand = p.RootDir, p.BuildType, p.Port, maps.Clone(p.Env), p.TestCommand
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
	if err := a.persistProjectIntent(ctx, next, dispatch); err != nil {
		return next, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	key := "project:" + p.ID
	q := a.queues[key]
	if q == nil {
		q = make(chan string, 100)
		a.queues[key] = q
		go func() {
			for id := range q {
				a.buildProject(id)
			}
		}()
	}
	select {
	case q <- next.ID:
		return next, nil
	default:
		_ = a.failProjectIntent(next, "queue_full")
		return next, fmt.Errorf("project deployment queue full")
	}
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
	p := job
	p.ID, p.Kind = job.ProjectID, "projects"
	logger := &logWriter{a: a, id: id, secret: job.GitToken}
	var containers []Record
	var revisions []string
	var project Record
	code := "build_failed"
	sealed := false
	defer func() {
		if err == nil {
			return
		}
		fmt.Fprintf(logger, "Project deployment failed: %v\nPrevious deployment remains active.\n", err)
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
		if updateErr := a.failProjectIntent(job, code); updateErr == nil && job.PreviewID == "" && project.ID != "" {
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
	if job.RedeployOf != "" {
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
	a.store.Update(id, func(r *Record) { r.Commit = commit })
	fmt.Fprintf(logger, "Detected %d container(s); building one project deployment at %s\n", len(plan), commit)
	existing := a.store.List("apps", p.Owner)
	skippedReadiness := false
	var outputs []store.ArtifactOutput
	for i, candidate := range plan {
		c := Record{ID: randomID(), Kind: "apps", Owner: p.Owner, Parent: p.ID, ProjectID: p.ID, Name: p.Name, Created: time.Now().UTC()}
		if candidate.RootDir != "." {
			c.Name = filepath.ToSlash(candidate.RootDir)
		}
		for _, old := range existing {
			if old.ProjectID == p.ID && filepath.Clean(old.RootDir) == filepath.Clean(candidate.RootDir) {
				c.ID, c.Created = old.ID, old.Created
				break
			}
		}
		c.RootDir, c.BuildType, c.Port, c.Env, c.TestCommand = candidate.RootDir, candidate.BuildType, candidate.Port, maps.Clone(p.Env), p.TestCommand
		c.Pipeline = candidate.Pipeline
		c.ReleaseID = id
		if _, e := a.store.Get(c.ID); e != nil && job.PreviewID == "" {
			if err = a.store.Save(c); err != nil {
				return
			}
		}
		d := Record{ID: randomID(), Kind: "deployments", Owner: p.Owner, Parent: c.ID, AppID: c.ID, ProjectID: p.ID, ReleaseID: id, Status: "queued", Created: time.Now().UTC(), RootDir: c.RootDir, BuildType: c.BuildType, Port: c.Port, Name: c.Name, NoCache: job.NoCache}
		d.Pipeline = c.Pipeline
		d.PreviewID = job.PreviewID
		if job.RedeployOf != "" {
			source := artifacts[i]
			d.RedeployOf, d.Image, d.StaticDir, d.Commit = source.ID, source.Image, source.StaticDir, source.Commit
		}
		if err = a.store.Tx(func(tx *store.Tx) error {
			if err := tx.Save(d); err != nil {
				return err
			}
			return writeOutput(tx, d, "starting", nil)
		}); err != nil {
			return
		}
		revisions = append(revisions, d.ID)
		containers = append(containers, c)
		a.store.Update(id, func(r *Record) { r.ContainerReleases = append([]string(nil), revisions...) })
		fmt.Fprintf(logger, "\n--- Container %s · %s · :%d ---\n", c.Name, c.BuildType, c.Port)
		if err = a.buildContainer(c, d.ID, checkout, commit); err != nil {
			if errors.Is(err, errUnhealthy) {
				code = "unhealthy"
			}
			return
		}
		built, e := a.store.Get(d.ID)
		if e != nil || built.Status != "ready" {
			err = fmt.Errorf("container %s did not become healthy", c.Name)
			code = "unhealthy"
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
		if err = a.observeOutput(built, "ready", &output); err != nil {
			return
		}
		skippedReadiness = skippedReadiness || built.StaticDir == "" && readinessDisabled(built)
	}
	if job.RedeployOf == "" {
		if err = a.sealProjectArtifact(job, commit, plan, outputs); err != nil {
			return
		}
		sealed = true
	}
	if err = a.store.Tx(func(tx *store.Tx) error {
		return setProjectIntent(tx, id, []string{"starting"}, "activating", "")
	}); err != nil {
		return
	}
	if job.PreviewID != "" {
		err = a.activatePreview(job, revisions)
	} else {
		err = a.activateProject(p.ID, id, containers, revisions)
	}
	if err == nil {
		if skippedReadiness {
			fmt.Fprintln(logger, "Project deployment activated (readiness checks skipped); all containers switched together")
		} else {
			fmt.Fprintln(logger, "Project deployment healthy; all containers switched together")
		}
		if job.PreviewID == "" {
			go a.dispatchNotification(project, deploySucceeded, time.Now().UTC())
		}
	}
}

func (a *Server) activateProject(projectID, releaseID string, containers []Record, revisions []string) error {
	state := a.projectSleepState(projectID)
	state.mu.Lock()
	defer state.mu.Unlock()
	var retired []Record
	err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.Get(projectID)
		if err != nil {
			return err
		}
		job, err := tx.Get(releaseID)
		if err != nil {
			return err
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
			if d.Status != "ready" || d.ReleaseID != releaseID || d.AppID != c.ID {
				return fmt.Errorf("container is not ready")
			}
			d.Status, d.Finished, c.Active = "running", &now, d.ID
			changes = append(changes, c, d)
		}
		apps, err := tx.List("apps", p.Owner)
		if err != nil {
			return err
		}
		for _, old := range apps {
			if old.ProjectID != projectID {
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
		if p.Active != "" {
			previous, e := tx.Get(p.Active)
			if e == nil && previous.Kind == "releases" {
				previous.Status = "superseded"
				changes = append(changes, previous)
			}
		}
		p.Active, job.Status, job.Finished = releaseID, "running", &now
		p.Sleeping = false
		p.UptimeSince = now.UnixMilli()
		changes = append(changes, p, job)
		if err = closeUptimeIncident(tx, p.ID, p.UptimeSince); err != nil {
			return err
		}
		for _, record := range changes {
			if err = tx.Save(record); err != nil {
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
		if d.Container != "" {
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
		if source.PreviewID != "" {
			fail(w, 409, "preview releases cannot be redeployed")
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
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", "logs", "--tail", "200", d.Container).CombinedOutput()
	return string(output), err
}
