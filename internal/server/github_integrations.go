package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/detect"
	"github.com/sammwyy/startship/internal/store"
)

type githubIntegration struct {
	ID               string `json:"id"`
	WorkspaceID      string `json:"workspace_id"`
	InstallationID   int64  `json:"installation_id"`
	AccountID        int64  `json:"account_id"`
	AccountLogin     string `json:"account_login"`
	AccountType      string `json:"account_type"`
	AccountAvatarURL string `json:"account_avatar_url,omitempty"`
	AccountURL       string `json:"account_url,omitempty"`
	Status           string `json:"status"`
	VerifiedAt       int64  `json:"verified_at,omitempty"`
	ConnectedAt      int64  `json:"connected_at"`
	ConnectedActor   string `json:"connected_actor"`
	Selection        string `json:"repository_selection,omitempty"`
	Repositories     int    `json:"repositories"`
	Unavailable      int    `json:"unavailable_repositories"`
	Projects         int    `json:"projects"`
	ManageURL        string `json:"manage_url,omitempty"`
	Remediation      string `json:"remediation,omitempty"`
}

type githubIntegrationMetadata struct {
	Selection string `json:"repository_selection,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
}

type githubRepositoryEntry struct {
	IntegrationID string `json:"integration_id"`
	ID            int64  `json:"repository_id"`
	Name          string `json:"full_name"`
	Branch        string `json:"default_branch"`
	Private       bool   `json:"private"`
	Available     bool   `json:"available"`
	VerifiedAt    int64  `json:"verified_at,omitempty"`
}

var errSourceUnavailable = errors.New("source_unavailable")

const githubIntegrationColumns = `i.id,i.workspace_id,i.installation_id,i.account_id,i.account_login,i.account_type,i.status,COALESCE(i.verified_at,0),i.connected_at,i.connected_actor,i.metadata,
	(SELECT count(*) FROM github_repositories r WHERE r.integration_id=i.id AND r.available=1),
	(SELECT count(*) FROM github_repositories r WHERE r.integration_id=i.id AND r.available=0),
	(SELECT count(*) FROM project_sources s WHERE s.integration_id=i.id)`

type rowScanner interface{ Scan(...any) error }

func (a *Server) scanGitHubIntegration(row rowScanner) (githubIntegration, error) {
	var v githubIntegration
	var metadata string
	err := row.Scan(&v.ID, &v.WorkspaceID, &v.InstallationID, &v.AccountID, &v.AccountLogin, &v.AccountType, &v.Status, &v.VerifiedAt, &v.ConnectedAt, &v.ConnectedActor, &metadata, &v.Repositories, &v.Unavailable, &v.Projects)
	if err != nil {
		return v, err
	}
	var meta githubIntegrationMetadata
	json.Unmarshal([]byte(metadata), &meta)
	v.Selection = meta.Selection
	v.AccountAvatarURL = a.githubAvatarURL(meta.AvatarURL, v.AccountLogin)
	if v.AccountLogin != "" {
		v.AccountURL = fmt.Sprintf("%s/%s", a.githubWeb(), url.PathEscape(v.AccountLogin))
	}
	if v.AccountType == "Organization" {
		v.ManageURL = fmt.Sprintf("%s/organizations/%s/settings/installations/%d", a.githubWeb(), url.PathEscape(v.AccountLogin), v.InstallationID)
	} else {
		v.ManageURL = fmt.Sprintf("%s/settings/installations/%d", a.githubWeb(), v.InstallationID)
	}
	v.Remediation = map[string]string{
		"suspended":    "The installation is suspended on GitHub. Unsuspend it in the GitHub installation settings, then refresh.",
		"revoked":      "The GitHub App was uninstalled. Install it again and reconnect this workspace.",
		"permissions":  "The installation is missing repository contents access. Accept the requested permissions on GitHub, then refresh.",
		"disconnected": "This integration is disconnected. Projects using it cannot fetch new source until it is reconnected.",
	}[v.Status]
	return v, nil
}

func (a *Server) githubIntegrations(workspace string) ([]githubIntegration, error) {
	rows, err := a.store.DB.Query("SELECT "+githubIntegrationColumns+" FROM github_integrations i WHERE i.workspace_id=? ORDER BY i.account_login COLLATE NOCASE,i.connected_at", workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []githubIntegration{}
	for rows.Next() {
		v, err := a.scanGitHubIntegration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (a *Server) githubIntegration(workspace, id string) (githubIntegration, error) {
	return a.scanGitHubIntegration(a.store.DB.QueryRow("SELECT "+githubIntegrationColumns+" FROM github_integrations i WHERE i.id=? AND i.workspace_id=?", id, workspace))
}

func (a *Server) githubRepositoryList(integration string) ([]githubRepositoryEntry, error) {
	rows, err := a.store.DB.Query("SELECT integration_id,repository_id,full_name,default_branch,private,available,COALESCE(verified_at,0) FROM github_repositories WHERE integration_id=? ORDER BY available DESC,full_name COLLATE NOCASE", integration)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []githubRepositoryEntry{}
	for rows.Next() {
		var v githubRepositoryEntry
		if err := rows.Scan(&v.IntegrationID, &v.ID, &v.Name, &v.Branch, &v.Private, &v.Available, &v.VerifiedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (a *Server) sanitizeGitHubAvatarURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 500 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Scheme == "https" {
		return raw
	}
	if u.Scheme == "http" {
		if base, err := url.Parse(a.githubWeb()); err == nil && base.Host != "" && strings.EqualFold(u.Host, base.Host) {
			return raw
		}
	}
	return ""
}

func (a *Server) githubAvatarURL(raw, login string) string {
	if clean := a.sanitizeGitHubAvatarURL(raw); clean != "" {
		return clean
	}
	if login == "" {
		return ""
	}
	return fmt.Sprintf("%s/%s.png?size=128", a.githubWeb(), url.PathEscape(login))
}

func (a *Server) workspaceAvatarIntegration(workspace string) (string, string) {
	if a == nil || a.store == nil || a.store.DB == nil || workspace == "" {
		return "", ""
	}
	var id, login, metadata string
	err := a.store.DB.QueryRow(`SELECT id,account_login,metadata FROM github_integrations
		WHERE workspace_id=? AND status='active'
		ORDER BY CASE WHEN account_type='Organization' THEN 0 ELSE 1 END, connected_at ASC
		LIMIT 1`, workspace).Scan(&id, &login, &metadata)
	if err != nil {
		return "", ""
	}
	var meta githubIntegrationMetadata
	json.Unmarshal([]byte(metadata), &meta)
	return id, a.githubAvatarURL(meta.AvatarURL, login)
}

func (a *Server) workspaceAvatarURL(workspace string) string {
	_, avatar := a.workspaceAvatarIntegration(workspace)
	return avatar
}

func (a *Server) publishIntegrations(workspace string) {
	a.live.publish(liveEvent{changeKey: "integrations:" + workspace})
	a.live.publish(liveEvent{changeKey: "workspaces"})
}

func (a *Server) integrationsLive(x *access, ws Record) (any, error) {
	list, err := a.githubIntegrations(ws.ID)
	if err != nil {
		return nil, err
	}
	g, configErr := a.githubApp()
	avatarIntegrationID, _ := a.workspaceAvatarIntegration(ws.ID)
	out := map[string]any{
		"integrations": list,
		"can_manage":   x.at(ws.ID, "")["integrations.manage"],
		"configured":   configErr == nil,
	}
	if configErr == nil && g.Slug != "" {
		out["app_slug"] = g.Slug
	}
	if avatarIntegrationID != "" {
		out["avatar_integration_id"] = avatarIntegrationID
	}
	return out, nil
}

// integrationsAPI serves W/integrations/...; the workspace is already visible to x.
func (a *Server) integrationsAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, ws Record, x *access) {
	perms := x.at(ws.ID, "")
	if !perms["integrations.view"] && !perms["integrations.manage"] {
		forbidden(w)
		return
	}
	manage := func() bool {
		if !perms["integrations.manage"] {
			forbidden(w)
			return false
		}
		return true
	}
	rest := p[4:]
	switch {
	case len(rest) == 0 && r.Method == "GET":
		data, err := a.integrationsLive(x, ws)
		if err != nil {
			fail(w, 500, "integrations unavailable")
			return
		}
		reply(w, 200, data)
	case len(rest) == 2 && rest[0] == "github" && rest[1] == "connect" && r.Method == "POST":
		if !manage() {
			return
		}
		var installation int64
		if q := r.URL.Query(); q.Has("installation_id") {
			var err error
			installation, err = strconv.ParseInt(q.Get("installation_id"), 10, 64)
			if err != nil || installation <= 0 {
				fail(w, 400, "enter a valid GitHub App installation ID")
				return
			}
		}
		attempt, err := a.startGitHubConnect(r.Context(), ws.ID, uid, installation)
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		reply(w, 201, attempt)
	case len(rest) == 3 && rest[0] == "github" && rest[1] == "connect" && r.Method == "GET":
		var v struct {
			ID            string `json:"id"`
			Phase         string `json:"phase"`
			IntegrationID string `json:"integration_id,omitempty"`
			Error         string `json:"error,omitempty"`
			ExpiresAt     int64  `json:"expires_at"`
		}
		var actor string
		var integration sql.NullString
		err := a.store.DB.QueryRow("SELECT id,phase,integration_id,error,expires_at,actor_id FROM github_connect_attempts WHERE id=? AND workspace_id=?", rest[2], ws.ID).Scan(&v.ID, &v.Phase, &integration, &v.Error, &v.ExpiresAt, &actor)
		if err != nil || actor != uid && !perms["integrations.manage"] {
			fail(w, 404, "not found")
			return
		}
		v.IntegrationID = integration.String
		if v.Phase == "pending" && v.ExpiresAt < time.Now().Unix() {
			v.Phase, v.Error = "expired", "the connection link expired"
		}
		reply(w, 200, v)
	case len(rest) >= 1 && rest[0] != "github":
		integ, err := a.githubIntegration(ws.ID, rest[0])
		if err != nil {
			fail(w, 404, "not found")
			return
		}
		switch {
		case len(rest) == 1 && r.Method == "GET":
			repos, err := a.githubRepositoryList(integ.ID)
			if err != nil {
				fail(w, 500, "repositories unavailable")
				return
			}
			reply(w, 200, map[string]any{"integration": integ, "repositories": repos, "can_manage": perms["integrations.manage"]})
		case len(rest) == 1 && r.Method == "DELETE":
			if !manage() {
				return
			}
			removed, err := a.disconnectGitHubIntegration(integ)
			if err != nil {
				fail(w, 500, "could not disconnect the integration")
				return
			}
			a.audit(r.Context(), uid, "integration.github.disconnect", integ.AccountLogin, scopeWorkspace, ws.ID, map[string]any{"integration_id": integ.ID, "installation_id": integ.InstallationID, "removed": removed, "projects": integ.Projects})
			reply(w, 200, map[string]any{"removed": removed})
		case len(rest) == 2 && rest[1] == "refresh" && r.Method == "POST":
			if !manage() {
				return
			}
			if integ.Status == "disconnected" {
				fail(w, 409, "reconnect the integration before refreshing it")
				return
			}
			if err := a.refreshGitHubIntegration(r.Context(), integ.ID); err != nil {
				fail(w, 502, err.Error())
				return
			}
			a.audit(r.Context(), uid, "integration.github.refresh", integ.AccountLogin, scopeWorkspace, ws.ID, map[string]any{"integration_id": integ.ID})
			integ, _ = a.githubIntegration(ws.ID, integ.ID)
			reply(w, 200, integ)
		default:
			fail(w, 405, "method not allowed")
		}
	default:
		fail(w, 404, "not found")
	}
}

func (a *Server) disconnectGitHubIntegration(integ githubIntegration) (bool, error) {
	removed := false
	err := a.store.Tx(func(tx *store.Tx) error {
		var projects int
		if err := tx.QueryRow("SELECT count(*) FROM project_sources WHERE integration_id=?", integ.ID).Scan(&projects); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE github_deliveries SET state='failed',error='integration disconnected',lease_until=NULL WHERE installation_id=? AND state IN ('queued','processing')", integ.InstallationID); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE github_connect_attempts SET integration_id=NULL WHERE integration_id=?", integ.ID); err != nil {
			return err
		}
		if projects == 0 {
			removed = true
			_, err := tx.Exec("DELETE FROM github_integrations WHERE id=?", integ.ID)
			return err
		}
		_, err := tx.Exec("UPDATE github_integrations SET status='disconnected' WHERE id=?", integ.ID)
		return err
	})
	if err == nil {
		a.publishIntegrations(integ.WorkspaceID)
	}
	return removed, err
}

func githubStateDigest(state string) string {
	d := sha256.Sum256([]byte("github-connect\x00" + state))
	return hex.EncodeToString(d[:])
}

func githubWorkspaceIntegrationsURL(workspace string) string {
	return "/#/workspace/" + url.PathEscape(workspace) + "/integrations"
}

type githubConnectAttempt struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	ExpiresAt int64  `json:"expires_at"`
}

func (a *Server) startGitHubConnect(ctx context.Context, workspace, actor string, installation int64) (githubConnectAttempt, error) {
	g, err := a.githubApp()
	if err != nil {
		return githubConnectAttempt{}, errors.New("a Platform Admin must configure the GitHub App first")
	}
	if g.ClientSecret == "" {
		return githubConnectAttempt{}, errors.New("the GitHub App needs a client secret to verify who installs it; ask a Platform Admin to add one")
	}
	if actor == "" {
		return githubConnectAttempt{}, errors.New("connecting GitHub needs a user actor")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return githubConnectAttempt{}, err
	}
	state, id := base64.RawURLEncoding.EncodeToString(raw), randomID()
	if installation > 0 {
		state += "." + strconv.FormatInt(installation, 10)
	}
	expires := time.Now().Add(15 * time.Minute).Unix()
	now := time.Now().Unix()
	if _, err := a.store.DB.ExecContext(ctx, "DELETE FROM github_connect_attempts WHERE expires_at<?", now-86400); err != nil {
		return githubConnectAttempt{}, err
	}
	if _, err := a.store.DB.ExecContext(ctx, "INSERT INTO github_connect_attempts(state_digest,id,workspace_id,actor_id,phase,expires_at) VALUES(?,?,?,?,'pending',?)", githubStateDigest(state), id, workspace, actor, expires); err != nil {
		return githubConnectAttempt{}, err
	}
	if installation > 0 {
		return githubConnectAttempt{id, a.githubAuthorizationURL(g.ClientID, state), expires}, nil
	}
	return githubConnectAttempt{id, a.githubWeb() + "/apps/" + url.PathEscape(g.Slug) + "/installations/new?state=" + url.QueryEscape(state), expires}, nil
}

var githubCallbackPage = template.Must(template.New("github").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>GitHub · Startship</title>
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<style>body{font:15px/1.5 system-ui,sans-serif;max-width:560px;margin:12vh auto;padding:0 24px;color:#1c2024}a{color:#3e63dd}</style></head>
<body><h1>{{.Title}}</h1><p>{{.Message}}</p>{{if .Link}}<p><a href="{{.Link}}">Return to Startship</a></p>{{end}}</body></html>`))

