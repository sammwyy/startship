package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) buildBotGitHubSource(project Record) (githubSourceAccess, error) {
	ref := project.GitHub
	src := githubSourceAccess{integration: ref.IntegrationID, workspace: project.WorkspaceID, repositoryID: ref.RepositoryID}
	err := a.store.DB.QueryRow(`SELECT i.installation_id,r.full_name FROM github_integrations i
		JOIN github_repositories r ON r.integration_id=i.id
		WHERE i.id=? AND i.workspace_id=? AND i.status='active' AND r.repository_id=? AND r.available=1`,
		src.integration, src.workspace, src.repositoryID).Scan(&src.installation, &src.repository)
	if err != nil || !githubRepoName.MatchString(src.repository) {
		return src, errors.New("select an available repository from an active workspace GitHub integration")
	}
	return src, nil
}

func (a *Server) buildBotRepositories(workspace string) ([]githubRepositoryEntry, error) {
	integrations, err := a.githubIntegrations(workspace)
	if err != nil {
		return nil, err
	}
	out := []githubRepositoryEntry{}
	for _, i := range integrations {
		if i.Status != "active" {
			continue
		}
		items, err := a.githubRepositoryList(i.ID)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item.Available {
				out = append(out, item)
			}
		}
	}
	return out, nil
}

func (a *Server) buildBotGitHubToken(ctx context.Context, src githubSourceAccess, permissions map[string]string) (string, error) {
	g, err := a.githubApp()
	if err != nil {
		return "", err
	}
	jwt, err := g.jwt()
	if err != nil {
		return "", err
	}
	var result struct{ Token string }
	err = a.githubRequest(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", src.installation), jwt,
		map[string]any{"repository_ids": []int64{src.repositoryID}, "permissions": permissions}, &result)
	if err == nil && result.Token == "" {
		err = errors.New("GitHub returned an empty installation token")
	}
	return result.Token, err
}

func buildBotPush(project Record, kind, delivery string, event githubWebhookEvent) (store.BuildBotResult, bool) {
	out := store.BuildBotResult{Ref: event.Ref, Delivery: delivery}
	if kind != "push" || event.Deleted || !githubSHA(event.After) || strings.Trim(event.After, "0") == "" {
		return out, false
	}
	trigger := project.BuildBot.Trigger
	if tag, ok := strings.CutPrefix(event.Ref, "refs/tags/"); ok {
		out.Tag = tag
		return out, (trigger == "tag" || trigger == "both") && buildBotRef(tag)
	}
	return out, (trigger == "push" || trigger == "both") && event.Ref == "refs/heads/"+project.Branch
}

func (a *Server) buildBotWebhook(w http.ResponseWriter, r *http.Request, project Record) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil || project.WebhookSecret == "" || !verifySignature(project.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		fail(w, 401, "invalid signature")
		return
	}
	kind, delivery := r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
	if kind == "ping" {
		reply(w, 200, map[string]bool{"ok": true})
		return
	}
	var event githubWebhookEvent
	if delivery == "" || len(delivery) > 128 || json.Unmarshal(body, &event) != nil {
		fail(w, 400, "invalid GitHub delivery")
		return
	}
	if remote, err := url.Parse(project.GitURL); err == nil && strings.EqualFold(remote.Hostname(), "github.com") &&
		!strings.EqualFold(strings.TrimSuffix(strings.Trim(remote.Path, "/"), ".git"), event.Repository.Name) {
		fail(w, 400, "repository does not match this Build Bot project")
		return
	}
	in, matched := buildBotPush(project, kind, delivery, event)
	if !matched {
		reply(w, 200, map[string]bool{"ignored": true})
		return
	}
	run, queued, err := a.queueBuildBot(project, in, event.After)
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	if !queued {
		reply(w, 200, map[string]bool{"duplicate": true})
		return
	}
	reply(w, 202, map[string]string{"id": run.ID})
}

