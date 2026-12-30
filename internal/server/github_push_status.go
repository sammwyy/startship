package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/detect"
	"github.com/sammwyy/startship/internal/store"
)

type projectGitHubPush struct {
	ReceivedAt       int64  `json:"received_at"`
	Source           string `json:"source"`
	DeliveryID       string `json:"delivery_id,omitempty"`
	Ref              string `json:"ref,omitempty"`
	Branch           string `json:"branch,omitempty"`
	CommitSHA        string `json:"commit_sha,omitempty"`
	Outcome          string `json:"outcome"`
	ReasonCode       string `json:"reason_code"`
	Summary          string `json:"summary"`
	Detail           string `json:"detail,omitempty"`
	DeploymentID     string `json:"deployment_id,omitempty"`
	DeploymentsCount int    `json:"deployments_count,omitempty"`
}

type projectGitHubPendingDelivery struct {
	DeliveryID string `json:"delivery_id"`
	ReceivedAt int64  `json:"received_at"`
	State      string `json:"state"`
	Attempts   int    `json:"attempts"`
}

type projectGitHubPushStatus struct {
	Evidence        string                        `json:"evidence"`
	DeliveryChannel string                        `json:"delivery_channel"`
	MissingReason   string                        `json:"missing_reason,omitempty"`
	MissingDetail   string                        `json:"missing_detail,omitempty"`
	Latest          *projectGitHubPush            `json:"latest,omitempty"`
	PendingDelivery *projectGitHubPendingDelivery `json:"pending_delivery,omitempty"`
}

type pushFilterDecision struct {
	Allowed    bool
	ReasonCode string
	Summary    string
	Detail     string
}

func summarizePatterns(patterns []string) string {
	if len(patterns) == 0 {
		return ""
	}
	const limit = 3
	if len(patterns) <= limit {
		return strings.Join(patterns, ", ")
	}
	return fmt.Sprintf("%s +%d more", strings.Join(patterns[:limit], ", "), len(patterns)-limit)
}

func pluralFile(n int) string {
	if n == 1 {
		return "file"
	}
	return "files"
}

func watchSourceLabel(source string) string {
	if source == "startship.yaml" {
		return "startship.yaml"
	}
	return "external config"
}

func evaluateWebhookPush(f *store.WebhookFilters, branch string, e githubWebhookEvent) pushFilterDecision {
	markers := []string{"[skip ci]", "[ci skip]"}
	if f != nil && f.SkipMarkers != nil {
		markers = *f.SkipMarkers
	}
	if e.HeadCommit != nil {
		message := strings.ToLower(e.HeadCommit.Message)
		for _, marker := range markers {
			if strings.Contains(message, strings.ToLower(marker)) {
				return pushFilterDecision{
					Allowed:    false,
					ReasonCode: "skip_marker",
					Summary:    "Skipped by commit skip marker",
					Detail:     fmt.Sprintf("Head commit matched skip marker %q.", marker),
				}
			}
		}
	}
	if f == nil {
		return pushFilterDecision{Allowed: true}
	}
	if len(f.Branches) > 0 && !webhookMatches(f.Branches, branch) {
		return pushFilterDecision{
			Allowed:    false,
			ReasonCode: "branch_filter",
			Summary:    "Skipped by branch filter",
			Detail:     fmt.Sprintf("Branch %q did not match webhook branch filters (%s).", branch, summarizePatterns(f.Branches)),
		}
	}
	if len(f.IncludePaths) == 0 && len(f.ExcludePaths) == 0 {
		return pushFilterDecision{Allowed: true}
	}
	commits := e.Commits
	if e.HeadCommit != nil {
		commits = append(append([]githubCommit(nil), commits...), *e.HeadCommit)
	}
	seen := map[string]struct{}{}
	included := 0
	for _, commit := range commits {
		for _, paths := range [][]string{commit.Added, commit.Modified, commit.Removed} {
			for _, file := range paths {
				seen[file] = struct{}{}
				inInclude := len(f.IncludePaths) == 0 || webhookMatches(f.IncludePaths, file)
				if inInclude {
					included++
					if !webhookMatches(f.ExcludePaths, file) {
						return pushFilterDecision{Allowed: true}
					}
				}
			}
		}
	}
	total := len(seen)
	if total == 0 {
		return pushFilterDecision{
			Allowed:    false,
			ReasonCode: "path_filter",
			Summary:    "Skipped by path filters",
			Detail:     "Push reported no changed files to match the configured path filters.",
		}
	}
	if len(f.IncludePaths) > 0 && included == 0 {
		return pushFilterDecision{
			Allowed:    false,
			ReasonCode: "path_filter",
			Summary:    "Skipped by path filters",
			Detail:     fmt.Sprintf("None of %d changed %s matched include paths (%s).", total, pluralFile(total), summarizePatterns(f.IncludePaths)),
		}
	}
	return pushFilterDecision{
		Allowed:    false,
		ReasonCode: "path_filter",
		Summary:    "Skipped by path filters",
		Detail:     fmt.Sprintf("All %d changed %s matched exclude paths (%s).", total, pluralFile(total), summarizePatterns(f.ExcludePaths)),
	}
}

