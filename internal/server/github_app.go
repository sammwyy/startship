package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/server/integrations/github"
	"github.com/sammwyy/startship/internal/store"
)

type githubAppSettings struct {
	Configured      bool     `json:"configured"`
	AppID           int64    `json:"app_id,omitempty"`
	Slug            string   `json:"slug,omitempty"`
	ClientID        string   `json:"client_id,omitempty"`
	HasClientSecret bool     `json:"has_client_secret"`
	UpdatedAt       int64    `json:"updated_at,omitempty"`
	Integrations    int      `json:"integrations"`
	WebhookURL      string   `json:"webhook_url"`
	PublicWebhook   bool     `json:"public_webhook"`
	CallbackURL     string   `json:"callback_url"`
	SettingsURL     string   `json:"settings_url,omitempty"`
	Permissions     []string `json:"permissions"`
	Events          []string `json:"events"`
}

var githubAppPermissions = []string{"Contents: Read-only", "Metadata: Read-only", "Pull requests: Read-only", "Members (organization): Read-only"}
var githubAppEventNames = []string{"Push", "Delete", "Pull request"}

const githubCallbackPath = "/api/integrations/github/callback"
const githubManifestCallbackPath = "/api/integrations/github/manifest-callback"

func (a *Server) githubWeb() string {
	if a.githubWebBase != "" {
		return a.githubWebBase
	}
	return "https://github.com"
}

func (a *Server) githubAppSettings(r *http.Request) githubAppSettings {
	base := a.githubPublicBase(r)
	webhookBase := a.publicWebhookURL()
	v := githubAppSettings{WebhookURL: githubAppWebhookURL(base, webhookBase), PublicWebhook: webhookBase != "", CallbackURL: base + githubCallbackPath, Permissions: githubAppPermissions, Events: githubAppEventNames}
	var clientSecret sql.NullString
	if a.store.DB.QueryRow("SELECT app_id,slug,client_id,client_secret_id,updated_at FROM github_app_registration WHERE id=1").Scan(&v.AppID, &v.Slug, &v.ClientID, &clientSecret, &v.UpdatedAt) == nil {
		v.Configured, v.HasClientSecret = true, clientSecret.Valid
		v.SettingsURL = a.githubWeb() + "/apps/" + v.Slug
	}
	a.store.DB.QueryRow("SELECT count(*) FROM github_integrations").Scan(&v.Integrations)
	return v
}

func githubAppWebhookURL(dashboard, public string) string {
	if public != "" {
		return public + publicGitHubWebhookPrefix + "app"
	}
	return dashboard + legacyGitHubWebhookPrefix + "app"
}

// githubSystemAPI serves the Platform Admin registration of the singleton GitHub App.
func (a *Server) githubSystemAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, x *access) bool {
	if len(p) < 3 || p[1] != "system" || p[2] != "github-app" || len(p) > 4 || len(p) == 4 && p[3] != "test" && p[3] != "manifest" {
		return false
	}
	if !x.admin {
		forbidden(w)
		return true
	}
	if len(p) == 4 {
		if r.Method != "POST" {
			fail(w, 405, "method not allowed")
			return true
		}
		if p[3] == "manifest" {
			a.startGitHubManifest(w, r, x)
			return true
		}
		g, err := a.githubApp()
		if err != nil {
			fail(w, 409, "configure the GitHub App first")
			return true
		}
		result, err := a.testGitHubApp(r.Context(), g)
		a.audit(r.Context(), uid, "github_app.test", g.Slug, scopePlatform, "", map[string]any{"app_id": g.ID, "ok": err == nil})
		if err != nil {
			fail(w, 502, err.Error())
			return true
		}
		reply(w, 200, result)
		return true
	}
	switch r.Method {
	case "GET":
		reply(w, 200, a.githubAppSettings(r))
	case "PUT":
		var in struct {
			AppID         int64   `json:"app_id"`
			Slug          string  `json:"slug"`
			ClientID      string  `json:"client_id"`
			ClientSecret  *string `json:"client_secret"`
			PrivateKey    *string `json:"private_key"`
			WebhookSecret *string `json:"webhook_secret"`
		}
		if decode(w, r, &in) != nil {
			fail(w, 400, "invalid JSON")
			return true
		}
		in.Slug, in.ClientID = strings.TrimSpace(in.Slug), strings.TrimSpace(in.ClientID)
		if in.AppID <= 0 || !githubSlug.MatchString(in.Slug) || in.ClientID == "" || len(in.ClientID) > 100 {
			fail(w, 400, "app_id, slug and client_id are required")
			return true
		}
		if in.PrivateKey != nil {
			if _, err := github.ParsePrivateKey(*in.PrivateKey); err != nil {
				fail(w, 400, err.Error())
				return true
			}
		}
		if in.WebhookSecret != nil && len(strings.TrimSpace(*in.WebhookSecret)) < 16 {
			fail(w, 400, "the webhook secret must be at least 16 characters")
			return true
		}
		rotated, err := a.saveGitHubApp(in.AppID, in.Slug, in.ClientID, in.PrivateKey, in.WebhookSecret, in.ClientSecret, false)
		if err != nil {
			status := 500
			if errors.Is(err, errGitHubAppConflict) || errors.Is(err, errGitHubAppIncomplete) {
				status = 409
				if errors.Is(err, errGitHubAppIncomplete) {
					status = 400
				}
			}
			fail(w, status, err.Error())
			return true
		}
		a.audit(r.Context(), uid, "github_app.update", in.Slug, scopePlatform, "", map[string]any{"app_id": in.AppID, "rotated": rotated})
		reply(w, 200, a.githubAppSettings(r))
	case "DELETE":
		var n int
		a.store.DB.QueryRow("SELECT count(*) FROM github_integrations").Scan(&n)
		if n > 0 {
			fail(w, 409, "disconnect and remove every workspace GitHub integration first")
			return true
		}
		g, _ := a.githubApp()
		err := a.store.Tx(func(tx *store.Tx) error {
			now := time.Now().Unix()
			if _, err := tx.Exec("UPDATE secret_versions SET revoked_at=? WHERE purpose LIKE 'github_app.%' AND revoked_at IS NULL", now); err != nil {
				return err
			}
			_, err := tx.Exec("DELETE FROM github_app_registration WHERE id=1")
			return err
		})
		if err != nil {
			fail(w, 500, "could not remove the GitHub App")
			return true
		}
		a.audit(r.Context(), uid, "github_app.delete", g.Slug, scopePlatform, "", map[string]any{"app_id": g.ID})
		reply(w, 200, a.githubAppSettings(r))
	default:
		fail(w, 405, "method not allowed")
	}
	return true
}

