package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const maxConfigSize = 1 << 20

const Unavailable = "Docker Compose is unavailable; install the Docker Compose CLI plugin"

type Capability struct {
	Available bool   `json:"available"`
	Version   string `json:"version,omitempty"`
}

func Probe(ctx context.Context) Capability {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "compose", "version", "--short")
	cmd.Env = dockerEnv()
	out, err := cmd.Output()
	version := strings.TrimSpace(string(out))
	if err != nil || version == "" {
		return Capability{}
	}
	return Capability{Available: true, Version: version}
}

func dockerEnv() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "COMPOSE_DISABLE_ENV_FILE=1"}
}

type Config struct {
	Directory string   `json:"directory,omitempty"`
	File      string   `json:"file,omitempty"`
	Profiles  []string `json:"profiles,omitempty"`
}

type Model map[string]any

func (m Model) Services() map[string]any {
	services, _ := m["services"].(map[string]any)
	return services
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func (c Config) Validate() error {
	if len(c.Profiles) > 32 {
		return fmt.Errorf("at most 32 Compose profiles are supported")
	}
	for _, profile := range c.Profiles {
		if !logicalName.MatchString(profile) || len(profile) < 2 {
			return fmt.Errorf("invalid Compose profile %q", profile)
		}
	}
	return nil
}

// Run invokes Docker Compose without inheriting Compose or Docker overrides.
func Run(ctx context.Context, dir, project, file string, inputs map[string]string, stdout, stderr io.Writer, args ...string) error {
	return run(ctx, dir, project, file, inputs, nil, stdout, stderr, args...)
}

func RunModel(ctx context.Context, dir, project string, model Model, out io.Writer, args ...string) error {
	return RunModelOutput(ctx, dir, project, model, out, out, args...)
}

func RunModelOutput(ctx context.Context, dir, project string, model Model, stdout, stderr io.Writer, args ...string) error {
	var data bytes.Buffer
	if err := WriteModel(&data, model); err != nil {
		return err
	}
	return run(ctx, dir, project, "-", nil, &data, stdout, stderr, args...)
}

func run(ctx context.Context, dir, project, file string, inputs map[string]string, stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	if !projectName.MatchString(project) {
		return fmt.Errorf("invalid Compose project name")
	}
	envFile := "/dev/null"
	var env bytes.Buffer
	for _, key := range slices.Sorted(maps.Keys(inputs)) {
		value := inputs[key]
		if !envName.MatchString(key) || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid Compose interpolation input %q", key)
		}
		switch {
		case key == "PATH" || key == "HOME" || key == "PWD" || key == "XDG_CONFIG_HOME",
			strings.HasPrefix(key, "COMPOSE_"), strings.HasPrefix(key, "DOCKER_"), strings.HasPrefix(key, "BUILDKIT_"),
			strings.HasPrefix(key, "BUILDX_"):
			return fmt.Errorf("reserved Compose interpolation input %q", key)
		}
		quoted := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\r", "\\r", "$", "$$").Replace(value)
		fmt.Fprintf(&env, "%s=\"%s\"\n", key, quoted)
	}
	if env.Len() > 0 {
		f, err := os.CreateTemp(filepath.Dir(file), "compose-inputs-*.env")
		if err != nil {
			return err
		}
		envFile = f.Name()
		defer os.Remove(envFile)
		_, writeErr := f.Write(env.Bytes())
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	cliArgs := []string{"compose", "--project-directory", dir, "--project-name", project, "--env-file", envFile, "--file", file}
	cmd := exec.CommandContext(ctx, "docker", append(cliArgs, args...)...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, stdin, stdout, stderr
	cmd.Env = dockerEnv()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Docker Compose %s failed: %w", args[0], err)
	}
	return nil
}

func Render(ctx context.Context, checkout, project string, config Config, inputs map[string]string) (Model, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return nil, err
	}
	directory := config.Directory
	if directory == "" {
		directory = "."
	}
	dir, err := checkedPath(root, root, directory, true)
	if err != nil {
		return nil, fmt.Errorf("Compose project directory: %w", err)
	}
	file := config.File
	if file == "" {
		for _, candidate := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
			if _, err := os.Lstat(filepath.Join(dir, candidate)); err == nil {
				file = candidate
				break
			}
		}
		if file == "" {
			return nil, fmt.Errorf("no Compose file found; add compose.yaml or configure the file path")
		}
	}
	model, err := renderFile(ctx, root, dir, project, file, config.Profiles, inputs)
	if err != nil {
		return nil, fmt.Errorf("Compose file %q: %w", filepath.ToSlash(filepath.Join(directory, file)), err)
	}
	return model, nil
}

