package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/server/deployment"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

type commandTail struct{ text string }

func (t *commandTail) Write(b []byte) (int, error) {
	t.text += string(b)
	if len(t.text) > 2048 {
		t.text = t.text[len(t.text)-2048:]
	}
	return len(b), nil
}

func command(dir string, out io.Writer, name string, args ...string) error {
	return commandEnv(dir, out, nil, name, args...)
}
func commandEnv(dir string, out io.Writer, env []string, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	return commandContext(ctx, dir, out, env, name, args...)
}
func commandContext(ctx context.Context, dir string, out io.Writer, env []string, name string, args ...string) error {
	c := exec.CommandContext(ctx, name, args...)
	c.Dir = dir
	c.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	if out == nil {
		out = io.Discard
	}
	tail := &commandTail{}
	c.Stdout = out
	c.Stderr = io.MultiWriter(out, tail)
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.Join(strings.Fields(tail.text), " "))
	}
	return nil
}
func (a *Server) clone(app Record, dir string, out io.Writer) error {
	if app.SourceArchiveID != "" {
		return a.unpackSourceArchive(app.SourceArchiveID, dir)
	}
	if app.GitHub != nil {
		return a.cloneGitHub(app, dir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	return a.cloneGit(ctx, app, dir, out)
}
func (a *Server) cloneGit(ctx context.Context, app Record, dir string, out io.Writer) error {
	raw := app.GitURL
	conn, e := a.gitSourceConnection(raw)
	if e != nil {
		return e
	}
	if app.GitToken != "" {
		u, e := url.Parse(raw)
		if e != nil {
			return e
		}
		if u.Scheme != "https" {
			return fmt.Errorf("tokens require HTTPS")
		}
		u.User = url.UserPassword("x-access-token", app.GitToken)
		raw = u.String()
	}
	args := append(conn.args(), "clone", "--depth", "1", "--branch", app.Branch, "--", raw, dir)
	if !a.platformPolicies().GitSource.AllowLocal {
		args = append([]string{"-c", "protocol.file.allow=never"}, args...)
	}
	return commandContext(ctx, "", out, conn.env, "git", args...)
}
func (a *Server) enqueueDeployment(app Record, d Record) (Record, error) {
	if d.RedeployOf == "" {
		if _, e := a.projectSource(app); e != nil {
			return Record{}, e
		}
	}
	d.ID, d.Kind, d.Owner, d.Parent, d.AppID, d.Status, d.Created = randomID(), "deployments", app.Owner, app.ID, app.ID, "queued", time.Now()
	if e := a.store.Save(d); e != nil {
		return d, e
	}
	if a.deployments.Enqueue(app.ID, d.ID, func(id string) { a.build(app.ID, id) }) {
		return d, nil
	}
	a.store.Update(d.ID, func(r *Record) { r.Status = "failed"; r.Log = "deployment queue full" })
	return d, fmt.Errorf("deployment queue full")
}
func checkoutRoot(dir, rootDir string) (string, error) {
	checkout, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(filepath.Join(dir, rootDir))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(checkout, root)
	if err != nil || !safeRoot(rel) {
		return "", fmt.Errorf("root directory escapes repository")
	}
	return root, nil
}

func (a *Server) status(id, status string) error {
	return a.store.Tx(func(tx *store.Tx) error {
		d, err := tx.Get(id)
		if err != nil {
			return err
		}
		if d.ReleaseID != "" {
			release, err := tx.Get(d.ReleaseID)
			if err != nil {
				return err
			}
			from := map[string][]string{"testing": {"building"}, "starting": {"building", "testing"}}[status]
			for _, state := range from {
				if release.Status == state {
					if err := deployment.TransitionIntent(tx, release.ID, from, status, ""); err != nil {
						return err
					}
					break
				}
			}
		}
		d.Status = status
		return tx.Save(d)
	})
}
func (a *Server) build(appID, id string) {
	app, e := a.store.Get(appID)
	if e != nil {
		return
	}
	a.buildContainer(app, id, "", "", false, false)
}
func (a *Server) buildContainer(app Record, id, checkout, commit string, prepareOnly, checkStaticOutput bool) (e error) {
	d, err := a.store.Get(id)
	if err != nil {
		return err
	}
	logger := a.newDeploymentLog(id, d.ReleaseID, app.GitToken)
	defer logger.Flush()
	defer func() {
		if e != nil {
			a.store.Update(id, func(r *Record) { r.Status = "failed"; now := time.Now(); r.Finished = &now })
		}
		if d.ReleaseID == "" {
			a.logDeploymentResult(logger, app, e)
		} else if e != nil {
			fmt.Fprintf(logger, "Container failed: %v\n", e)
		} else if prepareOnly {
			fmt.Fprintln(logger, "Container artifact prepared")
		} else if d.StaticDir == "" && readinessDisabled(app) && !app.Pipeline.Deploy.Static {
			fmt.Fprintln(logger, "Readiness check disabled; container started")
		} else {
			fmt.Fprintln(logger, "Container healthy; ready for project activation")
		}
	}()
	if d.RedeployOf != "" {
		app.Pipeline = d.Pipeline
		fmt.Fprintf(logger, "Redeploying release %s (no clone, build or tests)\n", d.RedeployOf)
		if e = releaseAvailable(d); e != nil {
			return
		}
		network := projectRuntimeNetwork(app)
		if e = ensureNetwork(network, logger); e != nil {
			return
		}
		a.store.Update(id, func(r *Record) { r.Network = network })
		if prepareOnly {
			return a.status(id, "prepared")
		}
		if d.StaticDir != "" {
			if e = a.status(id, "starting"); e != nil {
				return
			}
			e = a.activate(app, id)
		} else {
			e = a.startRelease(app, id, d.Image, network, logger)
		}
		return
	}
	groups, err := a.deploymentGroupValues(app)
	if err != nil {
		return err
	}
	app.BuildEnv = mergeGroupBuild(groups, app.BuildEnv)
	logger.SetRedactions(groups.Redactions())
	if e = a.status(id, "building"); e != nil {
		return
	}
	source, sourceErr := a.projectSource(app)
	if sourceErr != nil {
		e = sourceErr
		return
	}
	logger.SetSecret(source.GitToken)
	if source.GitHub != nil && checkout == "" {
		source.Commit = app.Commit
	}
	network := projectRuntimeNetwork(app)
	if e = ensureNetwork(network, logger); e != nil {
		return
	}
	a.store.Update(id, func(r *Record) { r.Network = network })
	dir := checkout
	if dir == "" {
		dir = filepath.Join(a.data, "builds", id)
		if e = os.MkdirAll(filepath.Dir(dir), 0700); e != nil {
			return
		}
		defer os.RemoveAll(dir)
		if e = a.clone(source, dir, logger); e != nil {
			return
		}
		commit, e = a.sourceRevision(source, dir)
		if e != nil {
			return
		}
		if e = os.RemoveAll(filepath.Join(dir, ".git")); e != nil {
			return
		}
	}
	a.store.Update(id, func(r *Record) { r.Commit = commit })
	var root string
	root, e = checkoutRoot(dir, app.RootDir)
	if e != nil {
		return
	}
	p := app.Pipeline
	if checkout == "" {
		kind := app.BuildType
		if kind == "" || kind == "auto" {
			kind = pipeline.DetectTemplate(root)
		}
		repository, err := pipeline.ReadNative(dir)
		if err != nil {
			return err
		}
		native := pipeline.NativeSettings(repository, app.RootDir)
		if root != dir {
			local, err := pipeline.ReadNative(root)
			if err != nil {
				return err
			}
			if native == nil {
				native = pipeline.Settings{}
			}
			maps.Copy(native, pipeline.NativeSettings(local, "."))
		}
		external := pipeline.ReadExternal(root)
		if p == nil || len(external) != 0 || len(native) != 0 {
			candidate, err := declarativeCandidate(root, app.RootDir, kind, app, external, native)
			if err != nil {
				return err
			}
			p = candidate.Pipeline
		}
	}
	if p == nil {
		e = fmt.Errorf("pipeline configuration unavailable")
		return
	}
	if e = p.Validate(); e != nil {
		return
	}
	app.Pipeline, app.Port = p, p.Deploy.Port
	a.store.Update(id, func(r *Record) { r.Pipeline = p; r.Port = app.Port })
	engine := externalEngine(p)
	buildLabel := p.Build.Image
	if engine {
		buildLabel = p.Build.Engine
	}
	fmt.Fprintf(logger, "==> 1/3 Build (%s)\n", buildLabel)
	image := "startship/" + app.ID + ":" + id
	dockerPath := p.Build.Dockerfile
	generated := !engine && dockerPath == ""
	staticDirect := !engine && p.Deploy.Static && len(p.BuildSteps()) == 0 && len(p.Test.Commands) == 0 && generated
	if engine {
		var inputs map[string]string
		if len(groups.Build) > 0 {
			inputs = app.BuildEnv
		}
		if e = buildEngineWithInputs(root, logger, app.ProjectID, image, p, d.NoCache, inputs); e != nil {
			return
		}
		a.store.Update(id, func(r *Record) { r.Image = image })
	} else if !staticDirect {
		if generated {
			var content string
			content, e = p.Dockerfile()
			if e != nil {
				return
			}
			if len(groups.Build) > 0 {
				content = declareBuildInputs(content, app.BuildEnv)
			}
			dockerPath = "Dockerfile.startship"
			if e = os.WriteFile(filepath.Join(root, dockerPath), []byte(content), 0600); e != nil {
				return
			}
			defer os.Remove(filepath.Join(root, dockerPath))
		}
		target := ""
		if generated {
			target = "build"
		}
		if e = buildImage(root, logger, app.ProjectID, image, imageBuild{Dockerfile: dockerPath, NoCache: d.NoCache, Target: target, Args: app.BuildEnv}); e != nil {
			return
		}
		a.store.Update(id, func(r *Record) { r.Image = image })
	}
	fmt.Fprintln(logger, "==> 2/3 Test")
	if len(p.Test.Commands) > 0 {
		if e = a.status(id, "testing"); e != nil {
			return
		}
		if generated {
			if e = buildImage(root, logger, app.ProjectID, image, imageBuild{Dockerfile: dockerPath, Target: "test", Args: app.BuildEnv}); e != nil {
				return
			}
		}
		testApp := app
		testApp.Env = declarativeRuntimeEnv(withGroupRuntime(app, groups))
		args, _ := a.projectRunArgs(testApp, network, true)
		testImage := image
		if engine && p.Test.Image != "" {
			testImage = image + "-test"
			defer command("", nil, "docker", "image", "rm", "-f", testImage)
			if e = engineStageImage(root, logger, app.ProjectID, image, testImage, p.Test.Image, ".", p); e != nil {
				return
			}
		}
		testCommand := "set -e\n" + strings.Join(p.Test.Commands, "\n")
		if engine {
			args = append(args, engineCommand(p, testImage, testCommand, p.Test.Image != "")...)
		} else {
			args = append(args, image, "sh", "-c", testCommand)
		}
		testContainer := "startship-test-" + id
		args = append(createArgs(args)[:1], append([]string{"--name", testContainer}, createArgs(args)[1:]...)...)
		if e = command("", logger, "docker", args...); e != nil {
			return
		}
		if app.EnvironmentID == "" && app.PreviewID == "" {
			e = a.joinWorkload(workload{Container: testContainer, Preview: true}, a.endpointJoins(Endpoint{"project", app.ProjectID}))
		}
		if e != nil {
			command("", nil, "docker", "rm", "-f", testContainer)
			return
		}
		var output strings.Builder
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		c := exec.CommandContext(ctx, "docker", "start", "-a", testContainer)
		c.Stdout = io.MultiWriter(logger, &output)
		c.Stderr = c.Stdout
		runErr := c.Run()
		cancel()
		code := 0
		if runErr != nil {
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) {
				e = runErr
				return
			}
			code = exit.ExitCode()
		}
		if code != p.Test.ExpectExitCode {
			e = fmt.Errorf("test expected exit code %d, got %d", p.Test.ExpectExitCode, code)
			return
		}
		if !strings.Contains(output.String(), p.Test.ExpectOutput) {
			e = fmt.Errorf("test expected output containing %q, got %q", p.Test.ExpectOutput, output.String())
			return
		}
	}
	extractedStatic := ""
	if checkStaticOutput {
		extract := filepath.Join(a.data, "builds", id+"-static-detect")
		defer os.RemoveAll(extract)
		var artifact string
		artifact, e = detectStaticArtifact(root, extract, image, "startship-artifact-"+id)
		if e != nil {
			return
		}
		p.Deploy.Static = true
		p.Deploy.Artifact = artifact
		p.Deploy.Command = ""
		extractedStatic = filepath.Join(extract, artifact)
		app.Pipeline = p
		if e = a.store.Update(id, func(r *Record) { r.Pipeline = p }); e != nil {
			return
		}
		fmt.Fprintf(logger, "Detected static site in %s/\n", artifact)
	}
	if p.Deploy.Static {
		artifact := p.Deploy.Artifact
		if artifact == "" {
			artifact = "."
		}
		src := filepath.Join(root, artifact)
		if staticDirect {
			if _, e = checkoutRoot(root, artifact); e != nil {
				return
			}
		}
		if extractedStatic != "" {
			src = extractedStatic
		} else if !staticDirect {
			extract := filepath.Join(a.data, "builds", id+"-artifact")
			if e = os.MkdirAll(extract, 0700); e != nil {
				return
			}
			defer os.RemoveAll(extract)
			name := "startship-artifact-" + id
			if e = command("", logger, "docker", "create", "--name", name, image, "sh"); e != nil {
				return
			}
			defer command("", nil, "docker", "rm", "-f", name)
			appDir := "/app"
			if engine {
				appDir = engineAppDir(p)
			}
			if e = command("", logger, "docker", "cp", name+":"+filepath.Join(appDir, artifact)+"/.", extract); e != nil {
				return
			}
			src = extract
		}
		dest := filepath.Join(a.data, "static", id)
		if e = copyStatic(src, dest); e != nil {
			return
		}
		a.store.Update(id, func(r *Record) { r.StaticDir = dest })
		if prepareOnly {
			return a.status(id, "prepared")
		}
		if e = a.status(id, "starting"); e != nil {
			return
		}
		e = a.activate(app, id)
		return
	}
	if generated {
		var inputs map[string]string
		if len(groups.Build) > 0 {
			inputs = app.BuildEnv
		}
		if e = buildImage(root, logger, app.ProjectID, image, imageBuild{Dockerfile: dockerPath, Target: "final", Args: inputs}); e != nil {
			return
		}
	}
	if engine && p.Deploy.Image != "" {
		final := image + "-runtime"
		if e = engineStageImage(root, logger, app.ProjectID, image, final, p.Deploy.Image, p.Deploy.Artifact, p); e != nil {
			return
		}
		image = final
		a.store.Update(id, func(r *Record) { r.Image = image })
	}
	if prepareOnly {
		return a.status(id, "prepared")
	}
	e = a.startRelease(app, id, image, network, logger)
	return
}

func releaseAvailable(d Record) error {
	if d.StaticDir != "" {
		info, err := os.Stat(d.StaticDir)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("release static directory is gone; rebuild the app")
		}
		return nil
	}
	if d.Image == "" || exec.Command("docker", "image", "inspect", d.Image).Run() != nil {
		return fmt.Errorf("release image is gone; rebuild the app")
	}
	return nil
}

