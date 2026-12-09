package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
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
	After       string `json:"after,omitempty"`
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
	Sender       *githubAccount `json:"sender,omitempty"`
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

func (a *Server) declarativePushAllowed(project Record, environment, branch string, event githubWebhookEvent) bool {
	var filters store.WebhookFilters
	if project.WebhookFilters != nil {
		filters = *project.WebhookFilters
	}
	active := project.Active
	if environment != "" {
		active = ""
		_ = a.store.Tx(func(tx *store.Tx) error {
			d, err := tx.ActiveDeployment(environment)
			active = d.ID
			return err
		})
	}
	release, err := a.store.Get(active)
	if err != nil || len(release.ContainerReleases) == 0 {
		return webhookPushAllowed(&filters, branch, event)
	}
	for _, id := range release.ContainerReleases {
		revision, err := a.store.Get(id)
		if err != nil || revision.Pipeline == nil {
			if webhookPushAllowed(&filters, branch, event) {
				return true
			}
			continue
		}
		d := revision.Pipeline.Deploy
		effective := filters
		if d.WatchSource == "startship.yaml" {
			effective.IncludePaths = nil
		}
		if !webhookPushAllowed(&effective, branch, event) {
			continue
		}
		if (d.WatchSource == "external" && filters.IncludePaths == nil || d.WatchSource == "startship.yaml") &&
			!declarativeWatchedChange(revision.RootDir, d.WatchPatterns, event) {
			continue
		}
		return true
	}
	return false
}

func declarativeWatchedChange(root string, patterns []string, event githubWebhookEvent) bool {
	if len(patterns) == 0 {
		return true
	}
	files := map[string]bool{}
	addFiles := func(commit githubCommit) {
		for _, changes := range [][]string{commit.Added, commit.Modified, commit.Removed} {
			for _, file := range changes {
				files[file] = true
			}
		}
	}
	for _, commit := range event.Commits {
		addFiles(commit)
	}
	if event.HeadCommit != nil {
		addFiles(*event.HeadCommit)
	}
	root = filepath.ToSlash(filepath.Clean(root))
	for file := range files {
		if file == "startship.yaml" {
			return true
		}
		if root != "." {
			if !strings.HasPrefix(file, root+"/") {
				continue
			}
			file = strings.TrimPrefix(file, root+"/")
		}
		switch file {
		case "startship.yaml", "railway.toml", "railway.json":
			return true
		}
		matched := true
		for _, pattern := range patterns {
			if !strings.HasPrefix(pattern, "!") {
				matched = false
				break
			}
		}
		for _, rule := range patterns {
			pattern := strings.TrimPrefix(rule, "!")
			anchored := strings.HasPrefix(pattern, "/")
			pattern = strings.Trim(pattern, "/")
			hit := webhookGlob(pattern, file) || webhookGlob(pattern+"/**", file)
			if !anchored && !strings.Contains(pattern, "/") {
				hit = hit || webhookGlob("**/"+pattern, file) || webhookGlob("**/"+pattern+"/**", file)
			}
			if hit {
				matched = !strings.HasPrefix(rule, "!")
			}
		}
		if matched {
			return true
		}
	}
	return len(files) == 0
}

var githubAppEvents = map[string]bool{"installation": true, "installation_repositories": true, "push": true, "delete": true, "pull_request": true}

// githubAppWebhook is the singleton ingress for the platform GitHub App. It only
// verifies, records and acknowledges deliveries; routing happens in the dispatcher.
func (a *Server) githubAppWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		fail(w, 405, "method not allowed")
		return
	}
	g, err := a.githubApp()
	if err != nil {
		fail(w, 404, "GitHub App not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil || !verifySignature(g.Secret, body, r.Header.Get("X-Hub-Signature-256")) {
		fail(w, 401, "invalid signature")
		return
	}
	kind := r.Header.Get("X-GitHub-Event")
	if kind == "ping" {
		reply(w, 200, map[string]bool{"ok": true})
		return
	}
	if !githubAppEvents[kind] {
		reply(w, 200, map[string]bool{"ignored": true})
		return
	}
	delivery := r.Header.Get("X-GitHub-Delivery")
	if delivery == "" || len(delivery) > 128 {
		fail(w, 400, "missing or invalid GitHub delivery ID")
		return
	}
	var event githubWebhookEvent
	if json.Unmarshal(body, &event) != nil || event.Installation.ID <= 0 {
		fail(w, 400, "invalid GitHub event")
		return
	}
	event.Sender = nil
	payload, _ := json.Marshal(event)
	var repo any
	if event.Repository.ID > 0 {
		repo = event.Repository.ID
	}
	now := time.Now()
	a.store.DB.Exec("DELETE FROM github_deliveries WHERE state IN ('processed','failed') AND received_at<?", now.Add(-7*24*time.Hour).Unix())
	result, err := a.store.DB.Exec("INSERT OR IGNORE INTO github_deliveries(delivery_id,installation_id,repository_id,event,payload,received_at,state) VALUES(?,?,?,?,?,?,'queued')", delivery, event.Installation.ID, repo, kind, string(payload), now.Unix())
	if err != nil {
		fail(w, 500, "could not record GitHub delivery")
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		reply(w, 200, map[string]bool{"duplicate": true})
		return
	}
	a.wakeGitHubDispatcher()
	reply(w, 202, map[string]bool{"queued": true})
}

