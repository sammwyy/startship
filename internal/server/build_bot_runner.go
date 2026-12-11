package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

const buildBotLogBytes = 256 << 10

type buildBotLogger struct {
	store *Store
	run   *Record
	last  time.Time
}

func (l *buildBotLogger) Write(p []byte) (int, error) {
	l.run.Log += string(p)
	if len(l.run.Log) > buildBotLogBytes {
		l.run.Log = l.run.Log[len(l.run.Log)-buildBotLogBytes:]
	}
	if time.Since(l.last) >= 500*time.Millisecond {
		l.last = time.Now()
		_ = l.store.Save(*l.run)
	}
	return len(p), nil
}

func (a *Server) queueBuildBot(project Record, input store.BuildBotResult, commit string) (Record, bool, error) {
	a.buildBotMu.Lock()
	defer a.buildBotMu.Unlock()
	if input.Delivery != "" {
		runs, err := a.store.BuildBotRecords(buildBotRunKind, project.ID)
		if err != nil {
			return Record{}, false, err
		}
		for _, run := range runs {
			if run.BuildResult.Delivery == input.Delivery {
				return run, false, nil
			}
		}
	}
	if a.buildBotQueue >= 32 {
		return Record{}, false, errors.New("Build Bot queue is full")
	}
	run := Record{ID: randomID(), Kind: buildBotRunKind, Owner: project.Owner, Parent: project.ID,
		WorkspaceID: project.WorkspaceID, ProjectID: project.ID, Created: time.Now(), Commit: commit,
		Status: "queued", BuildResult: &input}
	if err := a.store.Save(run); err != nil {
		return Record{}, false, err
	}
	if a.buildBotSlots == nil {
		a.buildBotSlots = make(chan struct{}, 2)
	}
	slots := a.buildBotSlots
	a.buildBotQueue++
	go func() {
		run := run
		result := input
		run.BuildResult = &result
		slots <- struct{}{}
		defer func() {
			<-slots
			a.buildBotMu.Lock()
			a.buildBotQueue--
			a.buildBotMu.Unlock()
		}()
		a.runBuildBot(project, run)
	}()
	return run, true, nil
}

func (a *Server) runBuildBot(project Record, run Record) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	run.Status = "running"
	if a.store.Save(run) != nil {
		return
	}
	log := &buildBotLogger{store: a.store, run: &run}
	err := a.executeBuildBot(ctx, project, &run, log)
	status := "success"
	if err != nil {
		status = "failure"
		fmt.Fprintln(log, err)
	}
	if project.BuildBot.GitHubStatus && githubSHA(run.Commit) {
		statusCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := a.buildBotGitHubStatus(statusCtx, project, run, status); err != nil {
			fmt.Fprintf(log, "GitHub commit status: %v\n", err)
		}
		cancel()
	}
	finished := time.Now()
	run.Status, run.Finished = status, &finished
	_ = a.store.Save(run)
}

