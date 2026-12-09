package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/store"
	"gopkg.in/yaml.v3"
)

const buildBotProjectKind = "build_bots"
const buildBotRunKind = "build_bot_runs"

var buildBotSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+@-]{0,127}$`)
var buildBotEnvKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var buildBotImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:@-]{0,255}$`)
var buildBotRunners = map[string]string{
	"ubuntu-latest": "ubuntu:24.04", "ubuntu-24.04": "ubuntu:24.04", "ubuntu-22.04": "ubuntu:22.04",
	"debian-12": "debian:12", "alpine-3.20": "alpine:3.20",
}

func buildBotPath(v string) bool {
	if len(v) > 512 || v == "" {
		return false
	}
	for _, piece := range strings.Split(v, "/") {
		if !buildBotSegment.MatchString(piece) {
			return false
		}
	}
	return true
}

func buildBotSourcePath(v string) bool {
	return v != "" && v == path.Clean(v) && !strings.HasPrefix(v, "/") && v != "." && v != ".." && !strings.HasPrefix(v, "../") && !strings.ContainsAny(v, "\\\x00")
}

func buildBotRef(v string) bool {
	return buildBotSourcePath(v) && !strings.HasPrefix(v, "-") && !strings.Contains(v, "..") &&
		!strings.Contains(v, "@{") && !strings.ContainsAny(v, " ~^:?*[\t\n\r") && len(v) <= 250
}

func validateBuildBotConfig(c *store.BuildBotConfig) error {
	if c.Trigger == "" {
		c.Trigger = "manual"
	}
	if c.Source == "" {
		c.Source = "tasks"
	}
	if c.Version == "" {
		c.Version = "commit"
	}
	if !slices.Contains([]string{"manual", "push", "tag", "both"}, c.Trigger) {
		return errors.New("invalid trigger mode")
	}
	switch c.Version {
	case "git_tag", "commit", "manual":
	case "file", "regex":
		if !buildBotSourcePath(c.VersionFile) {
			return errors.New("a relative version file is required")
		}
		if c.Version == "regex" {
			if rx, err := regexp.Compile(c.VersionPattern); err != nil || rx.NumSubexp() == 0 {
				return errors.New("version regex must include a capture group")
			}
		}
	default:
		return errors.New("invalid version strategy")
	}
	if c.Version == "manual" && c.Trigger != "manual" {
		return errors.New("manual versioning requires manual triggers")
	}
	switch c.Source {
	case "tasks":
		return validateBuildBotTasks(c.Tasks)
	case "startship":
		return nil
	case "github":
		if !strings.HasPrefix(c.Workflow, ".github/workflows/") ||
			!buildBotSourcePath(c.Workflow) || !slices.Contains([]string{".yaml", ".yml"}, path.Ext(c.Workflow)) {
			return errors.New("select a YAML file under .github/workflows")
		}
		return nil
	default:
		return errors.New("invalid workflow source")
	}
}

func validateBuildBotTasks(tasks []store.BuildBotTask) error {
	if len(tasks) == 0 || len(tasks) > 32 {
		return errors.New("a workflow requires 1–32 jobs")
	}
	for _, t := range tasks {
		if t.Name == "" || len(t.Name) > 80 || len(t.Steps) == 0 || len(t.Steps) > 50 {
			return errors.New("each job requires a name and 1–50 shell steps")
		}
		if _, ok := buildBotRunners[t.Runner]; !ok && t.Runner != "custom" && t.Runner != "windows-cross" {
			return fmt.Errorf("unsupported runner %q; use a Linux runner or a custom image", t.Runner)
		}
		if (t.Image != "" || t.Runner == "custom" || t.Runner == "windows-cross") && !buildBotImage.MatchString(t.Image) {
			return errors.New("custom and cross-compilation runners require a Docker image")
		}
		for key, val := range t.Env {
			if !buildBotEnvKey.MatchString(key) || len(key) > 128 || len(val) > 8<<10 || strings.ContainsRune(val, 0) {
				return fmt.Errorf("invalid environment variable %q", key)
			}
		}
		for _, step := range t.Steps {
			if strings.TrimSpace(step) == "" || len(step) > 32<<10 || strings.ContainsRune(step, 0) {
				return errors.New("invalid shell step")
			}
		}
		for _, pattern := range t.Artifacts {
			if !buildBotSourcePath(pattern) || len(pattern) > 256 {
				return fmt.Errorf("invalid artifact pattern %q", pattern)
			}
			for _, part := range strings.Split(pattern, "/") {
				if _, err := path.Match(part, ""); err != nil {
					return fmt.Errorf("invalid artifact pattern %q", pattern)
				}
			}
		}
	}
	return nil
}