func declarativeRuntimeEnv(app Record) map[string]string {
	env := map[string]string{}
	if app.Pipeline != nil {
		maps.Copy(env, app.Pipeline.Deploy.EnvDefaults)
	}
	maps.Copy(env, app.Env)
	if app.Pipeline != nil {
		maps.Copy(env, app.Pipeline.Deploy.Env)
	}
	return env
}

func (a *Server) startRelease(app Record, id, image, network string, logger io.Writer) (e error) {
	values, joins, err := a.environmentRuntime(app)
	if err != nil {
		return err
	}
	groups, err := a.deploymentGroupValues(app)
	if err != nil {
		return err
	}
	if log, ok := logger.(*deployment.LogWriter); ok {
		redactions := groups.Redactions()
		maps.Copy(redactions, values)
		log.SetRedactions(redactions)
	}
	app.Env = declarativeRuntimeEnv(withGroupRuntime(app, groups))
	maps.Copy(app.Env, values)
	if e = a.status(id, "starting"); e != nil {
		return
	}
	container := "startship-" + app.ID + "-" + id
	defer func() {
		if e != nil {
			command("", logger, "docker", "rm", "-f", container)
		}
	}()
	args, hasVolumes := a.projectRunArgs(app, network, false)
	args = append(args, "--name", container)
	if externalEngine(app.Pipeline) && app.Pipeline.Deploy.Command != "" {
		args = append(args, engineCommand(app.Pipeline, image, "exec "+app.Pipeline.Deploy.Command, app.Pipeline.Deploy.Image != "")...)
	} else if app.Pipeline != nil && app.Pipeline.Build.Dockerfile != "" && app.Pipeline.Deploy.CommandOverride && app.Pipeline.Deploy.Command != "" {
		args = append(args, "--entrypoint", "sh", image, "-c", app.Pipeline.Deploy.Command)
	} else {
		args = append(args, image)
	}
	if e = command("", logger, "docker", createArgs(args)...); e != nil {
		return
	}
	if hasVolumes {
		if e = prepareVolumeOwnership(a.serviceDocker, container, managedVolumePrefix); e != nil {
			return
		}
	}
	if app.EnvironmentID == "" && app.PreviewID == "" {
		if e = a.joinWorkload(a.projectWorkload(app.ProjectID, app.ID, container, false), a.endpointJoins(Endpoint{"project", app.ProjectID})); e != nil {
			return
		}
	}
	if e = a.joinWorkload(workload{Container: container}, joins); e != nil {
		return
	}
	if e = command("", logger, "docker", "start", container); e != nil {
		return
	}
	var ip string
	ip, e = containerIP(container, network)
	if e != nil {
		logFailedRuntime(logger, container)
		return fmt.Errorf("%w: %v", errUnhealthy, e)
	}
	if e = probeRelease(app, container, ip, logger); e != nil {
		return fmt.Errorf("%w: %v", errUnhealthy, e)
	}
	a.store.Update(id, func(r *Record) { r.Container = container; r.IP = ip })
	return a.activate(app, id)
}

