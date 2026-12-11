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
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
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

type githubResponseError struct{ status int }

func (e githubResponseError) Error() string {
	return fmt.Sprintf("GitHub API returned HTTP %d", e.status)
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
		return githubResponseError{res.StatusCode}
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
