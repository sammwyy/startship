package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

type dockerPruneResult struct {
	Reclaimed uint64   `json:"reclaimed_bytes"`
	Warnings  []string `json:"warnings,omitempty"`
}

type telemetryBuilder struct {
	Name    string
	Driver  string
	Dynamic bool
	Nodes   []struct{ Endpoint, Status string }
}

var projectBuilderName = regexp.MustCompile(`^startship-build-([a-z0-9-]+)-[a-f0-9]{12}$`)
var imageIDReference = regexp.MustCompile(`^(sha256:)?[a-f0-9]{4,64}$`)

func (t *hostTelemetry) dockerBuilders(ctx context.Context) (string, []telemetryBuilder, error) {
	out, err := t.dockerCommand(ctx, "context", "show")
	if err != nil {
		return "", nil, err
	}
	current := strings.TrimSpace(string(out))
	out, err = t.dockerCommand(ctx, "context", "inspect", "--format", "{{with .Endpoints.docker}}{{.Host}}{{end}}", current)
	if err != nil {
		return "", nil, err
	}
	host := strings.TrimSpace(string(out))
	if current == "" || host == "" {
		return "", nil, fmt.Errorf("could not determine the current Docker endpoint")
	}
	out, err = t.dockerCommand(ctx, "buildx", "ls", "--format", "{{json .}}")
	if err != nil {
		return "", nil, err
	}
	seen := map[string]bool{}
	var builders []telemetryBuilder
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		var b telemetryBuilder
		if err := json.Unmarshal([]byte(line), &b); err != nil {
			return "", nil, err
		}
		if seen[b.Name] || b.Dynamic || len(b.Nodes) != 1 {
			continue
		}
		if endpoint := b.Nodes[0].Endpoint; endpoint != current && endpoint != host {
			continue
		}
		if b.Driver == "docker" && b.Name == current || b.Driver == "docker-container" && projectBuilderName.MatchString(b.Name) {
			seen[b.Name] = true
			builders = append(builders, b)
		}
	}
	sort.Slice(builders, func(i, j int) bool { return builders[i].Name < builders[j].Name })
	return current, builders, nil
}

func (a *Server) imagePruneSafe(ctx context.Context) bool {
	rows, err := a.store.DB.QueryContext(ctx, "SELECT body FROM records WHERE kind IN ('deployments', 'releases')")
	if err != nil {
		return false
	}
	defer rows.Close()
	references := map[string]bool{}
	for rows.Next() {
		var body []byte
		var record struct{ Image string }
		if rows.Scan(&body) != nil || json.Unmarshal(body, &record) != nil {
			return false
		}
		image := record.Image
		// A tag reference cannot point to a dangling image; image IDs and digests can.
		if strings.Contains(image, "@") || imageIDReference.MatchString(image) {
			references[image] = true
		}
	}
	if rows.Err() != nil || rows.Close() != nil {
		return false
	}
	if len(references) == 0 {
		return true
	}
	out, err := a.telemetry.dockerCommand(ctx, "image", "ls", "--all", "--filter", "dangling=true", "--no-trunc", "--format", "{{.ID}}")
	if err != nil {
		return false
	}
	dangling := strings.Fields(string(out))
	if len(dangling) == 0 {
		return true
	}
	for ref := range references {
		id := strings.TrimPrefix(ref, "sha256:")
		if strings.Contains(ref, "@") {
			out, err := a.telemetry.dockerCommand(ctx, "image", "inspect", "--format", "{{.Id}}", "--", ref)
			if err != nil {
				return false
			}
			id = strings.TrimPrefix(strings.TrimSpace(string(out)), "sha256:")
			if len(id) != 64 || !imageIDReference.MatchString(id) {
				return false
			}
		}
		for _, candidate := range dangling {
			if strings.HasPrefix(strings.TrimPrefix(candidate, "sha256:"), id) {
				return false
			}
		}
	}
	return true
}

func dockerReportedBytes(out []byte, label string) (uint64, error) {
	for _, line := range strings.Split(string(out), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), label); ok {
			return telemetryBytes(value)
		}
	}
	return 0, fmt.Errorf("Docker did not report %s", label)
}

func (a *Server) pruneDocker(ctx context.Context) dockerPruneResult {
	t := &a.telemetry
	var result dockerPruneResult
	run := func(label, total string, args ...string) {
		commandCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		out, err := t.dockerCommand(commandCtx, args...)
		if err != nil {
			result.Warnings = append(result.Warnings, label+" could not be pruned.")
			return
		}
		bytes, err := dockerReportedBytes(out, total)
		if err != nil {
			result.Warnings = append(result.Warnings, label+" did not report reclaimed space.")
			return
		}
		result.Reclaimed += bytes
	}
	check, cancel := context.WithTimeout(ctx, 10*time.Second)
	safe := a.imagePruneSafe(check)
	cancel()
	if safe {
		run("Dangling images", "Total reclaimed space:", "image", "prune", "--force")
	} else {
		result.Warnings = append(result.Warnings, "Skipped dangling images because deployment images could not be proven safe to prune.")
	}
	check, cancel = context.WithTimeout(ctx, 10*time.Second)
	current, builders, err := t.dockerBuilders(check)
	cancel()
	engine := false
	for _, b := range builders {
		if ctx.Err() != nil {
			break
		}
		if b.Driver == "docker" && b.Name == current {
			engine = true
			run("Engine build cache", "Total:", "buildx", "prune", "--builder", b.Name, "--force")
		} else {
			if b.Nodes[0].Status != "running" {
				result.Warnings = append(result.Warnings, b.Name+" is not running; its cache was not pruned.")
				continue
			}
			projectID := projectBuilderName.FindStringSubmatch(b.Name)[1]
			lock := projectBuildLock(projectID)
			if !lock.TryLock() {
				result.Warnings = append(result.Warnings, b.Name+" is busy; its cache was not pruned.")
				continue
			}
			run(b.Name+" cache", "Total:", "buildx", "prune", "--builder", b.Name, "--force")
			lock.Unlock()
		}
	}
	if err != nil {
		result.Warnings = append(result.Warnings, "Build cache could not be discovered.")
	} else if !engine {
		result.Warnings = append(result.Warnings, "The Docker Engine builder was not found.")
	}
	if ctx.Err() != nil {
		result.Warnings = append(result.Warnings, "Prune was interrupted; some caches may not have been processed.")
	}
	return result
}

func (a *Server) pruneDockerAPI(w http.ResponseWriter, r *http.Request, uid string, x *access) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(w, 405, "method not allowed")
		return
	}
	if !x.admin {
		fail(w, 403, "only Platform Admins can prune Docker storage")
		return
	}
	var input struct{ Confirm bool }
	if err := decode(w, r, &input); err != nil || !input.Confirm {
		fail(w, 400, "confirmation is required")
		return
	}
	t := &a.telemetry
	if !t.prune.TryLock() {
		fail(w, 409, "a Docker prune is already in progress")
		return
	}
	defer t.prune.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	result := a.pruneDocker(ctx)
	t.refreshDocker()
	a.audit(r.Context(), uid, "system.prune", "Docker storage", scopePlatform, "", result)
	reply(w, 200, result)
}