func (a *Server) evaluateDeclarativePush(project Record, environment, branch string, event githubWebhookEvent) pushFilterDecision {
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
		return evaluateWebhookPush(&filters, branch, event)
	}
	var firstRejection, watchRejection pushFilterDecision
	for _, id := range release.ContainerReleases {
		revision, err := a.store.Get(id)
		if err != nil || revision.Pipeline == nil {
			dec := evaluateWebhookPush(&filters, branch, event)
			if dec.Allowed {
				return dec
			}
			if firstRejection.ReasonCode == "" {
				firstRejection = dec
			}
			continue
		}
		d := revision.Pipeline.Deploy
		effective := filters
		if d.WatchSource == "startship.yaml" {
			effective.IncludePaths = nil
		}
		dec := evaluateWebhookPush(&effective, branch, event)
		if !dec.Allowed {
			if firstRejection.ReasonCode == "" {
				firstRejection = dec
			}
			continue
		}
		if (d.WatchSource == "external" && filters.IncludePaths == nil || d.WatchSource == "startship.yaml") &&
			!declarativeWatchedChange(revision.RootDir, d.WatchPatterns, event) {
			if watchRejection.ReasonCode == "" {
				watchRejection = pushFilterDecision{
					Allowed:    false,
					ReasonCode: "watch_patterns",
					Summary:    "Skipped by watch patterns",
					Detail:     fmt.Sprintf("No changed files matched %s watch patterns (%s).", watchSourceLabel(d.WatchSource), summarizePatterns(d.WatchPatterns)),
				}
			}
			continue
		}
		return pushFilterDecision{Allowed: true}
	}
	if watchRejection.ReasonCode != "" {
		return watchRejection
	}
	if firstRejection.ReasonCode != "" {
		return firstRejection
	}
	return pushFilterDecision{
		Allowed:    false,
		ReasonCode: "path_filter",
		Summary:    "Skipped by path filters",
		Detail:     "Push did not match this project's active deployment filters.",
	}
}

func normalizePushCommitSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if sha == "" || strings.Trim(sha, "0") == "" {
		return ""
	}
	if len(sha) > 64 {
		sha = sha[:64]
	}
	return sha
}

func (a *Server) publishProjectSource(projectID string) {
	if a.live != nil && projectID != "" {
		a.live.publish(liveEvent{changeKey: "project_source:" + projectID})
	}
}

