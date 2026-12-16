package server

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/server/integrations/github"
)

var githubOrganization = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

func (a *Server) startGitHubManifest(w http.ResponseWriter, r *http.Request, x *access) {
	s := requestSession(r.Context())
	if s.sessionID == "" {
		fail(w, 400, "GitHub App creation requires a browser login")
		return
	}
	var in struct {
		WorkspaceID  string `json:"workspace_id"`
		Organization string `json:"organization"`
	}
	if decode(w, r, &in) != nil {
		fail(w, 400, "invalid JSON")
		return
	}
	org := strings.TrimSpace(in.Organization)
	if org != "" && !githubOrganization.MatchString(org) {
		fail(w, 400, "enter a valid GitHub organization name")
		return
	}
	var workspace sql.NullString
	if in.WorkspaceID != "" {
		ws, err := a.store.Get(in.WorkspaceID)
		if err != nil || ws.Kind != "workspaces" {
			fail(w, 404, "workspace not found")
			return
		}
		if !x.at(ws.ID, "")["integrations.manage"] {
			forbidden(w)
			return
		}
		workspace = sql.NullString{String: ws.ID, Valid: true}
	}
	var registered bool
	if err := a.store.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM github_app_registration)").Scan(&registered); err != nil {
		fail(w, 500, "could not check GitHub App registration")
		return
	}
	if registered {
		fail(w, 409, errGitHubAppRegistered.Error())
		return
	}
	state := randomID()
	now := time.Now().Unix()
	if _, err := a.store.DB.Exec("DELETE FROM github_app_manifest_attempts WHERE expires_at<=?", now); err != nil {
		fail(w, 500, "could not start GitHub App creation")
		return
	}
	if _, err := a.store.DB.Exec("INSERT INTO github_app_manifest_attempts(state_digest,session_id,workspace_id,expires_at) VALUES(?,?,?,?)",
		digestToken(state), s.sessionID, workspace, now+900); err != nil {
		fail(w, 500, "could not start GitHub App creation")
		return
	}
	base := a.githubPublicBase(r)
	action := a.githubWeb() + "/settings/apps/new"
	if org != "" {
		action = a.githubWeb() + "/organizations/" + url.PathEscape(org) + "/settings/apps/new"
	}
	reply(w, 201, map[string]any{
		"url": action + "?state=" + url.QueryEscape(state),
		"manifest": map[string]any{
			"name":                "Startship-" + randomID()[:12],
			"url":                 base,
			"redirect_url":        base + githubManifestCallbackPath,
			"callback_urls":       []string{base + githubCallbackPath},
			"setup_url":           base + githubCallbackPath,
			"public":              true,
			"hook_attributes":     map[string]any{"url": githubAppWebhookURL(base, a.publicWebhookURL()), "active": true},
			"default_permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"},
			"default_events":      []string{"push", "delete", "pull_request"},
		},
	})
}

func (a *Server) githubManifestCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != "GET" {
		fail(w, 405, "method not allowed")
		return
	}
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	if state == "" || code == "" || len(code) > 500 {
		fail(w, 400, "invalid GitHub App creation callback")
		return
	}
	s := a.authenticate(r)
	if s.sessionID == "" {
		if cookie, err := r.Cookie(refreshCookie); err == nil && cookie.Value != "" {
			a.store.DB.QueryRow("SELECT user_id,id FROM sessions WHERE refresh_digest=? AND expires>?",
				digestToken(cookie.Value), time.Now().Unix()).Scan(&s.userID, &s.sessionID)
		}
	}
	x := a.access(s.userID)
	if s.sessionID == "" || !x.admin {
		forbidden(w)
		return
	}
	var workspace sql.NullString
	err := a.store.DB.QueryRow(`DELETE FROM github_app_manifest_attempts
		WHERE state_digest=? AND session_id=? AND expires_at>? RETURNING workspace_id`,
		digestToken(state), s.sessionID, time.Now().Unix()).Scan(&workspace)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 400, "this GitHub App creation link is invalid, expired, or already used")
		return
	}
	if err != nil {
		fail(w, 500, "could not confirm GitHub App creation")
		return
	}
	destination := "/#/system/github"
	if workspace.Valid {
		if !x.at(workspace.String, "")["integrations.manage"] {
			forbidden(w)
			return
		}
		destination = githubWorkspaceIntegrationsURL(workspace.String)
	}
	failed := func(message string) {
		http.Redirect(w, r, destination+"?error="+url.QueryEscape(message), http.StatusSeeOther)
	}
	var app struct {
		ID           int64  `json:"id"`
		Slug         string `json:"slug"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Webhook      string `json:"webhook_secret"`
		Key          string `json:"pem"`
	}
	if err := a.githubRequest(r.Context(), "POST", "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &app); err != nil {
		failed("Could not exchange the GitHub App creation code. " + err.Error())
		return
	}
	_, keyErr := github.ParsePrivateKey(app.Key)
	if app.ID <= 0 || !githubSlug.MatchString(app.Slug) || strings.TrimSpace(app.ClientID) == "" ||
		len(app.ClientID) > 100 || strings.TrimSpace(app.ClientSecret) == "" || len(strings.TrimSpace(app.Webhook)) < 16 || keyErr != nil {
		failed("GitHub returned an incomplete App registration.")
		return
	}
	rotated, err := a.saveGitHubApp(app.ID, app.Slug, app.ClientID, &app.Key, &app.Webhook, &app.ClientSecret, true)
	if errors.Is(err, errGitHubAppRegistered) {
		failed("A GitHub App was registered while you were on GitHub. Startship kept the existing App.")
		return
	}
	if err != nil {
		failed("Could not save the GitHub App in Startship.")
		return
	}
	a.audit(r.Context(), s.userID, "github_app.update", app.Slug, scopePlatform, "", map[string]any{"app_id": app.ID, "rotated": rotated})
	if workspace.Valid {
		a.publishIntegrations(workspace.String)
		attempt, err := a.startGitHubConnect(r.Context(), workspace.String, s.userID)
		if err != nil {
			failed("GitHub App saved, but installation could not start. Select Connect GitHub to continue.")
			return
		}
		http.Redirect(w, r, attempt.URL, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, destination+"?created=1", http.StatusSeeOther)
}
