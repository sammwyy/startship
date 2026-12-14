package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) detectGitAPI(w http.ResponseWriter, r *http.Request, x *access) {
	var input struct {
		WorkspaceID string              `json:"workspace_id"`
		GitURL      string              `json:"git_url"`
		Branch      string              `json:"branch"`
		GitToken    string              `json:"git_token"`
		GitHub      *store.GitHubSource `json:"github"`
	}
	var archiveID string
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		body, archive, _, ok := a.stageProjectSource(w, r, x, nil)
		if !ok {
			return
		}
		archiveID = archive
		defer os.Remove(a.sourceArchivePath(archiveID))
		if json.Unmarshal(body, &input) != nil {
			fail(w, 400, "invalid source preview")
			return
		}
	} else if decode(w, r, &input) != nil || (input.GitHub == nil && strings.TrimSpace(input.GitURL) == "") {
		fail(w, 400, "workspace and repository are required")
		return
	}
	workspace, err := a.store.Get(input.WorkspaceID)
	if err != nil || workspace.Kind != "workspaces" || !x.can(workspace, "projects.create") {
		forbidden(w)
		return
	}
	dir, err := os.MkdirTemp(a.data, "detect-git-")
	if err != nil {
		fail(w, 500, "could not prepare source checkout")
		return
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	source := Record{WorkspaceID: workspace.ID, GitURL: strings.TrimSpace(input.GitURL), GitToken: input.GitToken, Branch: strings.TrimSpace(input.Branch), GitHub: input.GitHub}
	switch {
	case archiveID != "":
		err = a.unpackSourceArchive(archiveID, dir)
	case source.GitHub != nil:
		err = a.cloneGitHubPreview(ctx, source, x, dir)
	default:
		if source.Branch == "" {
			source.Branch = "main"
		}
		err = a.cloneGit(ctx, source, dir, nil)
	}
	if err != nil {
		fail(w, 400, "could not check out the repository; check its URL, branch, and access")
		return
	}
	candidates, err := projectCandidates(dir, Record{BuildType: "auto", RootDir: "."})
	if err != nil {
		fail(w, 400, "no automatic pipeline found; check the repository or configure a pipeline after creating the project")
		return
	}
	names := map[string]string{}
	for _, template := range pipeline.Templates() {
		names[template.ID] = template.Name
	}
	type preview struct {
		Root              string `json:"root_dir"`
		Name              string `json:"name"`
		CheckStaticOutput bool   `json:"check_static_output,omitempty"`
		Template          string `json:"template"`
	}
	result := make([]preview, 0, len(candidates))
	for _, candidate := range candidates {
		name := names[candidate.Template]
		if name == "" {
			name = candidate.Template
		}
		result = append(result, preview{candidate.RootDir, name, candidate.CheckStaticOutput, candidate.Template})
	}
	reply(w, 200, result)
}

type externalRootPreview struct {
	Root    string                    `json:"root_dir"`
	Configs []pipeline.ExternalConfig `json:"configs"`
}

func (a *Server) externalConfigAPI(w http.ResponseWriter, r *http.Request, x *access, project Record) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	if !x.can(project, "project.settings") {
		forbidden(w)
		return
	}
	source, err := a.projectSource(Record{ProjectID: project.ID, Owner: project.Owner})
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := a.store.Tx(func(tx *store.Tx) error {
		strategy, err := readStrategy(tx, project.ID)
		if err != nil {
			return err
		}
		if strategy.Kind == "compose" {
			source.ComposeConfig = []byte("{}")
		}
		env, err := tx.ProductionEnvironment(project.ID)
		if err != nil {
			return err
		}
		if env.SourceRef != nil && source.SourceArchiveID == "" {
			source.Branch = *env.SourceRef
		}
		inputs, err := tx.EnvironmentInputs(env.ID)
		if err != nil {
			return err
		}
		for key, value := range inputs["runtime"] {
			if source.Env == nil {
				source.Env = map[string]string{}
			}
			source.Env[key] = value
		}
		return nil
	}); err != nil {
		fail(w, 500, "could not read project deployment settings")
		return
	}
	dir, err := os.MkdirTemp(a.data, "external-config-")
	if err != nil {
		fail(w, 500, "could not prepare source checkout")
		return
	}
	defer os.RemoveAll(dir)
	if err := a.clone(source, dir, nil); err != nil {
		fail(w, 400, "could not check out project source")
		return
	}
	candidates, err := discoverProjectCandidates(dir, source, true)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	result := make([]externalRootPreview, 0)
	for _, candidate := range candidates {
		if len(candidate.External) != 0 {
			if len(source.ComposeConfig) != 0 {
				for i := range candidate.External {
					config := &candidate.External[i]
					config.Warnings = append(config.Warnings, "External configuration is not applied to Docker Compose deployments.")
					for j := range config.Fields {
						config.Fields[j].Source, config.Fields[j].Value = "compose", nil
					}
				}
			}
			result = append(result, externalRootPreview{candidate.RootDir, candidate.External})
		}
	}
	reply(w, 200, result)
}

func (a *Server) detectAPI(w http.ResponseWriter, r *http.Request, x *access) {
	var v Record
	if decode(w, r, &v) != nil || v.ProjectID == "" || v.GitURL != "" || v.GitToken != "" || v.Branch != "" || v.GitHub != nil || v.SourceArchiveID != "" || v.SourceArchive != "" {
		fail(w, 400, "detect requires project_id; configure the source on the project")
		return
	}
	project := x.project(v.ProjectID)
	if !x.can(project, "project.settings") {
		fail(w, 400, "project source unavailable")
		return
	}
	source, e := a.projectSource(Record{ProjectID: v.ProjectID, Owner: project.Owner})
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	dir, e := os.MkdirTemp(a.data, "detect-")
	if e != nil {
		fail(w, 500, e.Error())
		return
	}
	defer os.RemoveAll(dir)
	if e = a.clone(source, dir, nil); e != nil {
		if source.GitHub != nil || source.SourceArchiveID != "" {
			fail(w, 400, e.Error())
			return
		}
		fail(w, 400, "clone failed")
		return
	}
	candidates := []pipelineCandidate{}
	roots := []string{"."}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			roots = append(roots, entry.Name())
		}
	}
	for _, relative := range roots {
		root := filepath.Join(dir, relative)
		kind := pipeline.DetectTemplate(root)
		if kind == "" {
			continue
		}
		checkStaticOutput := kind == "node" && nodeStaticCandidate(root)
		c, err := resolvedCandidate(root, relative, kind, Record{})
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		c.CheckStaticOutput = checkStaticOutput
		candidates = append(candidates, c)
	}
	reply(w, 200, candidates)
}