func readBuildBotFile(root *os.Root, name string) ([]byte, error) {
	stat, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() || stat.Size() > 512<<10 {
		return nil, errors.New("workflow or version file must be a regular file of at most 512 KiB")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 512<<10))
}

func buildBotTasks(root *os.Root, c store.BuildBotConfig) ([]store.BuildBotTask, error) {
	var tasks []store.BuildBotTask
	switch c.Source {
	case "tasks":
		tasks = c.Tasks
	case "startship":
		b, err := readBuildBotFile(root, "startship.json")
		if err != nil {
			return nil, err
		}
		var doc struct {
			BuildBot struct {
				Tasks []store.BuildBotTask
			} `json:"build_bot"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, err
		}
		tasks = doc.BuildBot.Tasks
	case "github":
		b, err := readBuildBotFile(root, c.Workflow)
		if err != nil {
			return nil, err
		}
		tasks, err = parseBuildBotYAML(b)
		if err != nil {
			return nil, err
		}
	}
	return tasks, validateBuildBotTasks(tasks)
}

func parseBuildBotYAML(b []byte) ([]store.BuildBotTask, error) {
	var doc struct {
		Env  map[string]string
		Jobs map[string]struct {
			Runner    string `yaml:"runs-on"`
			Env       map[string]string
			Artifacts []string `yaml:"x-startship-artifacts"`
			Strategy  struct {
				Matrix map[string][]string
			}
			Steps []struct {
				Run, Uses, Shell, If string
				Other                map[string]any `yaml:",inline"`
			}
			Other map[string]any `yaml:",inline"`
		}
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(doc.Jobs))
	for name := range doc.Jobs {
		names = append(names, name)
	}
	slices.Sort(names)
	var out []store.BuildBotTask
	for _, name := range names {
		job := doc.Jobs[name]
		for k := range job.Other {
			if k != "name" {
				return nil, fmt.Errorf("job %q: unsupported GitHub Actions key %q", name, k)
			}
		}
		runners := []string{job.Runner}
		if len(job.Strategy.Matrix) != 0 {
			if len(job.Strategy.Matrix) != 1 || !strings.HasPrefix(job.Runner, "${{ matrix.") || !strings.HasSuffix(job.Runner, " }}") {
				return nil, errors.New("only a runner OS matrix is supported")
			}
			runners = job.Strategy.Matrix[strings.TrimSuffix(strings.TrimPrefix(job.Runner, "${{ matrix."), " }}")]
			if len(runners) == 0 {
				return nil, errors.New("runner matrix is empty")
			}
		}
		t := store.BuildBotTask{Name: name, Artifacts: job.Artifacts, Env: map[string]string{}}
		for _, env := range []map[string]string{doc.Env, job.Env} {
			for k, v := range env {
				if strings.Contains(v, "${{") {
					return nil, errors.New("GitHub Actions expressions are not supported in environment variables")
				}
				t.Env[k] = v
			}
		}
		for _, step := range job.Steps {
			for k := range step.Other {
				if k != "name" {
					return nil, fmt.Errorf("job %q: unsupported GitHub Actions step key %q", name, k)
				}
			}
			if step.Uses == "actions/checkout@v4" || step.Uses == "actions/checkout@v5" {
				if step.Run == "" && step.If == "" && step.Shell == "" && len(t.Steps) == 0 {
					continue
				}
			}
			if step.Uses != "" || step.If != "" || step.Shell != "" && step.Shell != "sh" || strings.Contains(step.Run, "${{") {
				return nil, fmt.Errorf("job %q: only unconditional sh steps are supported", name)
			}
			t.Steps = append(t.Steps, step.Run)
		}
		for _, runner := range runners {
			t.Runner = runner
			out = append(out, t)
		}
	}
	return out, nil
}

func buildBotVersion(root *os.Root, c store.BuildBotConfig, run Record, latestTag string) (string, error) {
	v := run.BuildResult.Version
	switch c.Version {
	case "git_tag":
		v = run.BuildResult.Tag
		if v == "" {
			v = latestTag
		}
		if v == "" {
			v = run.Commit
		}
	case "file", "regex":
		b, err := readBuildBotFile(root, c.VersionFile)
		if err != nil {
			return "", err
		}
		v = strings.TrimSpace(string(b))
		if c.Version == "regex" {
			rx, err := regexp.Compile(c.VersionPattern)
			if err != nil {
				return "", err
			}
			m := rx.FindStringSubmatch(v)
			if len(m) < 2 {
				return "", errors.New("version pattern did not match")
			}
			v = m[1]
		}
	case "commit":
		v = run.Commit
	}
	if !buildBotSegment.MatchString(v) {
		return "", errors.New("version must be a single URL-safe path segment")
	}
	return v, nil
}
