package server

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/detect"
	"github.com/sammwyy/startship/internal/store"
)

type buildBotProjectInput struct {
	Name          string               `json:"name"`
	GitURL        string               `json:"git_url"`
	GitHub        *store.GitHubSource  `json:"github"`
	Branch        string               `json:"branch"`
	WebhookSecret string               `json:"webhook_secret"`
	BuildBot      store.BuildBotConfig `json:"build_bot"`
}

func (a *Server) getBuildBot(workspace, id string) (Record, error) {
	r, err := a.store.Get(id)
	if err != nil || r.Kind != buildBotProjectKind || r.WorkspaceID != workspace || r.BuildBot == nil {
		return Record{}, errors.New("Build Bot project not found")
	}
	return r, nil
}

func buildBotProjectView(r Record, editable bool) Record {
	r.GitURL = detect.ScrubGitURL(r.GitURL)
	if !editable {
		r.WebhookSecret = ""
		c := *r.BuildBot
		c.Tasks = nil
		r.BuildBot = &c
	}
	return r
}

func (a *Server) makeBuildBotProject(workspace, old Record, in buildBotProjectInput, x *access) (Record, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 60 {
		return Record{}, errors.New("project name must be 1–60 characters")
	}
	if err := validateBuildBotConfig(&in.BuildBot); err != nil {
		return Record{}, err
	}
	r := Record{ID: old.ID, Kind: buildBotProjectKind, Owner: workspace.Owner, Parent: workspace.ID,
		WorkspaceID: workspace.ID, Name: in.Name, GitURL: strings.TrimSpace(in.GitURL), GitHub: in.GitHub,
		Branch: strings.TrimSpace(in.Branch), BuildBot: &in.BuildBot, Created: old.Created}
	if r.ID == "" {
		r.ID, r.Created = randomID(), time.Now()
	}
	if r.GitHub != nil {
		if !x.at(workspace.ID, "")["integrations.view"] {
			return Record{}, errors.New("you need permission to view workspace integrations to select a GitHub repository")
		}
		src, err := a.buildBotGitHubSource(r)
		if err != nil {
			return Record{}, err
		}
		r.GitHub.Repository = src.repository
		r.GitURL = ""
		if r.Branch == "" {
			if err := a.store.DB.QueryRow("SELECT default_branch FROM github_repositories WHERE integration_id=? AND repository_id=?",
				src.integration, src.repositoryID).Scan(&r.Branch); err != nil {
				return Record{}, err
			}
		}
	} else {
		u, err := url.Parse(r.GitURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path == "" || u.ForceQuery {
			return Record{}, errors.New("enter an HTTPS repository URL without credentials, query or fragment")
		}
		if r.BuildBot.GitHubStatus || r.BuildBot.GitHubRelease {
			return Record{}, errors.New("GitHub status and releases require a GitHub App repository")
		}
		r.WebhookSecret = in.WebhookSecret
		if r.WebhookSecret == "" {
			r.WebhookSecret = old.WebhookSecret
		}
		if r.WebhookSecret == "" {
			r.WebhookSecret = randomID()
		}
		if len(r.WebhookSecret) > 256 || strings.ContainsAny(r.WebhookSecret, "\r\n\x00") {
			return Record{}, errors.New("invalid webhook secret")
		}
	}
	if r.Branch == "" {
		r.Branch = "main"
	}
	if !buildBotRef(r.Branch) {
		return Record{}, errors.New("invalid default branch")
	}
	return r, nil
}

func (a *Server) buildBotAPI(w http.ResponseWriter, r *http.Request, p []string, x *access) bool {
	if len(p) < 4 || p[1] != "workspaces" || p[3] != "build-bots" {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if _, err := bufferMutationBody(w, r, mutationBodyLimit); err != nil {
			fail(w, 400, "invalid Build Bot request")
			return true
		}
		a.transferMu.Lock()
		defer a.transferMu.Unlock()
	}
	workspace, err := a.store.Get(p[2])
	if err != nil || workspace.Kind != "workspaces" || !x.visible(workspace) {
		fail(w, 404, "workspace not found")
		return true
	}
	perms := x.at(workspace.ID, "")
	editable := perms["workspace.manage"]
	if !perms["project.view"] || r.Method != http.MethodGet && r.Method != http.MethodHead && !editable {
		forbidden(w)
		return true
	}
	var project Record
	if len(p) > 4 && !(len(p) == 5 && p[4] == "repositories") {
		project, err = a.getBuildBot(workspace.ID, p[4])
		if err != nil {
			fail(w, 404, err.Error())
			return true
		}
	}
	switch {
	case len(p) == 4 && r.Method == http.MethodGet:
		items, err := a.store.BuildBotRecords(buildBotProjectKind, workspace.ID)
		if err != nil {
			fail(w, 500, "Build Bot projects unavailable")
			break
		}
		for i, item := range items {
			items[i] = buildBotProjectView(item, editable)
		}
		reply(w, 200, items)
	case len(p) == 5 && p[4] == "repositories" && r.Method == http.MethodGet:
		if !editable || !perms["integrations.view"] {
			forbidden(w)
			break
		}
		items, err := a.buildBotRepositories(workspace.ID)
		if err != nil {
			fail(w, 500, "GitHub repositories unavailable")
			break
		}
		reply(w, 200, items)
	case len(p) == 5 && project.ID != "" && r.Method == http.MethodGet:
		reply(w, 200, buildBotProjectView(project, editable))
	case len(p) == 4 && r.Method == http.MethodPost || len(p) == 5 && project.ID != "" && r.Method == http.MethodPut:
		var in buildBotProjectInput
		if decode(w, r, &in) != nil {
			fail(w, 400, "invalid Build Bot settings")
			break
		}
		item, err := a.makeBuildBotProject(workspace, project, in, x)
		if err != nil {
			fail(w, 400, err.Error())
			break
		}
		if err := a.store.Save(item); err != nil {
			fail(w, 500, "could not save Build Bot project")
			break
		}
		status, operation := 200, "build_bot.update"
		if project.ID == "" {
			status, operation = 201, "build_bot.create"
		}
		a.audit(r.Context(), x.uid, operation, item.Name, scopeWorkspace, workspace.ID, nil)
		reply(w, status, item)
	case len(p) == 6 && p[5] == "runs" && r.Method == http.MethodPost:
		a.startBuildBot(w, r, project, x.uid)
	case len(p) == 6 && p[5] == "runs" && r.Method == http.MethodGet:
		items, err := a.buildBotRuns(project)
		if err != nil {
			fail(w, 500, "Build Bot runs unavailable")
			break
		}
		reply(w, 200, items)
	case len(p) == 7 && p[5] == "runs" && r.Method == http.MethodGet:
		run, err := a.store.Get(p[6])
		if err != nil || run.Kind != buildBotRunKind || run.Parent != project.ID {
			fail(w, 404, "Build Bot run not found")
			break
		}
		reply(w, 200, run)
	case len(p) >= 6 && p[5] == "artifacts" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		download := r.Clone(r.Context())
		download.URL.Path = "/artifacts/" + strings.Join(append([]string{workspace.ID, project.ID}, p[6:]...), "/")
		a.serveBuildBotArtifacts(w, download)
	case len(p) == 5 && project.ID != "" && r.Method == http.MethodDelete:
		if err := a.deleteBuildBot(project); err != nil {
			fail(w, 409, err.Error())
			break
		}
		a.audit(r.Context(), x.uid, "build_bot.delete", project.Name, scopeWorkspace, workspace.ID, nil)
		reply(w, 200, map[string]bool{"deleted": true})
	default:
		fail(w, 405, "method not allowed")
	}
	return true
}

func (a *Server) startBuildBot(w http.ResponseWriter, r *http.Request, project Record, user string) {
	var in struct {
		Branch  string `json:"branch"`
		Tag     string `json:"tag"`
		Version string `json:"version"`
	}
	if decode(w, r, &in) != nil || in.Branch != "" && in.Tag != "" {
		fail(w, 400, "select a branch or a tag, not both")
		return
	}
	if in.Branch == "" {
		in.Branch = project.Branch
	}
	ref := "refs/heads/" + in.Branch
	if in.Tag != "" {
		ref = "refs/tags/" + in.Tag
	}
	if !buildBotRef(in.Branch) || in.Tag != "" && !buildBotRef(in.Tag) {
		fail(w, 400, "invalid branch or tag")
		return
	}
	if project.BuildBot.Version == "manual" && !buildBotSegment.MatchString(in.Version) {
		fail(w, 400, "provide a URL-safe manual version")
		return
	}
	run, _, err := a.queueBuildBot(project, store.BuildBotResult{Ref: ref, Tag: in.Tag, Version: in.Version}, "")
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	a.audit(r.Context(), user, "build_bot.run", project.Name, scopeWorkspace, project.WorkspaceID, nil)
	reply(w, 202, run)
}

func (a *Server) buildBotRuns(project Record) ([]Record, error) {
	items, err := a.store.BuildBotRecords(buildBotRunKind, project.ID)
	if len(items) > 100 {
		items = items[:100]
	}
	for i := range items {
		items[i].Log = ""
	}
	return items, err
}

func (a *Server) deleteBuildBot(project Record) error {
	a.buildBotMu.Lock()
	defer a.buildBotMu.Unlock()
	runs, err := a.store.BuildBotRecords(buildBotRunKind, project.ID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Status == "queued" || run.Status == "running" {
			return errors.New("wait for active builds to finish")
		}
	}
	if err := a.store.Tx(func(tx *store.Tx) error {
		if _, err := tx.Exec("DELETE FROM records WHERE kind=? AND parent=?", buildBotRunKind, project.ID); err != nil {
			return err
		}
		return tx.Delete(project)
	}); err != nil {
		return err
	}
	return os.RemoveAll(a.buildBotRoot(project.WorkspaceID, project.ID))
}