// githubCallback completes a connection attempt after the user installs the App.
// The installation ID in the query is only a hint: ownership is proven through
// the user-to-server token and the App's own view of the installation.
func (a *Server) githubCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	page := func(status int, title, message, link string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		githubCallbackPage.Execute(w, map[string]string{"Title": title, "Message": message, "Link": link})
	}
	if r.Method != "GET" {
		fail(w, 405, "method not allowed")
		return
	}
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	s := a.totpIdentity(r, a.authenticate(r))
	if s.totp != "" {
		failTOTP(w, s.totp)
		return
	}
	var requiresSession bool
	var owner string
	if err := a.store.DB.QueryRow(`SELECT u.id,u.totp_secret_id IS NOT NULL OR `+totpRequiredSQL+`
		FROM github_connect_attempts g JOIN users u ON u.id=g.actor_id WHERE g.state_digest=?`, githubStateDigest(state)).
		Scan(&owner, &requiresSession); err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, 500, "could not check GitHub connection access")
		return
	}
	if requiresSession && (s.sessionID == "" || s.userID != owner) {
		page(403, "Sign in to Startship", "Sign in with your authenticator before continuing this connection.", "/")
		return
	}
	installation, _ := strconv.ParseInt(q.Get("installation_id"), 10, 64)
	if _, hint, ok := strings.Cut(state, "."); ok {
		installation, _ = strconv.ParseInt(hint, 10, 64)
	} else if state != "" && installation > 0 && code == "" && q.Get("error") == "" {
		// Manifests cannot enable OAuth during installation. Start user authorization from the setup URL instead.
		a.authorizeGitHubInstallation(w, r, state, installation)
		return
	}
	digest := githubStateDigest(state)
	var id, workspace, actor string
	now := time.Now().Unix()
	res, err := a.store.DB.Exec("UPDATE github_connect_attempts SET phase='verifying',consumed_at=? WHERE state_digest=? AND phase='pending' AND consumed_at IS NULL AND expires_at>=?", now, digest, now)
	if n, _ := res.RowsAffected(); state == "" || err != nil || n != 1 {
		page(400, "Link expired", "This GitHub connection link is invalid, expired or already used. Start the connection again from Startship.", "/")
		return
	}
	a.store.DB.QueryRow("SELECT id,workspace_id,actor_id FROM github_connect_attempts WHERE state_digest=?", digest).Scan(&id, &workspace, &actor)
	link := githubWorkspaceIntegrationsURL(workspace)
	finish := func(msg string) {
		a.store.DB.Exec("UPDATE github_connect_attempts SET phase='failed',error=? WHERE id=?", msg, id)
		a.publishIntegrations(workspace)
		page(400, "GitHub was not connected", msg, link)
	}
	if s.userID != "" && s.userID != actor {
		finish("This connection was started by another user. Sign in as that user or start a new connection.")
		return
	}
	if installation <= 0 || code == "" {
		finish("GitHub did not return an installation authorization. Start the connection again from Startship.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	inst, err := a.verifyGitHubInstaller(ctx, code, installation)
	if err != nil {
		finish(err.Error())
		return
	}
	if !a.access(actor).at(workspace, "")["integrations.manage"] {
		finish("You no longer have permission to manage integrations in this workspace.")
		return
	}
	integrationID, err := a.bindGitHubInstallation(workspace, actor, id, inst)
	if err != nil {
		finish(err.Error())
		return
	}
	a.recordAudit(r.Context(), actor, "integration.github.connect", inst.Account.Login, a.auditScope(scopeWorkspace, workspace), map[string]any{"integration_id": integrationID, "installation_id": inst.ID, "account_type": inst.Account.Type})
	if err := a.refreshGitHubIntegration(ctx, integrationID); err != nil {
		a.recordAudit(r.Context(), actor, "integration.github.refresh_failed", inst.Account.Login, a.auditScope(scopeWorkspace, workspace), map[string]any{"integration_id": integrationID})
	}
	a.publishIntegrations(workspace)
	http.Redirect(w, r, link+"?connected="+url.QueryEscape(integrationID), http.StatusSeeOther)
}

func (a *Server) authorizeGitHubInstallation(w http.ResponseWriter, r *http.Request, state string, installation int64) {
	g, err := a.githubApp()
	if err != nil || g.ClientSecret == "" {
		fail(w, 409, "the platform GitHub App is not fully configured")
		return
	}
	// The installation ID is a hint bound to a fresh OAuth state, not proof of access.
	next := randomID() + "." + strconv.FormatInt(installation, 10)
	result, err := a.store.DB.ExecContext(r.Context(), `UPDATE github_connect_attempts SET state_digest=?
		WHERE state_digest=? AND phase='pending' AND consumed_at IS NULL AND expires_at>=?`,
		githubStateDigest(next), githubStateDigest(state), time.Now().Unix())
	if err != nil {
		fail(w, 500, "could not start GitHub authorization")
		return
	}
	if n, _ := result.RowsAffected(); n != 1 {
		fail(w, 400, "this GitHub connection link is invalid, expired, or already used")
		return
	}
	http.Redirect(w, r, a.githubAuthorizationURL(g.ClientID, next), http.StatusSeeOther)
}

func (a *Server) githubAuthorizationURL(clientID, state string) string {
	query := url.Values{"client_id": {clientID}, "state": {state}}
	return a.githubWeb() + "/login/oauth/authorize?" + query.Encode()
}

func (a *Server) verifyGitHubInstaller(ctx context.Context, code string, installation int64) (githubInstallation, error) {
	var inst githubInstallation
	g, err := a.githubApp()
	if err != nil || g.ClientSecret == "" {
		return inst, errors.New("the platform GitHub App is not fully configured")
	}
	userToken, err := a.githubOAuthToken(ctx, g, code)
	if err != nil {
		return inst, err
	}
	defer a.revokeGitHubUserToken(g, userToken)
	var user githubAccount
	if err := a.githubRequest(ctx, "GET", "/user", userToken, nil, &user); err != nil || user.ID == 0 {
		return inst, errors.New("could not identify the GitHub user")
	}
	found := false
	for page := 1; page <= 10 && !found; page++ {
		var list struct {
			Installations []githubInstallation `json:"installations"`
		}
		if err := a.githubRequest(ctx, "GET", fmt.Sprintf("/user/installations?per_page=100&page=%d", page), userToken, nil, &list); err != nil {
			return inst, errors.New("could not list your GitHub installations")
		}
		for _, i := range list.Installations {
			found = found || i.ID == installation && i.AppID == g.ID
		}
		if len(list.Installations) < 100 {
			break
		}
	}
	if !found {
		return inst, errors.New("your GitHub account cannot access that installation of the Startship App")
	}
	jwt, err := g.jwt()
	if err != nil {
		return inst, err
	}
	if err := a.githubRequest(ctx, "GET", fmt.Sprintf("/app/installations/%d", installation), jwt, nil, &inst); err != nil || inst.ID != installation {
		return inst, errors.New("could not verify the GitHub installation")
	}
	if inst.AppID != 0 && inst.AppID != g.ID {
		return inst, errors.New("the installation belongs to a different GitHub App")
	}
	if inst.Suspended != nil {
		return inst, errors.New("the GitHub installation is suspended")
	}
	switch inst.Account.Type {
	case "User":
		if inst.Account.ID != user.ID {
			return inst, errors.New("only the GitHub account that owns this installation can connect it")
		}
	case "Organization":
		if members := inst.Permissions["members"]; members != "read" && members != "write" {
			return inst, errors.New("the GitHub App installation needs read access to organization Members to verify its owner; ask the App administrator to add it and accept the permission update on GitHub")
		}
		var m struct {
			State string `json:"state"`
			Role  string `json:"role"`
		}
		if err := a.githubRequest(ctx, "GET", "/user/memberships/orgs/"+url.PathEscape(inst.Account.Login), userToken, nil, &m); err != nil {
			return inst, errors.New("could not verify GitHub organization ownership; check that the organization allows the App to read Members")
		}
		if m.State != "active" || m.Role != "admin" {
			return inst, errors.New("only an owner of the GitHub organization can connect its installation")
		}
	default:
		return inst, errors.New("unsupported GitHub account type")
	}
	return inst, nil
}

func (a *Server) githubOAuthToken(ctx context.Context, g githubApp, code string) (string, error) {
	form := url.Values{"client_id": {g.ClientID}, "client_secret": {g.ClientSecret}, "code": {code}}
	req, err := http.NewRequestWithContext(ctx, "POST", a.githubWeb()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := githubHTTP.Do(req)
	if err != nil {
		return "", errors.New("GitHub is unavailable")
	}
	defer res.Body.Close()
	var out struct {
		Token string `json:"access_token"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&out) != nil || out.Token == "" {
		return "", errors.New("GitHub did not authorize the installation; start the connection again")
	}
	return out.Token, nil
}

func (a *Server) revokeGitHubUserToken(g githubApp, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	base := a.githubAPIBase
	if base == "" {
		base = "https://api.github.com"
	}
	body, _ := json.Marshal(map[string]string{"access_token": token})
	req, err := http.NewRequestWithContext(ctx, "DELETE", base+"/applications/"+url.PathEscape(g.ClientID)+"/token", strings.NewReader(string(body)))
	if err != nil {
		return
	}
	req.SetBasicAuth(g.ClientID, g.ClientSecret)
	req.Header.Set("Accept", "application/vnd.github+json")
	if res, err := githubHTTP.Do(req); err == nil {
		res.Body.Close()
	}
}

func (a *Server) bindGitHubInstallation(workspace, actor, attempt string, inst githubInstallation) (string, error) {
	var label string
	a.store.DB.QueryRow("SELECT CASE WHEN display_name<>'' THEN display_name ELSE username END FROM users WHERE id=?", actor).Scan(&label)
	metadata, _ := json.Marshal(githubIntegrationMetadata{
		Selection: inst.Selection,
		AvatarURL: a.sanitizeGitHubAvatarURL(inst.Account.AvatarURL),
	})
	status := githubInstallationStatus(inst)
	var integrationID string
	err := a.store.Tx(func(tx *store.Tx) error {
		var owner string
		err := tx.QueryRow("SELECT id,workspace_id FROM github_integrations WHERE registration_id=1 AND installation_id=?", inst.ID).Scan(&integrationID, &owner)
		now := time.Now().Unix()
		switch {
		case err == nil && owner != workspace:
			return errors.New("this GitHub installation is already connected to another workspace; disconnect it there first")
		case err == nil:
			_, err = tx.Exec("UPDATE github_integrations SET account_id=?,account_login=?,account_type=?,status=?,metadata=?,verified_at=?,connected_at=?,connected_by=?,connected_actor=? WHERE id=?",
				inst.Account.ID, inst.Account.Login, inst.Account.Type, status, string(metadata), now, now, actor, label, integrationID)
		case errors.Is(err, sql.ErrNoRows):
			integrationID = randomID()
			_, err = tx.Exec("INSERT INTO github_integrations(id,workspace_id,registration_id,installation_id,account_id,account_login,account_type,status,metadata,verified_at,connected_at,connected_by,connected_actor) VALUES(?,?,1,?,?,?,?,?,?,?,?,?,?)",
				integrationID, workspace, inst.ID, inst.Account.ID, inst.Account.Login, inst.Account.Type, status, string(metadata), now, now, actor, label)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE github_connect_attempts SET phase='connected',verified_installation_id=?,integration_id=? WHERE id=?", inst.ID, integrationID, attempt)
		return err
	})
	return integrationID, err
}

func githubInstallationStatus(inst githubInstallation) string {
	switch {
	case inst.Suspended != nil:
		return "suspended"
	case inst.Permissions != nil && inst.Permissions["contents"] != "read" && inst.Permissions["contents"] != "write":
		return "permissions"
	}
	return "active"
}

// refreshGitHubIntegration re-validates the installation and its repository catalog.
func (a *Server) refreshGitHubIntegration(ctx context.Context, id string) error {
	var workspace, status, login string
	var installation int64
	if err := a.store.DB.QueryRow("SELECT workspace_id,installation_id,status,account_login FROM github_integrations WHERE id=?", id).Scan(&workspace, &installation, &status, &login); err != nil {
		return err
	}
	if status == "disconnected" {
		return nil
	}
	g, err := a.githubApp()
	if err != nil {
		return err
	}
	jwt, err := g.jwt()
	if err != nil {
		return err
	}
	var inst githubInstallation
	next := ""
	var repos []githubRepository
	if err := a.githubRequest(ctx, "GET", fmt.Sprintf("/app/installations/%d", installation), jwt, nil, &inst); err != nil {
		if !strings.Contains(err.Error(), "HTTP 404") {
			return errors.New("could not reach GitHub to validate the installation")
		}
		next = "revoked"
	} else {
		next = githubInstallationStatus(inst)
	}
	if next == "active" {
		token, err := a.githubToken(ctx, g, installation, 0)
		if err != nil {
			return errors.New("could not get an installation token from GitHub")
		}
		for page := 1; page <= 50; page++ {
			var result struct {
				Repositories []githubRepository `json:"repositories"`
			}
			if err := a.githubRequest(ctx, "GET", fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), token, nil, &result); err != nil {
				return errors.New("could not list the installation repositories")
			}
			repos = append(repos, result.Repositories...)
			if len(result.Repositories) < 100 {
				break
			}
		}
	}
	lost := 0
	err = a.store.Tx(func(tx *store.Tx) error {
		now := time.Now().Unix()
		args := []any{next, now}
		query := "UPDATE github_integrations SET status=?,verified_at=?"
		if inst.ID != 0 {
			metadata, _ := json.Marshal(githubIntegrationMetadata{
				Selection: inst.Selection,
				AvatarURL: a.sanitizeGitHubAvatarURL(inst.Account.AvatarURL),
			})
			query += ",account_login=?,account_type=?,metadata=?"
			args = append(args, inst.Account.Login, inst.Account.Type, string(metadata))
		}
		if _, err := tx.Exec(query+" WHERE id=? AND status<>'disconnected'", append(args, id)...); err != nil {
			return err
		}
		if next != "active" {
			return nil
		}
		if err := tx.QueryRow("SELECT count(*) FROM github_repositories WHERE integration_id=? AND available=1", id).Scan(&lost); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE github_repositories SET available=0 WHERE integration_id=?", id); err != nil {
			return err
		}
		for _, r := range repos {
			if r.ID <= 0 || !githubRepoName.MatchString(r.Name) {
				continue
			}
			if err := upsertGitHubRepository(tx, id, r, now); err != nil {
				return err
			}
			lost--
		}
		return syncGitHubSourceNames(tx, id)
	})
	if err != nil {
		return err
	}
	if next != status && next != "active" || lost > 0 {
		a.recordAudit(context.Background(), "", "integration.github.access_lost", login, a.auditScope(scopeWorkspace, workspace), map[string]any{"integration_id": id, "status": next, "repositories_lost": max(lost, 0)})
	}
	a.publishIntegrations(workspace)
	return nil
}

func upsertGitHubRepository(tx *store.Tx, integration string, r githubRepository, now int64) error {
	_, err := tx.Exec(`INSERT INTO github_repositories(integration_id,repository_id,full_name,default_branch,private,available,verified_at) VALUES(?,?,?,?,?,1,?)
		ON CONFLICT(integration_id,repository_id) DO UPDATE SET full_name=excluded.full_name,default_branch=excluded.default_branch,private=excluded.private,available=1,verified_at=excluded.verified_at`,
		integration, r.ID, r.Name, r.Branch, r.Private, now)
	return err
}

// syncGitHubSourceNames keeps project source display names in step with renamed repositories.
func syncGitHubSourceNames(tx *store.Tx, integration string) error {
	rows, err := tx.Query("SELECT s.project_id,r.full_name FROM project_sources s JOIN github_repositories r ON r.integration_id=s.integration_id AND r.repository_id=s.repository_id WHERE s.integration_id=? AND s.repository_name<>r.full_name", integration)
	if err != nil {
		return err
	}
	type rename struct{ project, name string }
	var renames []rename
	for rows.Next() {
		var v rename
		if err := rows.Scan(&v.project, &v.name); err != nil {
			rows.Close()
			return err
		}
		renames = append(renames, v)
	}
	rows.Close()
	for _, v := range renames {
		p, err := tx.Get(v.project)
		if err != nil || p.GitHub == nil {
			continue
		}
		p.GitHub.Repository, p.GitURL = v.name, githubCloneURL(v.name)
		if err := tx.Save(p); err != nil {
			return err
		}
	}
	return nil
}

// selectGitHubSource validates a repository chosen from a workspace integration.
func (a *Server) selectGitHubSource(ctx context.Context, p *Record, x *access) error {
	ref := p.GitHub
	ws := projectWorkspace(*p)
	if !x.at(ws, "")["integrations.view"] {
		return errors.New("you need permission to view workspace integrations to select a GitHub repository")
	}
	if ref.IntegrationID == "" || ref.RepositoryID <= 0 {
		return errors.New("select a repository from a workspace GitHub integration")
	}
	var installation int64
	var status string
	if a.store.DB.QueryRow("SELECT installation_id,status FROM github_integrations WHERE id=? AND workspace_id=?", ref.IntegrationID, ws).Scan(&installation, &status) != nil {
		return errors.New("that GitHub integration is not connected to this workspace")
	}
	if status != "active" {
		return fmt.Errorf("the GitHub integration is %s; refresh or reconnect it first", status)
	}
	var available bool
	if a.store.DB.QueryRow("SELECT available FROM github_repositories WHERE integration_id=? AND repository_id=?", ref.IntegrationID, ref.RepositoryID).Scan(&available) != nil || !available {
		return errors.New("the repository is not available to this GitHub integration")
	}
	g, err := a.githubApp()
	if err != nil {
		return err
	}
	token, err := a.githubToken(ctx, g, installation, ref.RepositoryID)
	if err != nil {
		return errors.New("GitHub denied access to the repository")
	}
	var repo githubRepository
	if err := a.githubRequest(ctx, "GET", fmt.Sprintf("/repositories/%d", ref.RepositoryID), token, nil, &repo); err != nil {
		return errors.New("could not read the repository from GitHub")
	}
	if repo.ID != ref.RepositoryID || !githubRepoName.MatchString(repo.Name) {
		return errors.New("GitHub repository selection does not match the installed repository")
	}
	if err := a.store.Tx(func(tx *store.Tx) error {
		return upsertGitHubRepository(tx, ref.IntegrationID, repo, time.Now().Unix())
	}); err != nil {
		return err
	}
	ref.Repository = repo.Name
	if p.Branch == "" {
		p.Branch = repo.Branch
	}
	return nil
}

type githubSourceAccess struct {
	integration, repository, workspace string
	installation, repositoryID         int64
}

// githubSourceFor resolves the project's materialized GitHub source; every fetch goes through it.
func (a *Server) githubSourceFor(projectID string) (githubSourceAccess, error) {
	var v githubSourceAccess
	var status string
	var available bool
	err := a.store.DB.QueryRow(`SELECT s.integration_id,s.repository_id,s.workspace_id,i.installation_id,i.status,r.available,r.full_name FROM project_sources s
		JOIN github_integrations i ON i.id=s.integration_id AND i.workspace_id=s.workspace_id
		JOIN github_repositories r ON r.integration_id=s.integration_id AND r.repository_id=s.repository_id
		WHERE s.project_id=? AND s.kind='github'`, projectID).Scan(&v.integration, &v.repositoryID, &v.workspace, &v.installation, &status, &available, &v.repository)
	switch {
	case err != nil:
		return v, fmt.Errorf("%w: the project's GitHub source is not configured", errSourceUnavailable)
	case status != "active":
		return v, fmt.Errorf("%w: the workspace GitHub integration is %s", errSourceUnavailable, status)
	case !available:
		return v, fmt.Errorf("%w: the GitHub integration no longer has access to %s", errSourceUnavailable, v.repository)
	}
	return v, nil
}

func (a *Server) cloneGitHubPreview(ctx context.Context, p Record, x *access, dir string) error {
	if err := a.selectGitHubSource(ctx, &p, x); err != nil {
		return err
	}
	src := githubSourceAccess{repository: p.GitHub.Repository, repositoryID: p.GitHub.RepositoryID}
	if err := a.store.DB.QueryRow("SELECT installation_id FROM github_integrations WHERE id=? AND workspace_id=? AND status='active'", p.GitHub.IntegrationID, p.WorkspaceID).Scan(&src.installation); err != nil {
		return err
	}
	return a.cloneGitHubRepository(ctx, src, p, dir)
}

func (a *Server) cloneGitHub(p Record, dir string) error {
	src, err := a.githubSourceFor(p.ID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	return a.cloneGitHubRepository(ctx, src, p, dir)
}

func (a *Server) cloneGitHubRepository(ctx context.Context, src githubSourceAccess, p Record, dir string) error {
	g, err := a.githubApp()
	if err != nil {
		return fmt.Errorf("%w: %v", errSourceUnavailable, err)
	}
	token, err := a.githubToken(ctx, g, src.installation, src.repositoryID)
	if err != nil {
		return fmt.Errorf("%w: GitHub denied a token for %s", errSourceUnavailable, src.repository)
	}
	run := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = append(os.Environ(), githubGitEnv(token)...)
		return cmd.Run()
	}
	remote := githubCloneURL(src.repository)
	if p.Commit != "" && githubSHA(p.Commit) {
		err = run("init", "-q", dir)
		if err == nil {
			err = run("-C", dir, "fetch", "-q", "--depth", "1", "--", remote, p.Commit)
		}
		if err == nil {
			err = run("-C", dir, "checkout", "-q", "--detach", "FETCH_HEAD")
		}
	} else {
		err = run("clone", "-q", "--depth", "1", "--branch", p.Branch, "--", remote, dir)
	}
	if err != nil {
		return fmt.Errorf("GitHub clone failed (%v); check the configured branch and the integration's repository access", err)
	}
	return nil
}

func githubGitEnv(token string) []string {
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return append([]string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, gitConfigEnv([]gitConfigEntry{
		{"http.https://github.com/.extraHeader", "Authorization: Basic " + auth},
		{"http.followRedirects", "false"},
	})...)
}

func githubSHA(v string) bool {
	if len(v) != 40 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

func (a *Server) projectSourceAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, x *access) bool {
	if len(p) < 4 || p[1] != "projects" || p[3] != "source" || len(p) > 5 || len(p) == 5 && p[4] != "repositories" && p[4] != "external-config" {
		return false
	}
	project := x.project(p[2])
	if project.ID == "" || !x.visible(project) {
		fail(w, 404, "not found")
		return true
	}
	ws := projectWorkspace(project)
	if len(p) == 5 && p[4] == "external-config" {
		a.externalConfigAPI(w, r, x, project)
		return true
	}
	if len(p) == 5 {
		if r.Method != "GET" {
			fail(w, 405, "method not allowed")
			return true
		}
		if !x.can(project, "project.source") || !x.at(ws, "")["integrations.view"] {
			forbidden(w)
			return true
		}
		integ := r.URL.Query().Get("integration_id")
		list, err := a.githubIntegrations(ws)
		if err != nil {
			fail(w, 500, "integrations unavailable")
			return true
		}
		out := []githubRepositoryEntry{}
		for _, i := range list {
			if i.Status != "active" || integ != "" && i.ID != integ {
				continue
			}
			repos, err := a.githubRepositoryList(i.ID)
			if err != nil {
				fail(w, 500, "repositories unavailable")
				return true
			}
			for _, repo := range repos {
				if repo.Available {
					out = append(out, repo)
				}
			}
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		if offset < 0 || offset > len(out) {
			offset = len(out)
		}
		end := min(offset+200, len(out))
		next := ""
		if end < len(out) {
			next = strconv.Itoa(end)
		}
		reply(w, 200, map[string]any{"repositories": out[offset:end], "next_cursor": next})
		return true
	}
	switch r.Method {
	case "GET":
		v := map[string]any{"kind": "", "branch": project.Branch, "can_manage": x.can(project, "project.source")}
		switch {
		case project.GitHub != nil:
			v["kind"], v["github"] = "github", project.GitHub
			if _, err := a.githubSourceFor(project.ID); err != nil {
				v["unavailable"] = strings.TrimPrefix(err.Error(), errSourceUnavailable.Error()+": ")
			}
		case project.SourceArchiveID != "":
			v["kind"], v["archive"] = "archive", project.SourceArchive
		case project.GitURL != "":
			v["kind"], v["git_url"] = "git", detect.ScrubGitURL(project.GitURL)
		}
		reply(w, 200, v)
	case "PUT":
		if !x.can(project, "project.source") {
			forbidden(w)
			return true
		}
		var in struct {
			IntegrationID string `json:"integration_id"`
			RepositoryID  int64  `json:"repository_id"`
			Branch        string `json:"branch"`
		}
		if decodeMutationBody(w, r, &in) != nil {
			fail(w, 400, "invalid JSON")
			return true
		}
		a.transferMu.Lock()
		defer a.transferMu.Unlock()
		next := x.project(project.ID)
		next.GitHub = &store.GitHubSource{IntegrationID: in.IntegrationID, RepositoryID: in.RepositoryID}
		next.Branch = strings.TrimSpace(in.Branch)
		if err := a.selectGitHubSource(r.Context(), &next, x); err != nil {
			fail(w, 400, err.Error())
			return true
		}
		next.GitURL, next.GitToken, next.SourceArchiveID, next.SourceArchive = githubCloneURL(next.GitHub.Repository), "", "", ""
		if next.WebhookSecret == "" {
			next.WebhookSecret = randomID()
		}
		if err := a.store.Save(next); err != nil {
			fail(w, 409, "could not save the project source")
			return true
		}
		a.audit(r.Context(), uid, "project.source.update", next.Name, scopeProject, next.ID, map[string]any{"kind": "github", "integration_id": in.IntegrationID, "repository_id": in.RepositoryID, "repository": next.GitHub.Repository})
		reply(w, 200, x.publicRecord(next))
	default:
		fail(w, 405, "method not allowed")
	}
	return true
}
