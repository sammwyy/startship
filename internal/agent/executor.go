package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var imageID = regexp.MustCompile("^sha256:[a-f0-9]{64}$")
var variableName = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]*$")

func ValidImageID(id string) bool { return imageID.MatchString(id) }

type executor struct {
	dir string
}

type runtimeEndpoint struct {
	WorkspaceID string
	Generation  int64
	Port        int
}

func containerName(id string) string { return "startship-agent-" + id }
func networkName(id string) string   { return "startship-agent-net-" + id }

func docker(ctx context.Context, in io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--host", "unix:///var/run/docker.sock"}, args...)...)
	cmd.Stdin = in
	if args[0] == "build" {
		return nil, cmd.Run()
	}
	return cmd.Output()
}

func (e executor) execute(parent context.Context, c Command) Result {
	return e.executeWithArchive(parent, c, nil)
}

func (e executor) executeWithArchive(parent context.Context, c Command, exchange archiveExchange) Result {
	result := Result{ID: c.ID, Generation: c.Generation, Code: "invalid_command"}
	target := ValidID(c.DeploymentID) && ValidID(c.WorkspaceID)
	placementCommand := (c.Operation == "deploy" || c.Operation == "stop") && target && c.Upgrade == nil && c.Service == nil && c.Archive == nil
	serviceCommand := c.Operation == "service" && target && c.Upgrade == nil && c.Service != nil && c.Archive == nil
	upgradeCommand := c.Operation == "upgrade" && c.Upgrade != nil && c.DeploymentID == "" && c.WorkspaceID == "" && c.Service == nil && c.Archive == nil
	archiveCommand := c.Operation == "volume_archive" && target && c.Upgrade == nil && c.Service == nil && c.Archive != nil && exchange != nil
	if !ValidID(c.ID) || c.Generation < 1 || c.Deadline-time.Now().Unix() > 25*60 || !placementCommand && !upgradeCommand && !serviceCommand && !archiveCommand {
		return result
	}
	path := filepath.Join(e.dir, "command-"+c.ID+".json")
	raw, err := ReadPrivate(path)
	switch {
	case err == nil:
		if json.Unmarshal(raw, &result) != nil || result.ID != c.ID || result.Generation != c.Generation {
			return Result{ID: c.ID, Generation: c.Generation, Code: "journal_error"}
		}
		return result
	case !errors.Is(err, os.ErrNotExist):
		result.Code = "journal_error"
		return result
	}
	if c.Deadline <= time.Now().Unix() {
		result.Code = "expired"
		return result
	}
	result.Code = "interrupted"
	if !saveJSON(path, result) {
		result.Code = "journal_error"
		return result
	}
	ctx, cancel := context.WithDeadline(parent, time.Unix(c.Deadline, 0))
	defer cancel()
	switch c.Operation {
	case "deploy":
		result.ImageID, result.Code = e.deploy(ctx, c)
	case "stop":
		result.Code = e.stop(ctx, c)
	case "upgrade":
		result.Code = installUpgrade(ctx, *c.Upgrade)
	case "service":
		result.Code = e.service(ctx, c)
	case "volume_archive":
		result.Code = e.volumeArchive(ctx, c, exchange)
	}
	result.OK = result.Code == ""
	if !saveJSON(path, result) {
		return Result{ID: c.ID, Generation: c.Generation, Code: "journal_error"}
	}
	return result
}

func saveJSON(path string, value any) bool {
	raw, err := json.Marshal(value)
	return err == nil && WritePrivate(path, raw) == nil
}

func runtimeOwnership(ctx context.Context, kind, name, id, workspace string, generation int64) (present, owned bool, err error) {
	labels := ".Labels"
	if kind == "container" {
		labels = ".Config.Labels"
	}
	template := `{{index ` + labels + ` "` + placementLabel + `"}} {{index ` + labels + ` "` + labelWorkspace +
		`"}} {{index ` + labels + ` "` + labelGeneration + `"}}`
	out, err := docker(ctx, nil, kind, "inspect", "--format", template, name)
	if err != nil {
		list, listErr := listDockerNames(ctx, kind)
		if listErr == nil && !strings.Contains("\n"+strings.TrimSpace(string(list))+"\n", "\n"+name+"\n") {
			return false, false, nil
		}
		return false, false, err
	}
	return true, strings.TrimSpace(string(out)) == id+" "+workspace+" "+strconv.FormatInt(generation, 10), nil
}

