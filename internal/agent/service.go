package agent

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/sammwyy/startship/internal/catalog"
)

const labelKind = "com.startship.agent.kind"
const labelWorkspace = "com.startship.agent.workspace"
const labelGeneration = "com.startship.agent.generation"

func serviceName(id string) string    { return "startship-agent-svc-" + id }
func volumeName(id string) string     { return "startship-agent-vol-" + id }
func serviceNetwork(id string) string { return "startship-agent-svc-net-" + id }

func agentLabels(kind, target, workspace string, generation int64) []string {
	return []string{"--label", labelKind + "=" + kind, "--label", placementLabel + "=" + target,
		"--label", labelWorkspace + "=" + workspace, "--label", labelGeneration + "=" + strconv.FormatInt(generation, 10)}
}

func dockerOwnership(ctx context.Context, dockerKind, name, kind, target, workspace string, generation int64) (present, owned bool, err error) {
	labels := ".Labels"
	if dockerKind == "container" {
		labels = ".Config.Labels"
	}
	tmpl := `{{index ` + labels + ` "` + labelKind + `"}} {{index ` + labels + ` "` + placementLabel +
		`"}} {{index ` + labels + ` "` + labelWorkspace + `"}} {{index ` + labels + ` "` + labelGeneration + `"}}`
	raw, err := docker(ctx, nil, dockerKind, "inspect", "--format", tmpl, name)
	if err != nil {
		out, listErr := listDockerNames(ctx, dockerKind)
		if listErr == nil && !strings.Contains("\n"+strings.TrimSpace(string(out))+"\n", "\n"+name+"\n") {
			return false, false, nil
		}
		return false, false, err
	}
	return true, strings.TrimSpace(string(raw)) == fmt.Sprintf("%s %s %s %d", kind, target, workspace, generation), nil
}

func listDockerNames(ctx context.Context, kind string) ([]byte, error) {
	if kind == "container" {
		return docker(ctx, nil, "container", "ls", "--all", "--format", "{{.Names}}")
	}
	return docker(ctx, nil, kind, "ls", "--format", "{{.Name}}")
}