func (a *Server) recordProjectGitHubPush(projectID string, p projectGitHubPush) {
	if a.store == nil || a.store.DB == nil || projectID == "" {
		return
	}
	if p.ReceivedAt == 0 {
		p.ReceivedAt = time.Now().Unix()
	}
	if p.Source != "github_app" {
		p.Source = "webhook"
	}
	if len(p.DeliveryID) > 128 {
		p.DeliveryID = p.DeliveryID[:128]
	}
	if len(p.Ref) > 256 {
		p.Ref = p.Ref[:256]
	}
	if len(p.Branch) > 256 {
		p.Branch = p.Branch[:256]
	}
	p.CommitSHA = normalizePushCommitSHA(p.CommitSHA)
	if len(p.Detail) > 512 {
		p.Detail = p.Detail[:512]
	}
	_, _ = a.store.DB.Exec(`INSERT INTO project_github_pushes(
			project_id,received_at,source,delivery_id,ref,branch,commit_sha,outcome,reason_code,summary,detail,deployment_id,deployments_count
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(project_id) DO UPDATE SET
			received_at=excluded.received_at,
			source=excluded.source,
			delivery_id=excluded.delivery_id,
			ref=excluded.ref,
			branch=excluded.branch,
			commit_sha=excluded.commit_sha,
			outcome=excluded.outcome,
			reason_code=excluded.reason_code,
			summary=excluded.summary,
			detail=excluded.detail,
			deployment_id=excluded.deployment_id,
			deployments_count=excluded.deployments_count`,
		projectID, p.ReceivedAt, p.Source, p.DeliveryID, p.Ref, p.Branch, p.CommitSHA,
		p.Outcome, p.ReasonCode, p.Summary, p.Detail, p.DeploymentID, p.DeploymentsCount,
	)
	a.publishProjectSource(projectID)
}

func (a *Server) clearProjectGitHubPush(projectID string) {
	if a.store == nil || a.store.DB == nil || projectID == "" {
		return
	}
	_, _ = a.store.DB.Exec("DELETE FROM project_github_pushes WHERE project_id=?", projectID)
	a.publishProjectSource(projectID)
}

