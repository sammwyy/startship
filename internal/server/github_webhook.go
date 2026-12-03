package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

type githubCommit struct {
	Message                  string
	Added, Modified, Removed []string
}

type githubWebhookEvent struct {
	Ref         string
	RefType     string `json:"ref_type"`
	Deleted     bool
	Action      string
	HeadCommit  *githubCommit `json:"head_commit"`
	Commits     []githubCommit
	PullRequest struct {
		Head struct {
			Ref  string
			Repo *githubRepository
		}
	} `json:"pull_request"`
	Repository   githubRepository
	Installation githubInstallation
}

func validateWebhookFilters(f *store.WebhookFilters) error {
	if f == nil {
		return nil
	}
	for _, group := range [][]string{f.Branches, f.IncludePaths, f.ExcludePaths} {
		if len(group) > 100 {
			return errors.New("at most 100 patterns are allowed per webhook filter")
		}
		for _, pattern := range group {
			if pattern == "" || len(pattern) > 256 {
				return errors.New("webhook glob patterns must contain 1–256 characters")
			}
			for _, part := range strings.Split(pattern, "/") {
				if _, err := path.Match(part, ""); err != nil {
					return errors.New("invalid webhook glob: " + pattern)
				}
			}
		}
	}
	if f.SkipMarkers != nil {
		if len(*f.SkipMarkers) > 100 {
			return errors.New("at most 100 webhook skip markers are allowed")
		}
		for _, marker := range *f.SkipMarkers {
			if strings.TrimSpace(marker) == "" || len(marker) > 256 {
				return errors.New("webhook skip markers must contain 1–256 characters")
			}
		}
	}
	return nil
}

func webhookGlob(pattern, value string) bool {
	patterns, parts := strings.Split(pattern, "/"), strings.Split(value, "/")
	positions := make([]bool, len(parts)+1)
	positions[0] = true
	for _, p := range patterns {
		if p == "**" {
			for i := 1; i < len(positions); i++ {
				positions[i] = positions[i] || positions[i-1]
			}
			continue
		}
		for i := len(parts); i > 0; i-- {
			matched, _ := path.Match(p, parts[i-1])
			positions[i] = positions[i-1] && matched
		}
		positions[0] = false
	}
	return positions[len(parts)]
}

func webhookMatches(patterns []string, value string) bool {
	for _, pattern := range patterns {
		if webhookGlob(pattern, value) {
			return true
		}
	}
	return false
}

func webhookPushAllowed(f *store.WebhookFilters, branch string, e githubWebhookEvent) bool {
	markers := []string{"[skip ci]", "[ci skip]"}
	if f != nil && f.SkipMarkers != nil {
		markers = *f.SkipMarkers
	}
	if e.HeadCommit != nil {
		message := strings.ToLower(e.HeadCommit.Message)
		for _, marker := range markers {
			if strings.Contains(message, strings.ToLower(marker)) {
				return false
			}
		}
	}
	if f == nil {
		return true
	}
	if len(f.Branches) > 0 && !webhookMatches(f.Branches, branch) {
		return false
	}
	if len(f.IncludePaths) == 0 && len(f.ExcludePaths) == 0 {
		return true
	}
	commits := e.Commits
	if e.HeadCommit != nil {
		commits = append(append([]githubCommit(nil), commits...), *e.HeadCommit)
	}
	for _, commit := range commits {
		for _, paths := range [][]string{commit.Added, commit.Modified, commit.Removed} {
			for _, file := range paths {
				if (len(f.IncludePaths) == 0 || webhookMatches(f.IncludePaths, file)) && !webhookMatches(f.ExcludePaths, file) {
					return true
				}
			}
		}
	}
	return false
}

func (a *Server) githubAppWebhook(w http.ResponseWriter, r *http.Request, hook string) {
	if r.Method != "POST" {
		fail(w, 405, "method not allowed")
		return
	}
	a.transferMu.Lock()
	defer a.transferMu.Unlock()
	g, err := a.githubApp("hook_id", hook)
	if err != nil {
		fail(w, 404, "GitHub App not found")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 25<<20))
	if err != nil || !verifySignature(g.Secret, body, r.Header.Get("X-Hub-Signature-256")) {
		fail(w, 401, "invalid signature")
		return
	}
	var event githubWebhookEvent
	if json.Unmarshal(body, &event) != nil {
		fail(w, 400, "invalid JSON")
		return
	}
	kind := r.Header.Get("X-GitHub-Event")
	if kind == "ping" {
		reply(w, 200, map[string]bool{"ok": true})
		return
	}
	if kind != "installation" && kind != "installation_repositories" && kind != "push" && kind != "delete" && kind != "pull_request" {
		reply(w, 200, map[string]bool{"ignored": true})
		return
	}
	delivery := r.Header.Get("X-GitHub-Delivery")
	if delivery == "" || len(delivery) > 128 {
		fail(w, 400, "missing or invalid GitHub delivery ID")
		return
	}
	now := time.Now()
	if _, err := a.store.DB.Exec("DELETE FROM github_deliveries WHERE hook_id=? AND received<?", hook, now.Add(-7*24*time.Hour).Unix()); err != nil {
		fail(w, 500, "could not record GitHub delivery")
		return
	}
	result, err := a.store.DB.Exec("INSERT OR IGNORE INTO github_deliveries SELECT hook_id,?,? FROM github_apps WHERE hook_id=?", delivery, now.Unix(), hook)
	if err != nil {
		fail(w, 500, "could not record GitHub delivery")
		return
	}
	if count, _ := result.RowsAffected(); count == 0 {
		reply(w, 200, map[string]bool{"duplicate": true})
		return
	}
	if kind == "installation" || kind == "installation_repositories" {
		if err := a.githubInstallEvent(g, event.Action, event.Installation); err != nil {
			a.store.DB.Exec("DELETE FROM github_deliveries WHERE hook_id=? AND delivery=?", hook, delivery)
			fail(w, 500, "could not update GitHub installation")
			return
		}
		reply(w, 200, map[string]bool{"ok": true})
		return
	}
	if kind == "pull_request" && event.PullRequest.Head.Repo != nil && event.PullRequest.Head.Repo.ID != event.Repository.ID {
		reply(w, 200, map[string]bool{"ignored": true})
		return
	}
	queued, removed, failed := 0, 0, 0
	for _, project := range a.store.List("projects", "") {
		ref := project.GitHub
		if ref == nil || ref.HookID != hook || ref.InstallationID != event.Installation.ID || ref.RepositoryID != event.Repository.ID {
			continue
		}
		status, result := a.handleGitHubEvent(r, project, kind, event)
		flags, _ := result.(map[string]bool)
		switch {
		case status == 202:
			queued++
		case status >= 400:
			failed++
		case flags["deleted"]:
			removed++
		}
	}
	status := 200
	if queued > 0 {
		status = 202
	}
	if failed > 0 {
		status = 500
	}
	reply(w, status, map[string]int{"queued": queued, "deleted": removed, "failed": failed})
}