func (a *Server) executeBuildBot(ctx context.Context, project Record, run *Record, log io.Writer) error {
	checkout, err := os.MkdirTemp(a.data, "build-bot-checkout-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(checkout)
	if project.BuildBot.GitHubStatus && githubSHA(run.Commit) {
		if err := a.buildBotGitHubStatus(ctx, project, *run, "pending"); err != nil {
			fmt.Fprintf(log, "GitHub commit status: %v\n", err)
		}
	}
	knownCommit := run.Commit != ""
	fmt.Fprintln(log, "Fetching source…")
	commit, latestTag, err := a.checkoutBuildBot(ctx, project, *run, checkout)
	if err != nil {
		return err
	}
	run.Commit = commit
	if project.BuildBot.GitHubStatus && !knownCommit {
		if err := a.buildBotGitHubStatus(ctx, project, *run, "pending"); err != nil {
			fmt.Fprintf(log, "GitHub commit status: %v\n", err)
		}
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	tasks, err := buildBotTasks(root, *project.BuildBot)
	if err != nil {
		return fmt.Errorf("workflow: %w", err)
	}
	version, err := buildBotVersion(root, *project.BuildBot, *run, latestTag)
	if err != nil {
		return fmt.Errorf("version: %w", err)
	}
	run.BuildResult.Version = version
	projectDir := a.buildBotRoot(project.WorkspaceID, project.ID)
	if err := os.MkdirAll(projectDir, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(projectDir, ".staging-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	publication := buildBotPublication{stage: stage, files: map[string]store.BuildBotArtifact{}}
	for i, task := range tasks {
		fmt.Fprintf(log, "\n%s · %s\n", task.Name, task.Runner)
		if err := runBuildBotTask(ctx, run.ID, checkout, i, task, &publication, project.BuildBot.PreservePaths, log); err != nil {
			return fmt.Errorf("job %s: %w", task.Name, err)
		}
	}
	if err := publication.addChecksums(project.BuildBot); err != nil {
		return err
	}
	if len(publication.files) == 0 {
		return nil
	}
	dest := filepath.Join(projectDir, version)
	manifest := publication.manifest()
	a.buildBotMu.Lock()
	err = a.publishBuildBotVersion(project, dest, publication, version, manifest)
	if err == nil {
		run.BuildResult.Artifacts = manifest
		err = a.store.Save(*run)
	}
	a.buildBotMu.Unlock()
	if err != nil {
		return err
	}
	if run.BuildResult.Tag != "" && project.BuildBot.GitHubRelease {
		if err := a.publishBuildBotRelease(ctx, project, *run, dest); err != nil {
			return fmt.Errorf("GitHub release: %w", err)
		}
	}
	return nil
}

func (a *Server) publishBuildBotVersion(project Record, dest string, b buildBotPublication, version string, manifest []store.BuildBotArtifact) error {
	if _, err := os.Stat(dest); errors.Is(err, os.ErrNotExist) {
		return os.Rename(b.stage, dest)
	} else if err != nil {
		return err
	}
	prior, err := a.buildBotVersions(project)
	if err != nil {
		return err
	}
	for _, result := range prior {
		if result.Version == version && slices.Equal(result.Artifacts, manifest) {
			return nil
		}
	}
	return fmt.Errorf("version %s is already published with different artifacts", version)
}

func (a *Server) checkoutBuildBot(ctx context.Context, project, run Record, checkout string) (string, string, error) {
	remote := project.GitURL
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=http.followRedirects", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=protocol.allow", "GIT_CONFIG_VALUE_1=never",
		"GIT_CONFIG_KEY_2=protocol.https.allow", "GIT_CONFIG_VALUE_2=always")
	if project.GitHub != nil {
		src, err := a.buildBotGitHubSource(project)
		if err != nil {
			return "", "", err
		}
		token, err := a.buildBotGitHubToken(ctx, src, map[string]string{"contents": "read"})
		if err != nil {
			return "", "", err
		}
		remote = githubCloneURL(src.repository)
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		env = append(env, "GIT_CONFIG_COUNT=4",
			"GIT_CONFIG_KEY_3=http.https://github.com/.extraHeader", "GIT_CONFIG_VALUE_3=Authorization: Basic "+auth)
	} else if err := a.validateGitSource(remote, true); err != nil {
		return "", "", err
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = checkout, env
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err := git("init", "-q"); err != nil {
		return "", "", fmt.Errorf("initialize source checkout: %w", err)
	}
	ref := run.BuildResult.Ref
	if run.Commit != "" {
		ref = run.Commit
	}
	args := []string{"fetch", "-q"}
	if project.BuildBot.Version == "git_tag" {
		args = append(args, "--tags")
	} else {
		args = append(args, "--depth=1", "--no-tags")
	}
	if _, err := git(append(args, "--", remote, ref)...); err != nil {
		return "", "", fmt.Errorf("fetch %s failed; check the repository and ref", run.BuildResult.Ref)
	}
	if _, err := git("checkout", "-q", "--detach", "FETCH_HEAD"); err != nil {
		return "", "", fmt.Errorf("check out fetched ref: %w", err)
	}
	commit, err := git("rev-parse", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("resolve commit: %w", err)
	}
	var latestTag string
	if project.BuildBot.Version == "git_tag" && run.BuildResult.Tag == "" {
		latestTag, _ = git("describe", "--tags", "--abbrev=0", "HEAD")
	}
	return commit, latestTag, nil
}

func runBuildBotTask(ctx context.Context, runID, checkout string, index int, t store.BuildBotTask, b *buildBotPublication, preserve bool, log io.Writer) error {
	name := fmt.Sprintf("startship-build-bot-%s-%d", runID, index)
	docker := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Stdout, cmd.Stderr = log, log
		return cmd.Run()
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = exec.CommandContext(cleanup, "docker", "rm", "-f", "-v", name).Run()
	}()
	image := t.Image
	if image == "" {
		image = buildBotRunners[t.Runner]
	}
	args := []string{"create", "--name", name, "--label", "startship.managed=true", "--label", "startship.build-bot.run=" + runID,
		"--workdir", "/workspace", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "512",
		"--memory", "2g", "--cpus", "2", "--entrypoint", "/bin/sh"}
	for key, val := range t.Env {
		args = append(args, "--env", key+"="+val)
	}
	script, err := os.CreateTemp(filepath.Dir(checkout), "build-bot-steps-")
	if err != nil {
		return err
	}
	defer os.Remove(script.Name())
	for i, step := range t.Steps {
		if _, err := fmt.Fprintf(script, "printf 'Step %d\\n'\n(\n%s\n)\n", i+1, step); err != nil {
			script.Close()
			return err
		}
	}
	if err := script.Close(); err != nil {
		return err
	}
	if err := os.Chmod(script.Name(), 0644); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "docker", append(args, image, "-e", "/startship-build-bot.sh")...)
	cmd.Stderr = log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("create Docker runner: %w", err)
	}
	if err := docker("cp", checkout+string(os.PathSeparator)+".", name+":/workspace"); err != nil {
		return fmt.Errorf("copy source to runner: %w", err)
	}
	if err := docker("cp", script.Name(), name+":/startship-build-bot.sh"); err != nil {
		return fmt.Errorf("copy steps to runner: %w", err)
	}
	if err := docker("start", "-a", name); err != nil {
		return fmt.Errorf("runner failed: %w", err)
	}
	if len(t.Artifacts) == 0 {
		return nil
	}
	copyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd = exec.CommandContext(copyCtx, "docker", "cp", name+":/workspace/.", "-")
	cmd.Stderr = log
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	before := len(b.files)
	if err := b.collect(out, t.Artifacts, preserve); err != nil {
		cancel()
		_ = cmd.Wait()
		return err
	}
	_, _ = io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("copy artifacts from runner: %w", err)
	}
	if len(b.files) == before {
		return errors.New("no files matched the configured artifact paths")
	}
	return nil
}

func (a *Server) recoverBuildBotRuns() error {
	runs := a.store.List(buildBotRunKind, "")
	for _, run := range runs {
		if run.Status != "queued" && run.Status != "running" {
			continue
		}
		if run.Status == "running" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if out, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=startship.build-bot.run="+run.ID).Output(); err == nil {
				containers := strings.Fields(string(out))
				if len(containers) > 0 {
					_ = exec.CommandContext(ctx, "docker", append([]string{"rm", "-f", "-v"}, containers...)...).Run()
				}
			}
			cancel()
		}
		now := time.Now()
		run.Status, run.Finished = "failure", &now
		run.Log += "\nBuild interrupted by the Startship restart.\n"
		if err := a.store.Save(run); err != nil {
			return err
		}
	}
	return nil
}