func (a *Server) wakeGitHubDispatcher() {
	if a.githubWake != nil {
		select {
		case a.githubWake <- struct{}{}:
		default:
		}
	}
}

func (a *Server) runGitHubDispatcher(ctx context.Context) {
	a.githubWake = make(chan struct{}, 1)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		a.processGitHubDeliveries(ctx)
		select {
		case <-ctx.Done():
			return
		case <-a.githubWake:
		case <-ticker.C:
		}
	}
}

const githubDeliveryAttempts = 6

// processGitHubDeliveries leases and handles every delivery that is ready.
func (a *Server) processGitHubDeliveries(ctx context.Context) {
	for ctx.Err() == nil {
		now := time.Now().Unix()
		var id, kind, payload string
		var installation int64
		var attempts int
		err := a.store.DB.QueryRow(`UPDATE github_deliveries SET state='processing',lease_until=?,attempts=attempts+1
			WHERE delivery_id=(SELECT delivery_id FROM github_deliveries WHERE state='queued' AND COALESCE(retry_at,0)<=? OR state='processing' AND lease_until<? ORDER BY received_at LIMIT 1)
			RETURNING delivery_id,installation_id,event,payload,attempts`, now+300, now, now).Scan(&id, &installation, &kind, &payload, &attempts)
		if err != nil {
			return
		}
		var event githubWebhookEvent
		err = json.Unmarshal([]byte(payload), &event)
		if err == nil {
			err = a.handleGitHubDelivery(ctx, id, kind, event)
		}
		switch {
		case err == nil:
			a.store.DB.Exec("UPDATE github_deliveries SET state='processed',lease_until=NULL,error='' WHERE delivery_id=? AND state='processing'", id)
		case attempts >= githubDeliveryAttempts:
			a.store.DB.Exec("UPDATE github_deliveries SET state='failed',lease_until=NULL,error=? WHERE delivery_id=? AND state='processing'", err.Error(), id)
		default:
			a.store.DB.Exec("UPDATE github_deliveries SET state='queued',lease_until=NULL,retry_at=?,error=? WHERE delivery_id=? AND state='processing'", now+int64(10<<attempts), err.Error(), id)
		}
	}
}

func (a *Server) handleGitHubDelivery(ctx context.Context, delivery, kind string, event githubWebhookEvent) error {
	var integration, workspace, status string
	err := a.store.DB.QueryRow("SELECT id,workspace_id,status FROM github_integrations WHERE registration_id=1 AND installation_id=?", event.Installation.ID).Scan(&integration, &workspace, &status)
	if errors.Is(err, sql.ErrNoRows) || err == nil && status == "disconnected" {
		return nil
	}
	if err != nil {
		return err
	}
	if kind == "installation" || kind == "installation_repositories" {
		// Reconcile against GitHub's current view so stale or out-of-order events cannot regress state.
		return a.refreshGitHubIntegration(ctx, integration)
	}
	if status != "active" || event.Repository.ID <= 0 {
		return nil
	}
	if kind == "pull_request" && event.PullRequest.Head.Repo != nil && event.PullRequest.Head.Repo.ID != event.Repository.ID {
		return nil
	}
	if kind == "push" && !githubSHA(event.After) && !event.Deleted {
		return nil
	}
	var available bool
	if a.store.DB.QueryRow("SELECT available FROM github_repositories WHERE integration_id=? AND repository_id=?", integration, event.Repository.ID).Scan(&available) != nil || !available {
		return nil
	}
	if githubRepoName.MatchString(event.Repository.Name) {
		err := a.store.Tx(func(tx *store.Tx) error {
			if _, err := tx.Exec("UPDATE github_repositories SET full_name=? WHERE integration_id=? AND repository_id=? AND full_name<>?", event.Repository.Name, integration, event.Repository.ID, event.Repository.Name); err != nil {
				return err
			}
			return syncGitHubSourceNames(tx, integration)
		})
		if err != nil {
			return err
		}
	}
	rows, err := a.store.DB.Query("SELECT project_id FROM project_sources WHERE kind='github' AND integration_id=? AND repository_id=? AND workspace_id=?", integration, event.Repository.ID, workspace)
	if err != nil {
		return err
	}
	var projects []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			projects = append(projects, id)
		}
	}
	rows.Close()
	a.transferMu.Lock()
	defer a.transferMu.Unlock()
	failed := 0
	for _, id := range projects {
		project, err := a.store.Get(id)
		if err != nil || project.Kind != "projects" {
			continue
		}
		status, _ := a.handleGitHubEvent(ctx, project, kind, event, delivery)
		if status >= 500 {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d project(s) could not handle the GitHub delivery", failed)
	}
	return a.dispatchBuildBotGitHub(workspace, integration, delivery, kind, event)
}