func (a *Server) latestProjectGitHubPush(projectID string) (*projectGitHubPush, error) {
	var p projectGitHubPush
	err := a.store.DB.QueryRow(`SELECT received_at,source,delivery_id,ref,branch,commit_sha,outcome,reason_code,summary,detail,deployment_id,deployments_count
		FROM project_github_pushes WHERE project_id=?`, projectID).Scan(
		&p.ReceivedAt, &p.Source, &p.DeliveryID, &p.Ref, &p.Branch, &p.CommitSHA,
		&p.Outcome, &p.ReasonCode, &p.Summary, &p.Detail, &p.DeploymentID, &p.DeploymentsCount,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (a *Server) latestGitHubAppPushDelivery(integrationID string, repositoryID int64) *projectGitHubPendingDelivery {
	if integrationID == "" || repositoryID <= 0 {
		return nil
	}
	var installationID int64
	if err := a.store.DB.QueryRow("SELECT installation_id FROM github_integrations WHERE id=?", integrationID).Scan(&installationID); err != nil {
		return nil
	}
	var d projectGitHubPendingDelivery
	err := a.store.DB.QueryRow(`SELECT delivery_id,received_at,state,attempts
		FROM github_deliveries
		WHERE installation_id=? AND repository_id=? AND event='push'
		ORDER BY received_at DESC LIMIT 1`, installationID, repositoryID).Scan(
		&d.DeliveryID, &d.ReceivedAt, &d.State, &d.Attempts,
	)
	if err != nil {
		return nil
	}
	return &d
}

func (a *Server) projectPushStatus(x *access, project Record, unavailable string) projectGitHubPushStatus {
	status := projectGitHubPushStatus{Evidence: "none"}
	switch {
	case project.SourceArchiveID != "":
		status.DeliveryChannel = "archive"
		status.MissingReason = "not_applicable"
		status.MissingDetail = "ZIP archive sources do not use GitHub webhooks."
		return status
	case project.GitHub != nil:
		status.DeliveryChannel = "github_app"
	case project.GitURL != "":
		status.DeliveryChannel = "webhook"
	default:
		status.DeliveryChannel = "unconfigured"
		status.MissingReason = "source_unconfigured"
		status.MissingDetail = "Connect a Git or GitHub repository to receive push webhooks."
		return status
	}

	latest, _ := a.latestProjectGitHubPush(project.ID)
	if latest != nil && !x.productionAllows(project, "project.view") {
		latest.DeploymentID = ""
	}
	status.Latest = latest

	if project.GitHub != nil {
		if d := a.latestGitHubAppPushDelivery(project.GitHub.IntegrationID, project.GitHub.RepositoryID); d != nil {
			if (d.State == "queued" || d.State == "processing" || d.State == "failed") &&
				(latest == nil || d.ReceivedAt >= latest.ReceivedAt) {
				status.PendingDelivery = d
				if d.State == "failed" {
					status.Evidence = "failed_delivery"
				} else {
					status.Evidence = "pending_delivery"
				}
				return status
			}
		}
	}

	if latest != nil {
		status.Evidence = "recorded"
		return status
	}

	if project.GitHub != nil && unavailable != "" {
		status.MissingReason = "source_unavailable"
		status.MissingDetail = "GitHub source is currently unavailable (" + unavailable + "), so incoming pushes cannot be processed for this project."
		return status
	}

	status.MissingReason = "no_recorded_push"
	if project.GitHub != nil {
		status.MissingDetail = "No signed GitHub App push has been recorded for this project yet. If you already pushed, verify the GitHub App webhook URL is reachable from GitHub and subscribed to push events."
	} else {
		status.MissingDetail = "No signed GitHub push has been recorded for this project yet. If you already pushed, check the webhook URL, secret, and delivery status in GitHub — unsigned or invalid-signature requests are rejected without being recorded."
	}
	return status
}

func (a *Server) projectSourceView(r *http.Request, x *access, project Record) map[string]any {
	v := map[string]any{"kind": "", "branch": project.Branch, "can_manage": x.can(project, "project.source")}
	if r != nil {
		v["webhook_url"] = projectWebhookURL(a.githubPublicBase(r), a.publicWebhookURL(), project.ID)
	}
	unavailable := ""
	switch {
	case project.GitHub != nil:
		v["kind"], v["github"] = "github", project.GitHub
		if _, err := a.githubSourceFor(project.ID); err != nil {
			unavailable = strings.TrimPrefix(err.Error(), errSourceUnavailable.Error()+": ")
			v["unavailable"] = unavailable
		}
	case project.SourceArchiveID != "":
		v["kind"], v["archive"] = "archive", project.SourceArchive
	case project.GitURL != "":
		v["kind"], v["git_url"] = "git", detect.ScrubGitURL(project.GitURL)
	}
	v["push_status"] = a.projectPushStatus(x, project, unavailable)
	return v
}

func projectSourceIdentityChanged(old, next Record) bool {
	if (old.SourceArchiveID != "") != (next.SourceArchiveID != "") {
		return true
	}
	if (old.GitHub != nil) != (next.GitHub != nil) {
		return true
	}
	if old.GitHub != nil && next.GitHub != nil {
		return old.GitHub.IntegrationID != next.GitHub.IntegrationID || old.GitHub.RepositoryID != next.GitHub.RepositoryID
	}
	return detect.ScrubGitURL(old.GitURL) != detect.ScrubGitURL(next.GitURL)
}

func (a *Server) notifyGitHubRepoProjects(installationID, repositoryID int64) {
	if a.store == nil || a.store.DB == nil || a.live == nil || installationID <= 0 || repositoryID <= 0 {
		return
	}
	rows, err := a.store.DB.Query(`SELECT ps.project_id
		FROM project_sources ps
		JOIN github_integrations gi ON gi.id = ps.integration_id AND gi.workspace_id = ps.workspace_id
		WHERE ps.kind='github' AND gi.registration_id=1 AND gi.installation_id=? AND ps.repository_id=?`,
		installationID, repositoryID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			a.publishProjectSource(id)
		}
	}
}
