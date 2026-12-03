package server

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type githubApp struct {
	User, Hook, Slug, Key, Secret, ClientID, ClientSecret string
	ID                                                    int64
}

type githubInstallation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
	Suspended *time.Time `json:"suspended_at"`
}

type githubRepository struct {
	ID           int64  `json:"id"`
	Name         string `json:"full_name"`
	Branch       string `json:"default_branch"`
	Private      bool   `json:"private"`
	Installation int64  `json:"installation_id"`
	Account      string `json:"account"`
}

func (a *Server) githubApp(column, value string) (githubApp, error) {
	var g githubApp
	query := "SELECT user_id,hook_id,app_id,slug,private_key,webhook_secret,client_id,client_secret FROM github_apps WHERE "
	if column == "hook_id" {
		query += "hook_id=?"
	} else {
		query += "user_id=?"
	}
	err := a.store.DB.QueryRow(query, value).Scan(&g.User, &g.Hook, &g.ID, &g.Slug, &g.Key, &g.Secret, &g.ClientID, &g.ClientSecret)
	return g, err
}

var githubName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
var githubRepoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]+$`)

func githubPrivateKey(raw string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(raw))
	if block != nil {
		if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
			return key, nil
		}
		if parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			if key, ok := parsed.(*rsa.PrivateKey); ok {
				return key, nil
			}
		}
	}
	return nil, errors.New("invalid GitHub App private key")
}

func (g githubApp) jwt() (string, error) {
	key, err := githubPrivateKey(g.Key)
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	claims, _ := json.Marshal(map[string]any{"iss": g.ID, "iat": now - 60, "exp": now + 540})
	encode := base64.RawURLEncoding.EncodeToString
	message := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	return message + "." + encode(sig), err
}

var githubHTTP = &http.Client{
	Timeout:       20 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (a *Server) githubRequest(ctx context.Context, method, endpoint, token string, input, output any) error {
	base := a.githubAPIBase
	if base == "" {
		base = "https://api.github.com"
	}
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, base+endpoint, body)
	if err != nil {
		return errors.New("invalid GitHub request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := githubHTTP.Do(req)
	if err != nil {
		return errors.New("GitHub API unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("GitHub API returned HTTP %d", res.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(output) != nil {
		return errors.New("invalid GitHub API response")
	}
	return nil
}

func (a *Server) githubToken(ctx context.Context, g githubApp, installation, repo int64) (string, error) {
	jwt, err := g.jwt()
	if err != nil {
		return "", err
	}
	body := map[string]any{}
	if repo != 0 {
		body["repository_ids"] = []int64{repo}
		body["permissions"] = map[string]string{"contents": "read"}
	}
	var result struct{ Token string }
	err = a.githubRequest(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", installation), jwt, body, &result)
	if err == nil && result.Token == "" {
		err = errors.New("GitHub returned an empty installation token")
	}
	return result.Token, err
}

func (a *Server) githubInstallations(ctx context.Context, g githubApp) ([]githubInstallation, error) {
	jwt, err := g.jwt()
	if err != nil {
		return nil, err
	}
	items := []githubInstallation{}
	for page := 1; ; page++ {
		var result []githubInstallation
		if err := a.githubRequest(ctx, "GET", fmt.Sprintf("/app/installations?per_page=100&page=%d", page), jwt, nil, &result); err != nil {
			return nil, err
		}
		items = append(items, result...)
		if len(result) < 100 {
			break
		}
	}
	tx, err := a.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM github_installations WHERE hook_id=?", g.Hook); err != nil {
		return nil, err
	}
	for _, i := range items {
		if i.Suspended == nil {
			if _, err := tx.Exec("INSERT INTO github_installations SELECT hook_id,?,? FROM github_apps WHERE hook_id=?", i.ID, i.Account.Login, g.Hook); err != nil {
				return nil, err
			}
		}
	}
	return items, tx.Commit()
}

func (a *Server) githubRepos(ctx context.Context, g githubApp) ([]githubRepository, error) {
	items, err := a.githubInstallations(ctx, g)
	if err != nil {
		return nil, err
	}
	repos := []githubRepository{}
	for _, i := range items {
		if i.Suspended != nil {
			continue
		}
		token, err := a.githubToken(ctx, g, i.ID, 0)
		if err != nil {
			return nil, err
		}
		for page := 1; ; page++ {
			var result struct{ Repositories []githubRepository }
			if err := a.githubRequest(ctx, "GET", fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page), token, nil, &result); err != nil {
				return nil, err
			}
			for _, repo := range result.Repositories {
				repo.Installation, repo.Account = i.ID, i.Account.Login
				repos = append(repos, repo)
			}
			if len(result.Repositories) < 100 {
				break
			}
		}
	}
	return repos, nil
}

func (a *Server) githubPublicBase(r *http.Request) string {
	if a.dashboardDomain != "" {
		return "https://" + a.dashboardDomain
	}
	u := url.URL{Scheme: "http", Host: r.Host}
	if secureRequest(r) {
		u.Scheme = "https"
	}
	return u.String()
}

func (a *Server) githubAccount(w http.ResponseWriter, r *http.Request, path []string, s sessionIdentity) {
	if s.local || s.token != nil {
		fail(w, 403, "GitHub connections require a signed-in HTTP session")
		return
	}
	g, err := a.githubApp("user_id", s.userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, 500, "GitHub connection unavailable")
		return
	}
	switch {
	case len(path) == 0 && r.Method == "GET":
		if g.ID == 0 {
			reply(w, 200, map[string]bool{"connected": false})
			return
		}
		rows, err := a.store.DB.QueryContext(r.Context(), "SELECT DISTINCT account FROM github_installations WHERE hook_id=? ORDER BY account COLLATE NOCASE", g.Hook)
		if err != nil {
			fail(w, 500, "GitHub installations unavailable")
			return
		}
		defer rows.Close()
		accounts := []string{}
		for rows.Next() {
			var account string
			if err := rows.Scan(&account); err != nil {
				fail(w, 500, "GitHub installations unavailable")
				return
			}
			accounts = append(accounts, account)
		}
		if rows.Err() != nil {
			fail(w, 500, "GitHub installations unavailable")
			return
		}
		reply(w, 200, map[string]any{"connected": true, "slug": g.Slug, "install_url": "https://github.com/apps/" + g.Slug + "/installations/new", "manage_url": "https://github.com/apps/" + g.Slug, "accounts": accounts})
	case len(path) == 0 && r.Method == "DELETE":
		tx, err := a.store.DB.Begin()
		if err == nil {
			defer tx.Rollback()
			_, err = tx.Exec("DELETE FROM github_setup WHERE user_id=?", s.userID)
			if err == nil {
				_, err = tx.Exec("DELETE FROM github_apps WHERE user_id=?", s.userID)
			}
			if err == nil {
				err = tx.Commit()
			}
		}
		if err != nil {
			fail(w, 500, "could not disconnect GitHub")
			return
		}
		reply(w, 200, map[string]bool{"connected": false})
	case len(path) == 1 && path[0] == "connect" && r.Method == "POST":
		if g.ID != 0 {
			fail(w, 409, "disconnect the existing GitHub App before connecting another")
			return
		}
		var input struct{ Organization string }
		if decode(w, r, &input) != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		input.Organization = strings.TrimSpace(input.Organization)
		if input.Organization != "" && !githubName.MatchString(input.Organization) {
			fail(w, 400, "invalid GitHub organization")
			return
		}
		state, hook, base := randomID(), randomID(), a.githubPublicBase(r)
		_, err := a.store.DB.Exec("INSERT INTO github_setup VALUES(?,?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET state=excluded.state,hook_id=excluded.hook_id,base_url=excluded.base_url,organization=excluded.organization,expires=excluded.expires", state, s.userID, hook, base, input.Organization, time.Now().Add(15*time.Minute).Unix())
		if err != nil {
			fail(w, 500, "could not start GitHub setup")
			return
		}
		reply(w, 200, map[string]string{"url": base + "/api/github/setup/" + state + "/launch"})
	case len(path) == 1 && path[0] == "repos" && r.Method == "GET":
		if g.ID == 0 {
			reply(w, 200, []githubRepository{})
			return
		}
		repos, err := a.githubRepos(r.Context(), g)
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		reply(w, 200, repos)
	default:
		fail(w, 405, "method not allowed")
	}
}

var githubLaunch = template.Must(template.New("github").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Connect GitHub · Startship</title></head>
<body><h1>Connect GitHub to Startship</h1><p>Create a GitHub App, then install it on your account or organization and choose which repositories it may access.</p>
<form method="post" action="{{.Action}}"><input type="hidden" name="manifest" value="{{.Manifest}}"><button type="submit">Continue to GitHub</button></form></body></html>`))

