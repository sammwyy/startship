package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/sammwyy/startship/internal/server/integrations/github"
)

// githubApp is the decrypted singleton platform GitHub App registration.
type githubApp struct {
	ID                                        int64
	Slug, ClientID, Key, Secret, ClientSecret string
}

type githubAccount struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Type      string `json:"type"`
	AvatarURL string `json:"avatar_url"`
}

type githubInstallation struct {
	ID          int64             `json:"id"`
	AppID       int64             `json:"app_id"`
	Account     githubAccount     `json:"account"`
	Suspended   *time.Time        `json:"suspended_at"`
	Permissions map[string]string `json:"permissions"`
	Selection   string            `json:"repository_selection"`
}

type githubRepository struct {
	ID           int64  `json:"id"`
	Name         string `json:"full_name"`
	Branch       string `json:"default_branch"`
	Private      bool   `json:"private"`
	Installation int64  `json:"installation_id"`
	Account      string `json:"account"`
}

var errGitHubUnconfigured = errors.New("the platform GitHub App is not configured")

func (a *Server) githubApp() (githubApp, error) {
	var g githubApp
	var keyID, secretID string
	var clientSecretID sql.NullString
	err := a.store.DB.QueryRow("SELECT app_id,slug,client_id,private_key_id,webhook_secret_id,client_secret_id FROM github_app_registration WHERE id=1").Scan(&g.ID, &g.Slug, &g.ClientID, &keyID, &secretID, &clientSecretID)
	if errors.Is(err, sql.ErrNoRows) {
		return g, errGitHubUnconfigured
	}
	if err != nil {
		return g, err
	}
	if g.Key, err = a.openSecret(keyID); err != nil {
		return g, err
	}
	if g.Secret, err = a.openSecret(secretID); err != nil {
		return g, err
	}
	if clientSecretID.Valid {
		g.ClientSecret, err = a.openSecret(clientSecretID.String)
	}
	return g, err
}

var githubSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
var githubRepoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]+$`)

var githubHTTP = github.NewHTTPClient()

func (g githubApp) jwt() (string, error) {
	return github.SignAppJWT(g.ID, g.Key)
}

func (a *Server) githubRequest(ctx context.Context, method, endpoint, token string, input, output any) error {
	return github.NewClient(a.githubAPIBase, githubHTTP).Request(ctx, method, endpoint, token, input, output)
}

func (a *Server) githubToken(ctx context.Context, g githubApp, installation, repo int64) (string, error) {
	return github.NewClient(a.githubAPIBase, githubHTTP).InstallationToken(ctx, g.ID, g.Key, installation, repo)
}

func (a *Server) githubPublicBase(r *http.Request) string {
	if domain := a.currentDashboardDomain(); domain != "" {
		return "https://" + domain
	}
	u := url.URL{Scheme: "http", Host: r.Host}
	if a.secureRequest(r) {
		u.Scheme = "https"
	}
	return u.String()
}

func githubCloneURL(repo string) string { return "https://github.com/" + repo + ".git" }