func renderFile(ctx context.Context, root, dir, project, file string, profiles []string, inputs map[string]string) (Model, error) {
	path, err := checkedPath(root, dir, file, false)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigSize {
		return nil, fmt.Errorf("Compose file exceeds 1 MiB")
	}
	var raw map[string]any
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("invalid Compose YAML: %w", err)
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return nil, fmt.Errorf("Compose file must contain exactly one YAML document")
	}
	if err := validateModel(raw, root, dir); err != nil {
		return nil, err
	}
	staged, err := os.CreateTemp(filepath.Dir(root), "compose-*.json")
	if err != nil {
		return nil, err
	}
	defer os.Remove(staged.Name())
	encodeErr := json.NewEncoder(staged).Encode(raw)
	closeErr := staged.Close()
	if encodeErr != nil {
		return nil, encodeErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	args := []string{"--ansi", "never"}
	for _, profile := range profiles {
		args = append(args, "--profile", profile)
	}
	args = append(args, "config", "--format", "json")
	var result, diagnostic bytes.Buffer
	if err := Run(ctx, dir, project, staged.Name(), inputs, &result, &diagnostic, args...); err != nil {
		return nil, fmt.Errorf("Compose validation failed: %s: %w", cleanDiagnostic(diagnostic.String(), inputs), err)
	}
	if diagnostic.Len() > 0 {
		return nil, fmt.Errorf("Compose configuration warning: %s", cleanDiagnostic(diagnostic.String(), inputs))
	}
	var model Model
	if err := json.Unmarshal(result.Bytes(), &model); err != nil {
		return nil, fmt.Errorf("could not read normalized Compose configuration")
	}
	model = interpolation(map[string]any(model), "$$", "$").(map[string]any)
	if len(model.Services()) == 0 {
		return nil, fmt.Errorf("no Compose services enabled; check the selected profiles")
	}
	if err := validateRendered(model, root); err != nil {
		return nil, err
	}
	return model, nil
}

func cleanDiagnostic(value string, inputs map[string]string) string {
	values := slices.Collect(maps.Values(inputs))
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	for _, secret := range values {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
	}
	return strings.TrimSpace(value)
}

func validateRendered(model Model, root string) error {
	check := func(path any) error {
		value, _ := path.(string)
		target, err := filepath.EvalSymlinks(value)
		if err != nil || !contained(root, target) {
			return fmt.Errorf("rendered local path escapes the checkout")
		}
		return nil
	}
	for name, raw := range model.Services() {
		service, _ := raw.(map[string]any)
		if build, ok := service["build"].(map[string]any); ok {
			if err := check(build["context"]); err != nil {
				return fmt.Errorf("service %s build context: %w", name, err)
			}
		}
		mounts, _ := service["volumes"].([]any)
		for _, raw := range mounts {
			mount, _ := raw.(map[string]any)
			if mount["type"] == "bind" {
				if err := check(mount["source"]); err != nil {
					return fmt.Errorf("service %s bind mount: %w", name, err)
				}
				mount["bind"] = map[string]any{"create_host_path": false}
			}
		}
	}
	for _, kind := range []string{"configs", "secrets"} {
		items, _ := model[kind].(map[string]any)
		for name, raw := range items {
			item, _ := raw.(map[string]any)
			if err := check(item["file"]); err != nil {
				return fmt.Errorf("%s %s: %w", kind, name, err)
			}
		}
	}
	return nil
}

func WriteModel(w io.Writer, model Model) error {
	return json.NewEncoder(w).Encode(interpolation(map[string]any(model), "$", "$$"))
}

func ReadModel(data []byte) (Model, error) {
	var model map[string]any
	if err := json.Unmarshal(data, &model); err != nil {
		return nil, err
	}
	return interpolation(model, "$$", "$").(map[string]any), nil
}

func interpolation(value any, from, to string) any {
	switch value := value.(type) {
	case string:
		return strings.ReplaceAll(value, from, to)
	case map[string]any:
		out := make(map[string]any, len(value))
		for k, item := range value {
			out[k] = interpolation(item, from, to)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = interpolation(item, from, to)
		}
		return out
	default:
		return value
	}
}