func (a *Server) githubSetupPage(w http.ResponseWriter, r *http.Request, state, op string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != "GET" {
		fail(w, 405, "method not allowed")
		return
	}
	if op == "installed" {
		g, err := a.githubApp("hook_id", state)
		if err != nil {
			fail(w, 404, "GitHub App not found")
			return
		}
		if id, _ := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64); id > 0 {
			jwt, err := g.jwt()
			var installation githubInstallation
			if err == nil {
				err = a.githubRequest(r.Context(), "GET", fmt.Sprintf("/app/installations/%d", id), jwt, nil, &installation)
			}
			if err != nil || installation.ID != id {
				fail(w, 502, "could not verify GitHub installation")
				return
			}
			if installation.Suspended == nil {
				if err := a.githubInstallEvent(g, "created", installation); err != nil {
					fail(w, 500, "could not save GitHub installation")
					return
				}
			}
		}
		http.Redirect(w, r, "/#/account/connections", http.StatusSeeOther)
		return
	}
	var user, hook, base, org string
	if err := a.store.DB.QueryRow("SELECT user_id,hook_id,base_url,organization FROM github_setup WHERE state=? AND expires>?", state, time.Now().Unix()).Scan(&user, &hook, &base, &org); err != nil {
		fail(w, 404, "GitHub setup link has expired")
		return
	}
	cookieName := "startship_github_setup"
	cookiePath := "/api/github/setup/" + state + "/"
	if op == "launch" {
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: state, Path: cookiePath, MaxAge: 900, HttpOnly: true, Secure: strings.HasPrefix(base, "https://"), SameSite: http.SameSiteLaxMode})
		action := "https://github.com/settings/apps/new"
		if org != "" {
			action = "https://github.com/organizations/" + org + "/settings/apps/new"
		}
		manifest, _ := json.Marshal(map[string]any{
			"name": "startship-" + hook[:20], "url": base, "public": true,
			"redirect_url":        base + cookiePath + "callback",
			"setup_url":           base + "/api/github/setup/" + hook + "/installed",
			"setup_on_update":     true,
			"hook_attributes":     map[string]any{"url": base + "/api/webhooks/github/apps/" + hook, "active": true},
			"default_permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"},
			"default_events":      []string{"push", "delete", "pull_request"},
		})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = githubLaunch.Execute(w, map[string]string{"Action": action + "?state=" + url.QueryEscape(state), "Manifest": string(manifest)})
		return
	}
	cookie, err := r.Cookie(cookieName)
	code := r.URL.Query().Get("code")
	if op != "callback" || err != nil || cookie.Value != state || r.URL.Query().Get("state") != state || code == "" {
		fail(w, 400, "invalid GitHub setup callback")
		return
	}
	var app struct {
		ID           int64
		Slug         string
		Key          string `json:"pem"`
		Secret       string `json:"webhook_secret"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := a.githubRequest(r.Context(), "POST", "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &app); err != nil {
		fail(w, 502, err.Error())
		return
	}
	if app.ID <= 0 || !githubName.MatchString(app.Slug) || app.Secret == "" {
		fail(w, 502, "invalid GitHub App configuration")
		return
	}
	if _, err = githubPrivateKey(app.Key); err != nil {
		fail(w, 502, err.Error())
		return
	}
	tx, err := a.store.DB.Begin()
	if err != nil {
		fail(w, 500, "could not save GitHub App")
		return
	}
	defer tx.Rollback()
	result, err := tx.Exec("DELETE FROM github_setup WHERE state=? AND user_id=?", state, user)
	if err == nil {
		n, _ := result.RowsAffected()
		if n != 1 {
			fail(w, 409, "GitHub setup is no longer active")
			return
		}
		_, err = tx.Exec("INSERT INTO github_apps VALUES(?,?,?,?,?,?,?,?)", user, hook, app.ID, app.Slug, app.Key, app.Secret, app.ClientID, app.ClientSecret)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, 500, "could not save GitHub App")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: cookiePath, MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "https://github.com/apps/"+app.Slug+"/installations/new", http.StatusSeeOther)
}

func (a *Server) githubInstallEvent(g githubApp, action string, i githubInstallation) error {
	if i.ID <= 0 {
		return nil
	}
	if action == "deleted" || action == "suspend" {
		_, err := a.store.DB.Exec("DELETE FROM github_installations WHERE hook_id=? AND installation_id=?", g.Hook, i.ID)
		return err
	}
	_, err := a.store.DB.Exec("INSERT INTO github_installations SELECT hook_id,?,? FROM github_apps WHERE hook_id=? ON CONFLICT(hook_id,installation_id) DO UPDATE SET account=excluded.account", i.ID, i.Account.Login, g.Hook)
	return err
}

func githubCloneURL(repo string) string { return "https://github.com/" + repo + ".git" }

func (a *Server) selectGitHubSource(ctx context.Context, p *Record, s sessionIdentity) error {
	if s.local || s.token != nil {
		return errors.New("selecting a GitHub repository requires a signed-in HTTP session")
	}
	ref := p.GitHub
	if ref.InstallationID <= 0 || ref.RepositoryID <= 0 || !githubRepoName.MatchString(ref.Repository) {
		return errors.New("select a repository from your GitHub installations")
	}
	g, err := a.githubApp("user_id", s.userID)
	if err != nil {
		return errors.New("connect GitHub in account settings first")
	}
	token, err := a.githubToken(ctx, g, ref.InstallationID, ref.RepositoryID)
	if err != nil {
		return fmt.Errorf("GitHub repository is not available to your installation: %w", err)
	}
	var repo githubRepository
	if err := a.githubRequest(ctx, "GET", "/repos/"+ref.Repository, token, nil, &repo); err != nil {
		return err
	}
	if repo.ID != ref.RepositoryID || !strings.EqualFold(ref.Repository, repo.Name) {
		return errors.New("GitHub repository selection does not match the installed repository")
	}
	ref.HookID, ref.Repository = g.Hook, repo.Name
	if p.Branch == "" {
		p.Branch = repo.Branch
	}
	return nil
}

func (a *Server) cloneGitHub(p Record, dir string) error {
	ref := p.GitHub
	g, err := a.githubApp("hook_id", ref.HookID)
	if err != nil {
		return errors.New("project GitHub connection is unavailable; reconnect the repository in Source settings")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	token, err := a.githubToken(ctx, g, ref.InstallationID, ref.RepositoryID)
	if err != nil {
		return fmt.Errorf("cannot access the project's GitHub installation: %w", err)
	}
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--branch", p.Branch, "--", githubCloneURL(ref.Repository), dir)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+auth,
		"GIT_CONFIG_KEY_1=http.followRedirects", "GIT_CONFIG_VALUE_1=false")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("GitHub clone failed (%w); check the configured branch and installation repository access", err)
	}
	return nil
}