func (a *Server) dispatchBuildBotGitHub(workspace, integration, delivery, kind string, event githubWebhookEvent) error {
	if kind != "push" {
		return nil
	}
	projects, err := a.store.BuildBotRecords(buildBotProjectKind, workspace)
	if err != nil {
		return err
	}
	for _, p := range projects {
		if p.GitHub == nil || p.GitHub.IntegrationID != integration || p.GitHub.RepositoryID != event.Repository.ID {
			continue
		}
		if in, matched := buildBotPush(p, kind, delivery, event); matched {
			if _, _, err := a.queueBuildBot(p, in, event.After); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *Server) buildBotGitHubStatus(ctx context.Context, project, run Record, state string) error {
	src, err := a.buildBotGitHubSource(project)
	if err != nil {
		return err
	}
	token, err := a.buildBotGitHubToken(ctx, src, map[string]string{"statuses": "write"})
	if err != nil {
		return fmt.Errorf("request Commit statuses write permission: %w", err)
	}
	body := map[string]string{"state": state, "context": "Startship / Build Bot / " + project.Name}
	if a.dashboardDomain != "" {
		body["target_url"] = "https://" + a.dashboardDomain + "/#/workspace/" + project.WorkspaceID + "/build-bot/" + project.ID + "/runs?run=" + run.ID
	}
	var response any
	return a.githubRequest(ctx, "POST", "/repos/"+src.repository+"/statuses/"+run.Commit, token, body, &response)
}

func (a *Server) publishBuildBotRelease(ctx context.Context, project, run Record, dir string) error {
	src, err := a.buildBotGitHubSource(project)
	if err != nil {
		return err
	}
	token, err := a.buildBotGitHubToken(ctx, src, map[string]string{"contents": "write"})
	if err != nil {
		return fmt.Errorf("request Contents write permission: %w", err)
	}
	assets := map[string]bool{}
	for _, artifact := range run.BuildResult.Artifacts {
		name := path.Base(artifact.Path)
		if assets[name] {
			return fmt.Errorf("release assets must have unique filenames: %s", name)
		}
		assets[name] = true
	}
	var release struct {
		ID     int64
		Assets []struct{ Name, Digest string }
	}
	endpoint := "/repos/" + src.repository + "/releases"
	tag := run.BuildResult.Tag
	var commit struct{ SHA string }
	if err := a.githubRequest(ctx, "GET", "/repos/"+src.repository+"/commits/"+url.PathEscape("tags/"+tag), token, nil, &commit); err != nil {
		return err
	}
	if commit.SHA != run.Commit {
		return errors.New("the tag no longer points to the built commit")
	}
	err = a.githubRequest(ctx, "GET", endpoint+"/tags/"+url.PathEscape(tag), token, nil, &release)
	var response githubResponseError
	if errors.As(err, &response) && response.status == http.StatusNotFound {
		err = a.githubRequest(ctx, "POST", endpoint, token, map[string]string{"tag_name": tag, "name": tag, "target_commitish": run.Commit}, &release)
	}
	if err != nil {
		return err
	}
	if release.ID <= 0 {
		return errors.New("GitHub did not return a release ID")
	}
	for _, artifact := range run.BuildResult.Artifacts {
		name := path.Base(artifact.Path)
		alreadyUploaded := false
		for _, existing := range release.Assets {
			if existing.Name != name {
				continue
			}
			if existing.Digest != "sha256:"+artifact.SHA256 {
				return fmt.Errorf("release asset %q exists with a different or unavailable checksum", name)
			}
			alreadyUploaded = true
			break
		}
		if alreadyUploaded {
			continue
		}
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(artifact.Path)))
		if err != nil {
			return err
		}
		err = a.uploadBuildBotAsset(ctx, endpoint, release.ID, name, token, artifact.Bytes, f)
		f.Close()
		if err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
	}
	return nil
}

func (a *Server) uploadBuildBotAsset(ctx context.Context, endpoint string, releaseID int64, name, token string, size int64, file io.Reader) error {
	base := a.githubAPIBase
	if base == "" {
		base = "https://uploads.github.com"
	}
	target := fmt.Sprintf("%s%s/%d/assets?name=%s", base, endpoint, releaseID, url.QueryEscape(name))
	req, err := http.NewRequestWithContext(ctx, "POST", target, file)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	client := &http.Client{CheckRedirect: githubHTTP.CheckRedirect}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("GitHub upload unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return githubResponseError{res.StatusCode}
	}
	return nil
}
