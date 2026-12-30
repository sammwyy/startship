package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/sammwyy/startship/internal/routing"
)

const publicGitHubWebhookPrefix = "/_public/webhooks/github/"
const legacyGitHubWebhookPrefix = "/api/webhooks/github/"

func projectWebhookURL(dashboard, public, projectID string) string {
	if public != "" {
		return public + publicGitHubWebhookPrefix + projectID
	}
	return dashboard + legacyGitHubWebhookPrefix + projectID
}

func (a *Server) publicWebhookURL() string {
	a.proxyMu.RLock()
	defer a.proxyMu.RUnlock()
	return a.publicWebhookBase
}

func (a *Server) setPublicWebhookURL(base string) {
	a.proxyMu.Lock()
	defer a.proxyMu.Unlock()
	a.publicWebhookBase = base
}

func publicWebhookOrigin(base string) *url.URL {
	u, _ := url.Parse(base)
	return u
}

func (a *Server) publicWebhookHost() string {
	return publicWebhookOrigin(a.publicWebhookURL()).Hostname()
}

func (a *Server) checkPublicWebhookHost(base string) error {
	if base == "" || a.store == nil || a.store.DB == nil {
		return nil
	}
	host := publicWebhookOrigin(base).Hostname()
	var existing string
	err := a.store.DB.QueryRow("SELECT target_kind FROM host_claims WHERE host=?", host).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check public webhook host: %w", err)
	}
	return domainFailure(http.StatusConflict, "Public webhook URL uses a hostname already claimed by an existing route")
}

func (a *Server) servePublicWebhooks(w http.ResponseWriter, r *http.Request) bool {
	u := publicWebhookOrigin(a.publicWebhookURL())
	host := strings.Trim(routing.NormalizeHost(r.Host), "[]")
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	}
	if u.Host == "" || host != u.Hostname() {
		return false
	}
	id, ok := strings.CutPrefix(r.URL.Path, publicGitHubWebhookPrefix)
	if !ok || id == "" || id == "." || id == ".." || strings.Contains(id, "/") ||
		(u.Scheme == "https" && r.TLS == nil) {
		http.NotFound(w, r)
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	a.serveGitHubWebhook(w, r, id)
	return true
}

func (a *Server) serveGitHubWebhook(w http.ResponseWriter, r *http.Request, id string) {
	if id == "app" {
		a.githubAppWebhook(w, r)
	} else {
		a.webhook(w, r, id)
	}
}