func (e executor) deploy(ctx context.Context, c Command) (string, string) {
	if c.Port < 1 || c.Port > 65535 || len(c.Context) == 0 || len(c.Context) > MaxBuildContext ||
		Digest(c.Context) != c.SourceDigest {
		return "", "invalid_context"
	}
	var vars strings.Builder
	for key, value := range c.Variables {
		if !variableName.MatchString(key) || strings.ContainsAny(value, "\r\n\x00") {
			return "", "invalid_environment"
		}
		vars.WriteString(key + "=" + value + "\n")
	}
	if vars.Len() > MaxMessage {
		return "", "invalid_environment"
	}
	var envFile string
	if vars.Len() != 0 {
		f, err := os.CreateTemp(e.dir, ".runtime-env-")
		if err != nil {
			return "", "environment_file_failed"
		}
		envFile = f.Name()
		defer os.Remove(envFile)
		_, err = f.WriteString(vars.String())
		if errors.Join(err, f.Close()) != nil {
			return "", "environment_file_failed"
		}
	}
	name := containerName(c.DeploymentID)
	network := networkName(c.DeploymentID)
	image := name + ":build"
	labels := []string{"--label", "com.startship.agent.placement=" + c.DeploymentID, "--label", "com.startship.agent.generation=" + strconv.FormatInt(c.Generation, 10), "--label", "com.startship.agent.workspace=" + c.WorkspaceID}
	args := []string{"build", "--tag", image}
	args = append(args, labels...)
	if c.NoCache {
		args = append(args, "--no-cache")
	}
	for key, value := range c.BuildArgs {
		if !variableName.MatchString(key) || strings.ContainsRune(value, 0) {
			return "", "invalid_environment"
		}
		args = append(args, "--build-arg", key+"="+value)
	}
	args = append(args, "-")
	if _, err := docker(ctx, bytes.NewReader(c.Context), args...); err != nil {
		return "", "build_failed"
	}
	out, err := docker(ctx, nil, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil || !ValidImageID(strings.TrimSpace(string(out))) {
		return "", "image_unavailable"
	}
	imageID := strings.TrimSpace(string(out))
	if _, err := docker(ctx, nil, append(append([]string{"network", "create"}, labels...), network)...); err != nil {
		return "", "network_failed"
	}
	success := false
	defer func() {
		if !success {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = e.stop(stop, c)
		}
	}()
	run := append([]string{"run", "--detach", "--restart", "unless-stopped", "--name", name, "--network", network}, labels...)
	if envFile != "" {
		run = append(run, "--env-file", envFile)
	}
	if _, err := docker(ctx, nil, append(run, imageID)...); err != nil {
		return "", "start_failed"
	}
	check, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	for check.Err() == nil {
		if address, err := runtimeAddress(check, c.DeploymentID, c.Port); err == nil {
			req, _ := http.NewRequestWithContext(check, http.MethodGet, "http://"+address+"/", nil)
			res, err := client.Do(req)
			if err == nil {
				res.Body.Close()
				if res.StatusCode >= 200 && res.StatusCode < 400 {
					endpoint := runtimeEndpoint{WorkspaceID: c.WorkspaceID, Generation: c.Generation, Port: c.Port}
					if !saveJSON(filepath.Join(e.dir, "runtime-"+c.DeploymentID+".json"), endpoint) {
						return "", "journal_error"
					}
					success = true
					return imageID, ""
				}
			}
		}
		select {
		case <-check.Done():
		case <-time.After(time.Second):
		}
	}
	return "", "unhealthy"
}

func (e executor) stop(ctx context.Context, c Command) string {
	container := containerName(c.DeploymentID)
	cPresent, cOwned, err := runtimeOwnership(ctx, "container", container, c.DeploymentID, c.WorkspaceID, c.Generation)
	if err != nil {
		return "docker_unavailable"
	}
	network := networkName(c.DeploymentID)
	nPresent, nOwned, err := runtimeOwnership(ctx, "network", network, c.DeploymentID, c.WorkspaceID, c.Generation)
	if err != nil {
		return "docker_unavailable"
	}
	raw, err := ReadPrivate(filepath.Join(e.dir, "runtime-"+c.DeploymentID+".json"))
	if err == nil {
		var endpoint runtimeEndpoint
		if json.Unmarshal(raw, &endpoint) != nil || endpoint.WorkspaceID != c.WorkspaceID || endpoint.Generation != c.Generation {
			return "runtime_identity_mismatch"
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "journal_error"
	}
	if cPresent && !cOwned || nPresent && !nOwned {
		return "runtime_identity_mismatch"
	}
	if cPresent {
		if _, err := docker(ctx, nil, "container", "rm", "--force", container); err != nil {
			return "stop_failed"
		}
	}
	if nPresent {
		_, _ = docker(ctx, nil, "network", "rm", network)
	}
	_ = os.Remove(filepath.Join(e.dir, "runtime-"+c.DeploymentID+".json"))
	return ""
}

func runtimeAddress(ctx context.Context, id string, port int) (string, error) {
	template := "{{with index .NetworkSettings.Networks " + strconv.Quote(networkName(id)) + "}}{{.IPAddress}}{{end}}"
	out, err := docker(ctx, nil, "container", "inspect", "--format", template, containerName(id))
	address := strings.TrimSpace(string(out))
	ip := net.ParseIP(address)
	if err != nil || ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
		return "", errors.New("runtime unavailable")
	}
	return net.JoinHostPort(address, strconv.Itoa(port)), nil
}