func (e executor) service(ctx context.Context, c Command) string {
	s := c.Service
	if s.VolumeID != "" && (!ValidID(s.VolumeID) || s.VolumeGeneration < 1) || s.VolumeID == "" && s.VolumeGeneration != 0 ||
		s.ExternalPort < 0 || s.ExternalPort > 65535 {
		return "invalid_service"
	}
	name := serviceName(c.DeploymentID)
	network := serviceNetwork(c.DeploymentID)
	present, owned, err := dockerOwnership(ctx, "container", name, "service", c.DeploymentID, c.WorkspaceID, c.Generation)
	if err != nil {
		return "docker_unavailable"
	}
	if present && !owned {
		return "runtime_identity_mismatch"
	}
	switch s.Action {
	case "detach", "remove":
		if present {
			if _, err := docker(ctx, nil, "container", "rm", "--force", name); err != nil {
				return "service_action_failed"
			}
		}
		if s.Action == "detach" {
			return ""
		}
		exists, owned, err := dockerOwnership(ctx, "network", network, "service", c.DeploymentID, c.WorkspaceID, c.Generation)
		if err != nil || exists && !owned {
			return "runtime_identity_mismatch"
		}
		if exists {
			if _, err := docker(ctx, nil, "network", "rm", network); err != nil {
				return "service_action_failed"
			}
		}
		return ""
	case "start", "stop", "restart":
		if !present {
			return "service_action_failed"
		}
		if _, err := docker(ctx, nil, "container", s.Action, name); err != nil {
			return "service_action_failed"
		}
		return ""
	case "ready":
		if present {
			out, err := docker(ctx, nil, "container", "inspect", "--format",
				"{{.State.Running}} {{if .State.Health}}{{.State.Health.Status}}{{end}}", name)
			if err == nil && (strings.TrimSpace(string(out)) == "true" || strings.TrimSpace(string(out)) == "true healthy") {
				return ""
			}
		}
		return "unhealthy"
	case "recreate":
	default:
		return "invalid_service"
	}
	engine, ok := catalog.Lookup(s.Engine)
	if !ok || (engine.DataPath != "") != (s.VolumeID != "") || engine.ID == "kafka" && s.ExternalPort != 0 {
		return "invalid_service"
	}
	cfg, err := catalog.Validate(engine, s.Version, s.Config)
	if err != nil {
		return "invalid_service"
	}
	var env strings.Builder
	for name, value := range engine.Env(cfg) {
		if !variableName.MatchString(name) || strings.ContainsAny(value, "\r\n\x00") {
			return "invalid_environment"
		}
		fmt.Fprintf(&env, "%s=%s\n", name, value)
	}
	if env.Len() > MaxMessage {
		return "invalid_environment"
	}
	envFile, err := os.CreateTemp(e.dir, "service-env-")
	if err != nil {
		return "environment_file_failed"
	}
	defer os.Remove(envFile.Name())
	_, writeErr := envFile.WriteString(env.String())
	if closeErr := envFile.Close(); writeErr != nil || closeErr != nil {
		return "environment_file_failed"
	}
	disk := volumeName(s.VolumeID)
	if s.VolumeID != "" {
		hasVolume, ours, err := dockerOwnership(ctx, "volume", disk, "volume", s.VolumeID, c.WorkspaceID, s.VolumeGeneration)
		if err != nil {
			return "docker_unavailable"
		}
		if hasVolume && !ours {
			return "runtime_identity_mismatch"
		}
		if !hasVolume {
			if !s.CreateVolume {
				return "service_volume_missing"
			}
			args := append([]string{"volume", "create"}, agentLabels("volume", s.VolumeID, c.WorkspaceID, s.VolumeGeneration)...)
			if _, err := docker(ctx, nil, append(args, disk)...); err != nil {
				return "service_action_failed"
			}
		}
	}
	image := engine.Image + ":" + s.Version
	if _, err := docker(ctx, nil, "image", "inspect", image); err != nil {
		if _, err := docker(ctx, nil, "pull", image); err != nil {
			return "image_unavailable"
		}
	}
	if present {
		if _, err := docker(ctx, nil, "container", "rm", "--force", name); err != nil {
			return "service_action_failed"
		}
	}
	hasNetwork, ours, err := dockerOwnership(ctx, "network", network, "service", c.DeploymentID, c.WorkspaceID, c.Generation)
	if err != nil || hasNetwork && !ours {
		return "runtime_identity_mismatch"
	}
	if !hasNetwork {
		args := append([]string{"network", "create", "--driver", "bridge"}, agentLabels("service", c.DeploymentID, c.WorkspaceID, c.Generation)...)
		if _, err := docker(ctx, nil, append(args, network)...); err != nil {
			return "network_failed"
		}
	}
	memory := "1g"
	if engine.ID == "opensearch" {
		memory = "2g"
	}
	args := []string{"run", "-d", "--name", name, "--hostname", c.DeploymentID, "--network", network, "--restart", "unless-stopped", "--memory", memory, "--cpus", "1",
		"--env-file", envFile.Name()}
	args = append(args, agentLabels("service", c.DeploymentID, c.WorkspaceID, c.Generation)...)
	if s.VolumeID != "" {
		args = append(args, "--mount", "type=volume,src="+disk+",dst="+engine.DataPath)
	}
	if s.ExternalPort != 0 {
		args = append(args, "--publish", fmt.Sprintf("%d:%d", s.ExternalPort, engine.Port))
	}
	if engine.Entrypoint != "" {
		args = append(args, "--entrypoint", engine.Entrypoint)
	}
	args = append(args, image)
	args = append(args, engine.Command(cfg)...)
	if _, err := docker(ctx, nil, args...); err != nil {
		return "service_action_failed"
	}
	return ""
}