func projectRuntimeNetwork(app Record) string {
	if app.EnvironmentID != "" {
		return "startship-env-" + app.EnvironmentID
	}
	if app.PreviewID != "" {
		return "startship-env-" + app.PreviewID
	}
	return "startship-" + app.ProjectID
}

func readinessDisabled(app Record) bool {
	return app.Pipeline != nil && app.Pipeline.Deploy.HealthDisabled
}

func probeRelease(app Record, container, ip string, logger io.Writer) (e error) {
	if readinessDisabled(app) {
		return nil
	}
	timeout := 60 * time.Second
	if app.Pipeline != nil && app.Pipeline.Deploy.HealthTimeout > 0 {
		timeout = time.Duration(app.Pipeline.Deploy.HealthTimeout) * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		e = probeOnce(app, ip)
		if e == nil {
			break
		}
		if time.Now().After(deadline) {
			logFailedRuntime(logger, container)
			e = fmt.Errorf("health check timed out after %s on port %d: %w", timeout, app.Port, e)
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	return nil
}

func logFailedRuntime(logger io.Writer, container string) {
	if logger != nil {
		fmt.Fprintln(logger, runtimeFailureLogHeader)
		command("", logger, "docker", "logs", "--tail", "100", container)
	}
}

func probeOnce(app Record, ip string) error {
	address := net.JoinHostPort(ip, fmt.Sprint(app.Port))
	if app.Pipeline != nil && !readinessDisabled(app) && app.Pipeline.Deploy.HealthPath != "" {
		client := http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, err := client.Get("http://" + address + app.Pipeline.Deploy.HealthPath)
		if err != nil {
			return err
		}
		response.Body.Close()
		expected := app.Pipeline.Deploy.ExpectStatus
		if expected == 0 {
			if redirectsToHTTPS(response) {
				return nil
			}
			expected = http.StatusOK
		}
		if response.StatusCode != expected {
			return fmt.Errorf("expected HTTP status %d, got %d", expected, response.StatusCode)
		}
		return nil
	}
	c, err := net.DialTimeout("tcp", address, time.Second)
	if err == nil {
		c.Close()
	}
	return err
}

func redirectsToHTTPS(response *http.Response) bool {
	switch response.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		target, err := response.Location()
		return err == nil && target.Scheme == "https" && target.Hostname() != "" &&
			target.User == nil && target.Path == response.Request.URL.Path &&
			target.RawQuery == response.Request.URL.RawQuery
	}
	return false
}

func (a *Server) logDeploymentResult(out io.Writer, app Record, err error) {
	if err != nil {
		fmt.Fprintf(out, "Deployment failed: %v\n", err)
		return
	}
	var hosts []string
	for _, route := range a.store.List("routes", "") {
		if route.AppID == app.ID {
			hosts = append(hosts, route.Host+route.PathPrefix)
		}
	}
	target := app.Name
	if len(hosts) > 0 {
		target = strings.Join(hosts, ", ")
	}
	if readinessDisabled(app) && !app.Pipeline.Deploy.Static {
		fmt.Fprintf(out, "Deployment activated (readiness check disabled); now serving %s\n", target)
		return
	}
	fmt.Fprintf(out, "Deployment healthy; now serving %s\n", target)
}
func copyStatic(src, dest string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dest, rel), 0700)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("static symlinks are not allowed: %s", rel)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, e := os.Open(p)
		if e != nil {
			return e
		}
		defer in.Close()
		out, e := os.OpenFile(filepath.Join(dest, rel), os.O_CREATE|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, in)
		closeErr := out.Close()
		if e != nil {
			return e
		}
		return closeErr
	})
}
func (a *Server) activate(app Record, id string) (err error) {
	if d, e := a.store.Get(id); e == nil && d.ReleaseID == "" && app.ProjectID != "" && app.PreviewID == "" {
		defer func() {
			if err == nil {
				a.maintenanceAfterActivate(app.ProjectID, app.EnvironmentID)
			}
		}()
	}
	if d, err := a.store.Get(id); err == nil && d.ReleaseID != "" {
		return a.store.Update(id, func(r *Record) { r.Status = "ready"; now := time.Now(); r.Finished = &now })
	}
	a.store.Lock()
	current, e := a.store.Get(app.ID)
	if e != nil {
		a.store.Unlock()
		return e
	}
	oldID := current.Active
	d, _ := a.store.Get(id)
	d.Status = "running"
	now := time.Now()
	d.Finished = &now
	current.Active = id
	tx, e := a.store.DB.Begin()
	if e == nil {
		for _, r := range []Record{d, current} {
			b, _ := json.Marshal(r)
			_, e = tx.Exec("UPDATE records SET body=? WHERE id=?", string(b), r.ID)
			if e != nil {
				break
			}
		}
		if e == nil {
			e = tx.Commit()
		} else {
			tx.Rollback()
		}
	}
	a.store.Unlock()
	if e != nil {
		return e
	}
	a.store.Notify(d, current)
	a.refresh()
	if oldID != "" {
		a.store.Update(oldID, func(r *Record) { r.Status = "superseded" })
		old, _ := a.store.Get(oldID)
		if old.Container != "" {
			command("", nil, "docker", "rm", "-f", old.Container)
		}
	}
	return nil
}
func containerIP(id, network string) (string, error) {
	if network == "" {
		network = "startship"
	}
	b, e := exec.Command("docker", "inspect", "--format", fmt.Sprintf("{{(index .NetworkSettings.Networks %q).IPAddress}}", network), id).Output()
	if e != nil {
		return "", e
	}
	ip := strings.TrimSpace(string(b))
	if net.ParseIP(ip) == nil {
		return "", fmt.Errorf("container has no %s IP", network)
	}
	return ip, nil
}
func (a *Server) removeActive(app Record) {
	d, _ := a.store.Get(app.Active)
	if d.Container != "" {
		command("", nil, "docker", "rm", "-f", d.Container)
	}
}
func (a *Server) restore() []Record {
	if err := a.restoreProjectIntents(); err != nil {
		fmt.Fprintln(os.Stderr, "Restore deployment intents:", err)
	}
	var pending []Record
	for _, d := range a.store.List("deployments", "") {
		switch d.Status {
		case "running":
			if a.skipRuntimeRestore(d) {
				continue
			}
			if d.Container != "" {
				pending = append(pending, d)
			} else if d.ReleaseID != "" && d.StaticDir != "" {
				if info, err := os.Stat(d.StaticDir); err != nil || !info.IsDir() {
					if err := a.updateProjectRuntime(d.ID, "", "missing"); err != nil {
						fmt.Fprintln(os.Stderr, "Restore static output:", err)
					}
				}
			}
		case "queued", "building", "testing", "starting", "ready":
			if err := a.store.Update(d.ID, func(r *Record) {
				r.Status = "failed"
				now := time.Now().UTC()
				r.Finished = &now
				appendDeploymentLog(r, "daemon restarted during deployment\n")
			}); err != nil {
				fmt.Fprintln(os.Stderr, "Restore interrupted deployment:", err)
				continue
			}
			pending = append(pending, d)
		}
	}
	for _, release := range a.store.List("releases", "") {
		interrupted := release.Status == "queued" || release.Status == "building" || release.Status == "testing" || release.Status == "starting" || release.Status == "activating"
		if release.Status == "running" {
			for _, id := range release.ContainerReleases {
				d, err := a.store.Get(id)
				if err != nil || d.Status != "running" {
					interrupted = true
				}
			}
		}
		if interrupted {
			a.store.Update(release.ID, func(r *Record) {
				r.Status = "failed"
				appendDeploymentLog(r, "\nProject deployment interrupted by restart or a missing container\n")
				now := time.Now().UTC()
				r.Finished = &now
			})
		}
	}
	a.refresh()
	return pending
}

func (a *Server) skipRuntimeRestore(d Record) bool {
	if d.MaintenanceStopped {
		return true
	}
	if d.PreviewID != "" {
		p, err := a.store.Get(d.PreviewID)
		return err != nil || p.Sleeping
	}
	p, err := a.store.Get(d.ProjectID)
	return d.EnvironmentID == "" && err == nil && p.Sleeping
}