var errGitHubAppConflict = errors.New("the GitHub App ID cannot change while workspace integrations exist")
var errGitHubAppIncomplete = errors.New("private_key and webhook_secret are required")
var errGitHubAppRegistered = errors.New("a GitHub App is already registered")

func (a *Server) saveGitHubApp(appID int64, slug, clientID string, key, secret, clientSecret *string, createOnly bool) ([]string, error) {
	rotated := []string{}
	err := a.store.Tx(func(tx *store.Tx) error {
		var current int64
		var keyID, secretID string
		var clientID0 sql.NullString
		err := tx.QueryRow("SELECT app_id,private_key_id,webhook_secret_id,client_secret_id FROM github_app_registration WHERE id=1").Scan(&current, &keyID, &secretID, &clientID0)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if exists && createOnly {
			return errGitHubAppRegistered
		}
		if exists && current != appID {
			var n int
			if err := tx.QueryRow("SELECT count(*) FROM github_integrations").Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return errGitHubAppConflict
			}
		}
		if !exists && (key == nil || secret == nil) {
			return errGitHubAppIncomplete
		}
		now := time.Now().Unix()
		rotate := func(old *string, value *string, purpose string) error {
			if value == nil {
				return nil
			}
			if *old != "" {
				if _, err := tx.Exec("UPDATE secret_versions SET revoked_at=? WHERE id=?", now, *old); err != nil {
					return err
				}
			}
			id, err := a.sealSecret(tx, nil, purpose, strings.TrimSpace(*value))
			*old = id
			rotated = append(rotated, strings.TrimPrefix(purpose, "github_app."))
			return err
		}
		clientSecretID := clientID0.String
		if err := rotate(&keyID, key, "github_app.private_key"); err != nil {
			return err
		}
		if err := rotate(&secretID, secret, "github_app.webhook_secret"); err != nil {
			return err
		}
		if clientSecret != nil && strings.TrimSpace(*clientSecret) == "" {
			if clientSecretID != "" {
				if _, err := tx.Exec("UPDATE secret_versions SET revoked_at=? WHERE id=?", now, clientSecretID); err != nil {
					return err
				}
			}
			clientSecretID, clientSecret = "", nil
			rotated = append(rotated, "client_secret")
		}
		if err := rotate(&clientSecretID, clientSecret, "github_app.client_secret"); err != nil {
			return err
		}
		var cs any
		if clientSecretID != "" {
			cs = clientSecretID
		}
		_, err = tx.Exec(`INSERT INTO github_app_registration(id,app_id,client_id,slug,private_key_id,webhook_secret_id,client_secret_id,updated_at) VALUES(1,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET app_id=excluded.app_id,client_id=excluded.client_id,slug=excluded.slug,private_key_id=excluded.private_key_id,webhook_secret_id=excluded.webhook_secret_id,client_secret_id=excluded.client_secret_id,updated_at=excluded.updated_at`,
			appID, clientID, slug, keyID, secretID, cs, now)
		return err
	})
	return rotated, err
}

func (a *Server) testGitHubApp(ctx context.Context, g githubApp) (map[string]any, error) {
	jwt, err := g.jwt()
	if err != nil {
		return nil, err
	}
	var app struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	if err := a.githubRequest(ctx, "GET", "/app", jwt, nil, &app); err != nil {
		return nil, errors.New("GitHub rejected the App credentials: " + err.Error())
	}
	if app.ID != g.ID || !strings.EqualFold(app.Slug, g.Slug) {
		return nil, errors.New("the private key belongs to a different GitHub App")
	}
	var installations []githubInstallation
	if err := a.githubRequest(ctx, "GET", "/app/installations?per_page=100", jwt, nil, &installations); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "name": app.Name, "slug": app.Slug, "installations": len(installations), "client_secret": g.ClientSecret != ""}, nil
}
