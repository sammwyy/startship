package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sammwyy/startship/internal/catalog"
	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/detect"
	"github.com/sammwyy/startship/internal/firewall"
	"github.com/sammwyy/startship/internal/metrics"
	"github.com/sammwyy/startship/internal/migrate"
	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/recipes"
	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/routing"
	"github.com/sammwyy/startship/internal/server/httpx"
	"github.com/sammwyy/startship/internal/store"
	"github.com/sammwyy/startship/registry"
	"golang.org/x/crypto/bcrypt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type deploymentScheduler interface {
	Enqueue(key, id string, build func(string)) bool
}

type Server struct {
	gitops               gitOpsRuntime
	oom                  oomGuard
	loginLimits          loginLimiter
	totpLimits           loginLimiter
	buildBotMu           sync.Mutex
	buildBotSlots        chan struct{}
	buildBotQueue        int
	githubAPIBase        string
	githubWebBase        string
	githubWake           chan struct{}
	secretKeyOnce        sync.Once
	secretKeyValue       []byte
	secretKeyID          string
	secretKeyErr         error
	sleep                sleepRuntime
	dockerService        func(...string) (string, error)
	dockerStream         func(io.Writer, ...string) error
	dockerInput          func(io.Reader, ...string) error
	backupOnce           sync.Once
	backupWake           chan struct{}
	backupMu             sync.Mutex
	backupActive         int
	recipes              *registry.Cache[recipes.Registry]
	serviceCatalog       *registry.Cache[catalog.Registry]
	recipeFile           func(recipeApp, recipes.File, string, string) (string, error)
	resourcesMu          sync.Mutex
	transferMu           sync.Mutex
	volumeSizeMu         sync.Mutex
	volumeSizeAt         time.Time
	serviceReservedPorts map[int]bool
	store                *Store
	data                 string
	mu                   sync.Mutex
	deployments          deploymentScheduler
	routerOnce           sync.Once
	routerRefresh        sync.Mutex
	router               *router.Router
	routerOptions        router.Options
	routerListeners      routerListeners
	listInterfaces       func() ([]config.NetworkInterface, error)
	firewall             firewallRuntime
	network              networkRuntime
	agents               *nodeTransport
	traffic              trafficMetrics
	canary               canaryMetrics
	metrics              *metrics.Aggregator
	metricsExporter      *observabilityExporter
	cron                 cronRuntime
	// https preserves the legacy dashboard HTTP redirect when autocert is enabled.
	proxyMu             sync.RWMutex
	trustedProxiesSet   bool
	trustedProxiesList  []netip.Prefix
	dashboardDomain     string
	publicWebhookBase   string
	https               bool
	updates             *updates
	live                *liveHub
	telemetry           hostTelemetry
	liveSessionInterval time.Duration
	certMu              sync.Mutex
	tlsCertificates     tlsCertificateIndex
	challenges          sync.Map
	issuing             sync.Map
	acmeIssuer          func(context.Context, Certificate) (Certificate, error)
	legacyCertificate   func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	migrateHost         migrate.Host
	migrationsMu        sync.Mutex
	migrationJobs       []*migrate.MigrationJob
	migrationJobsLoaded bool
	lookupNetIP         func(context.Context, string) ([]netip.Addr, error)
	lookupTXT           func(context.Context, string) ([]string, error)
}

// Response-only fields must not be persisted or accepted as app configuration.
type apiRecord struct {
	Record
	URL          string   `json:"url,omitempty"`
	AvatarURL    string   `json:"avatar_url,omitempty"`
	Redeployable bool     `json:"redeployable,omitempty"`
	HasGitToken  bool     `json:"has_git_token,omitempty"`
	Permissions  []string `json:"permissions,omitempty"`
}

func publicRecord(v Record) apiRecord {
	hasToken := v.GitToken != ""
	v.GitToken = ""
	v.GitURL = detect.ScrubGitURL(v.GitURL)
	v.SourceArchiveID = ""
	v.BuildEnv = nil
	v.EnvironmentSecrets, v.EnvironmentBindings = nil, nil
	v.EnvironmentTarget = ""
	v.LogStart = 0
	v.DeploymentTimings = nil
	v.DeploymentTimingProfile = ""
	if v.Kind != "projects" && v.Kind != "apps" {
		v.Env = nil
	}
	if v.Kind == "apps" {
		v.GitURL, v.Branch = "", ""
	}
	out := apiRecord{Record: v, HasGitToken: v.Kind == "projects" && hasToken}
	if v.Kind == "routes" {
		out.URL = routeURL(v)
		out.ContainerID = v.AppID
	}
	return out
}

func reply(w http.ResponseWriter, status int, v any) {
	httpx.Reply(w, status, v)
}
func fail(w http.ResponseWriter, status int, msg string) {
	httpx.Fail(w, status, msg)
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	return httpx.Decode(w, r, v)
}
func (a *Server) setTrustedProxies(proxies []netip.Prefix) {
	a.proxyMu.Lock()
	a.trustedProxiesSet = true
	a.trustedProxiesList = append([]netip.Prefix(nil), proxies...)
	a.proxyMu.Unlock()
	if a.router != nil {
		a.router.SetTrustedProxies(proxies)
	}
}

func (a *Server) trustedProxies() []netip.Prefix {
	a.proxyMu.RLock()
	set := a.trustedProxiesSet
	list := a.trustedProxiesList
	a.proxyMu.RUnlock()
	if set {
		return list
	}
	if len(a.routerOptions.TrustedProxies) > 0 {
		return a.routerOptions.TrustedProxies
	}
	raw := strings.TrimSpace(os.Getenv("STARTSHIP_TRUSTED_PROXIES"))
	if raw == "" {
		return nil
	}
	var parts []string
	for _, entry := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	parsed, err := firewall.ParseTrustedProxies(parts)
	if err != nil {
		return nil
	}
	return parsed
}

func (a *Server) currentDashboardDomain() string {
	a.proxyMu.RLock()
	domain := a.dashboardDomain
	a.proxyMu.RUnlock()
	return domain
}

func (a *Server) setDashboardDomain(domain string) {
	a.proxyMu.Lock()
	a.dashboardDomain = domain
	a.proxyMu.Unlock()
}

func isTrustedProxyPeer(remoteAddr string, proxies []netip.Prefix) bool {
	if len(proxies) == 0 {
		return false
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	peer, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	peer = peer.Unmap()
	for _, prefix := range proxies {
		if prefix.Contains(peer) {
			return true
		}
	}
	return false
}

func (a *Server) secureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	if !strings.EqualFold(proto, "https") {
		return false
	}
	return isTrustedProxyPeer(r.RemoteAddr, a.trustedProxies())
}
func (a *Server) createUser(user, pass string) (string, error) {
	return a.createUserPending(user, pass, false)
}

func (a *Server) createUserPending(user, pass string, pending bool) (string, error) {
	return a.insertUser(user, pass, pending, true)
}

// insertUser creates an account; the first one becomes Platform Admin. A personal workspace is
// only created for accounts that sign themselves up (setup, first-run bootstrap).
func (a *Server) insertUser(user, pass string, pending, personal bool) (string, error) {
	user = strings.TrimSpace(user)
	if len(user) < 1 || len(user) > 100 || len(pass) < 8 {
		return "", fmt.Errorf("username required; password must be at least 8 characters")
	}
	hash, e := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if e != nil {
		return "", e
	}
	a.store.Lock()
	defer a.store.Unlock()
	tx, e := a.store.DB.Begin()
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	id := randomID()
	var existing int
	if e = tx.QueryRow("SELECT count(*) FROM users").Scan(&existing); e != nil {
		return "", e
	}
	if _, e = tx.Exec("INSERT INTO users(id,username,password,must_change_password) VALUES(?,?,?,?)", id, user, string(hash), pending); e != nil {
		return "", e
	}
	if existing == 0 {
		if _, e = a.grant(tx, id, platformAdminRole, scopePlatform, "", "setup"); e != nil {
			return "", e
		}
	}
	var changes []Record
	if personal {
		ws := Record{ID: randomID(), Kind: "workspaces", Owner: id, Name: user + "'s Workspace", Created: time.Now().UTC()}
		b, _ := json.Marshal(ws)
		if _, e = tx.Exec("INSERT INTO records VALUES(?,?,?,?,?)", ws.ID, ws.Kind, id, "", string(b)); e != nil {
			return "", e
		}
		if _, e = a.grant(tx, id, "administrator", scopeWorkspace, ws.ID, "setup"); e != nil {
			return "", e
		}
		changes = append(changes, ws)
	}
	if e := tx.Commit(); e != nil {
		return "", e
	}
	a.store.Notify(changes...)
	return id, nil
}

// resetPassword sets a temporary password that must be replaced at the next sign-in.
func (a *Server) resetPassword(uid, pass string) error {
	if len(pass) < 8 || len(pass) > 72 {
		return fmt.Errorf("password must be between 8 and 72 bytes")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	tx, err := a.store.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var username string
	if err = tx.QueryRow("UPDATE users SET password=?,must_change_password=1 WHERE id=? RETURNING username", string(hash), uid).Scan(&username); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM sessions WHERE user_id=?", uid); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	a.loginLimits.clearAccount(username)
	a.publishAccount(uid)
	return nil
}
func (a *Server) user(r *http.Request) string {
	s := a.authenticate(r)
	if s.totp != "" {
		return ""
	}
	return s.userID
}

func (a *Server) api() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/artifacts/") {
			a.serveBuildBotArtifacts(w, r)
			return
		}
		if slug, ok := strings.CutPrefix(r.URL.Path, "/status/"); ok && statusSlug.MatchString(slug) {
			page := r.Clone(r.Context())
			page.URL.Path = "/"
			dashboard.ServeHTTP(w, page)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			if r.URL.Query().Has("deployment_protection") {
				w.Header().Set("Referrer-Policy", "no-referrer")
			}
			dashboard.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		// Reject browser cross-origin mutations, including login CSRF.
		if r.Method != "GET" && r.Method != "HEAD" {
			if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host && origin != "https://"+r.Host {
				fail(w, 403, "cross-origin request rejected")
				return
			}
		}
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(p) == 3 && p[1] == "status" {
			a.servePublicStatus(w, r, p[2])
			return
		}
		if localRequest(r) && len(p) > 1 && (p[1] == "login" || p[1] == "refresh" || p[1] == "logout" || p[1] == "setup" && r.Method != "GET" || p[1] == "me" && r.Method != "GET") {
			fail(w, 400, "this operation requires an HTTP login session, not the local admin socket")
			return
		}
		if len(p) < 2 || p[0] != "api" {
			fail(w, 404, "Startship JSON API")
			return
		}
		if len(p) == 4 && p[1] == "webhooks" && p[2] == "github" {
			a.serveGitHubWebhook(w, r, p[3])
			return
		}
		if len(p) == 2 && p[1] == "deployment-protection-login" {
			a.protectionLogin(w, r)
			return
		}
		if strings.TrimRight(r.URL.Path, "/") == githubManifestCallbackPath {
			a.githubManifestCallback(w, r)
			return
		}
		if strings.TrimRight(r.URL.Path, "/") == githubCallbackPath {
			a.githubCallback(w, r)
			return
		}
		if p[1] == "setup" {
			if r.Method == "GET" {
				var n int
				a.store.DB.QueryRow("SELECT count(*) FROM users").Scan(&n)
				reply(w, 200, map[string]bool{"required": n == 0, "completed": a.setupComplete()})
				return
			}
			if r.Method != "POST" {
				fail(w, 405, "method not allowed")
				return
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			var n int
			a.store.DB.QueryRow("SELECT count(*) FROM users").Scan(&n)
			if n != 0 {
				fail(w, 409, "already configured")
				return
			}
			var v struct{ Username, Password string }
			if decode(w, r, &v) != nil {
				fail(w, 400, "invalid JSON")
				return
			}
			id, e := a.createUser(v.Username, v.Password)
			if e != nil {
				fail(w, 400, e.Error())
				return
			}
			if e := a.markSetupComplete(); e != nil {
				fail(w, 500, "setup failed")
				return
			}
			reply(w, 201, map[string]string{"id": id})
			return
		}
		if len(p) == 2 && r.Method == "POST" {
			switch p[1] {
			case "login":
				a.login(w, r)
				return
			case "refresh":
				a.refreshSession(w, r)
				return
			case "logout":
				a.logout(w, r)
				return
			}
		}
		if (len(p) == 2 || len(p) == 3) && p[1] == "totp" {
			action := ""
			if len(p) == 3 {
				action = p[2]
			}
			a.totpAPI(w, r, action)
			return
		}
		s := a.authenticate(r)
		if s.totp != "" {
			failTOTP(w, s.totp)
			return
		}
		uid := s.userID
		if p[1] == "mcp" && len(p) == 2 && s.token == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="startship"`)
			fail(w, 401, "MCP requires a personal access token")
			return
		}
		if uid == "" {
			if len(p) == 2 && p[1] == "live" && s.digest != "" &&
				r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
				r.Header.Get("Origin") != "" {
				if refresh, err := r.Cookie(refreshCookie); err != nil || refresh.Value == "" {
					a.liveHandler(w, r, "")
					return
				}
			}
			fail(w, 401, "authentication required")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, s))
		if p[1] != "live" {
			a.touchSession(s)
		}
		if s.token != nil {
			if why := tokenDenied(r, p, s.token); why != "" {
				fail(w, 403, why)
				return
			}
		}
		if p[1] == "me" && len(p) == 2 {
			if r.Method == "PATCH" {
				a.updateAccount(w, r, s)
				return
			}
			if r.Method != "GET" {
				w.Header().Set("Allow", "GET, PATCH")
				fail(w, 405, "method not allowed")
				return
			}
			profile := accountProfile{ID: uid}
			var pending bool
			if err := a.store.DB.QueryRow("SELECT username,display_name,email,must_change_password FROM users WHERE id=?", uid).
				Scan(&profile.Username, &profile.DisplayName, &profile.Email, &pending); err != nil {
				fail(w, 500, "account unavailable")
				return
			}
			x := a.accessFor(s)
			var token *tokenInfo
			if s.token != nil {
				token = &tokenInfo{s.token.id, s.token.name}
			}
			reply(w, 200, struct {
				accountProfile
				MustChangePassword bool       `json:"must_change_password"`
				SetupCompleted     bool       `json:"setup_completed"`
				LocalAdmin         bool       `json:"local_admin"`
				PlatformAdmin      bool       `json:"platform_admin"`
				Permissions        []string   `json:"permissions"`
				SessionID          string     `json:"session_id,omitempty"`
				Token              *tokenInfo `json:"token,omitempty"`
			}{profile, pending, a.setupComplete(), s.local, x.admin, x.list("", ""), s.sessionID, token})
			return
		}
		var pending bool
		if err := a.store.DB.QueryRow("SELECT must_change_password FROM users WHERE id=?", uid).Scan(&pending); err != nil {
			fail(w, 500, "account unavailable")
			return
		}
		if pending && !localRequest(r) {
			fail(w, 403, "change your password to complete setup before continuing")
			return
		}
		if p[1] == "live" && len(p) == 2 {
			a.liveHandler(w, r, uid)
			return
		}
		if len(p) == 3 && p[1] == "me" && p[2] == "preferences" {
			a.preferencesAPI(w, r, uid)
			return
		}
		if len(p) >= 3 && p[1] == "me" && p[2] == "sessions" {
			switch {
			case len(p) == 3 && r.Method == "GET":
				items, err := a.accountSessions(uid)
				if err != nil {
					fail(w, 500, "sessions unavailable")
					return
				}
				reply(w, 200, items)
			case len(p) == 4 && r.Method == "DELETE":
				a.endSession(w, r, s, p[3], "session.revoke")
			default:
				fail(w, 405, "method not allowed")
			}
			return
		}
		x := a.accessFor(s)
		if a.buildBotAPI(w, r, p, x) {
			return
		}
		var routeEnvironment, routeProject string
		if len(p) >= 3 && p[1] == "me" && p[2] == "tokens" {
			a.tokensAPI(w, r, p, uid, x)
			return
		}
		if p[1] == "mcp" && len(p) == 2 {
			a.mcpHandler(w, r, s)
			return
		}
		if len(p) == 3 && p[1] == "pipeline" && p[2] == "templates" && r.Method == "GET" {
			reply(w, 200, pipeline.Templates())
			return
		}
		if a.terminalAPI(w, r, p, s, x) || a.filesAPI(w, r, p, uid, x) {
			return
		}
		if a.observabilityAPI(w, r, p, x) {
			return
		}
		if a.placementAPI(w, r, p, uid, x) {
			return
		}
		if a.blueprintAPI(w, r, p, x) || a.gitOpsAPI(w, r, p, x) {
			return
		}
		if a.transfersAPI(w, r, p, uid, x) || a.catalogAPI(w, r, p, x) || a.networkAPI(w, r, p, uid, x) || a.firewallAPI(w, r, uid, x) || a.backupsAPI(w, r, p, uid, x) || a.servicesAPI(w, r, p, uid, x) || a.networkingAPI(w, r, p, uid, x) || a.certificatesAPI(w, r, p, uid, x) || a.recipeAppsAPI(w, r, p, uid, x) {
			return
		}
		if len(p) == 3 && p[1] == "detect" && p[2] == "git" && r.Method == "POST" {
			a.detectGitAPI(w, r, x)
			return
		}
		if len(p) == 2 && p[1] == "detect" && r.Method == "POST" {
			a.detectAPI(w, r, x)
			return
		}
		if a.activityAPI(w, r, p, x) || a.accessAPI(w, r, p, uid, x) || a.migrateAPI(w, r, p, uid, x) || a.githubSystemAPI(w, r, p, uid, x) || a.nodesAPI(w, r, p, uid, x) || a.systemAPI(w, r, p, uid, x) || a.projectSourceAPI(w, r, p, uid, x) {
			return
		}
		if len(p) >= 4 && p[1] == "projects" {
			eligible := len(p) == 4 && p[3] == "eligible-domains"
			scoped := len(p) >= 6 && p[3] == "environments" && (p[5] == "routes" || p[5] == "eligible-domains")
			if eligible || scoped {
				project, err := a.store.Get(p[2])
				if err != nil || project.Kind != "projects" || !x.visible(project) {
					fail(w, 404, "not found")
					return
				}
				if scoped {
					routeEnvironment = p[4]
				}
				if eligible || p[5] == "eligible-domains" {
					if !x.can(project, "domains.manage") || !x.environmentAllows(a.store.DB, project, routeEnvironment, "domains.manage") {
						forbidden(w)
					} else if r.Method != "GET" || scoped && len(p) != 6 {
						fail(w, 405, "method not allowed")
					} else {
						a.eligibleDomainsAPI(w, project, routeEnvironment)
					}
					return
				}
				var envProject string
				if a.store.DB.QueryRow("SELECT project_id FROM environments WHERE id=?", routeEnvironment).Scan(&envProject) != nil || envProject != project.ID || len(p) > 7 {
					fail(w, 404, "environment not found")
					return
				}
				routeProject = project.ID
				p = append([]string{p[0], "routes"}, p[6:]...)
			}
		}
		kind := p[1]
		if kind == "projects" && len(p) == 4 && p[3] == "icon" {
			a.projectIconAPI(w, r, x, p[2])
			return
		}
		var body []byte
		var archiveID, archiveName string
		if r.Method != "GET" && (kind == "projects" || kind == "workspaces" || kind == "apps" || kind == "routes") {
			if kind == "projects" && len(p) <= 3 && (r.Method == "POST" || r.Method == "PUT" || r.Method == "PATCH") &&
				strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
				var ok bool
				body, archiveID, archiveName, ok = a.stageProjectSource(w, r, x, p[2:])
				if !ok {
					return
				}
				defer func() {
					if archiveID != "" {
						os.Remove(a.sourceArchivePath(archiveID))
					}
				}()
			} else {
				var err error
				body, err = bufferMutationBody(w, r, mutationBodyLimit)
				if err != nil {
					fail(w, 400, "invalid JSON")
					return
				}
			}
			a.transferMu.Lock()
			defer a.transferMu.Unlock()
			if archiveID != "" {
				x = a.accessFor(requestSession(r.Context()))
			}
		}
		containers := kind == "containers"
		if containers {
			if r.Method != "GET" {
				fail(w, 405, "containers are detected and managed by their project")
				return
			}
			kind = "apps"
		}
		if kind != "workspaces" && kind != "projects" && kind != "apps" && kind != "routes" && kind != "deployments" && kind != "releases" {
			fail(w, 404, "not found")
			return
		}
		var old Record
		if len(p) > 2 {
			var e error
			old, e = a.store.Get(p[2])
			if e != nil || old.Kind != kind || !x.visible(old) {
				fail(w, 404, "not found")
				return
			}
			if routeEnvironment != "" {
				var environment string
				if a.store.DB.QueryRow("SELECT environment_id FROM environment_routes WHERE id=?", old.ID).Scan(&environment) != nil || environment != routeEnvironment {
					fail(w, 404, "route not found")
					return
				}
			}
		}
		if kind == "projects" && len(p) >= 4 && p[3] == "environments" {
			a.projectEnvironmentsAPI(w, r, x, old, p[4:])
			return
		}
		if kind == "releases" && len(p) == 4 && p[3] == "diagnosis" {
			a.deploymentDiagnosisAPI(w, r, x, uid, old)
			return
		}
		if kind == "releases" && len(p) == 4 && p[3] == "slowdown" {
			a.deploymentSlowdownAPI(w, r, x, old)
			return
		}
		if kind == "projects" && len(p) >= 4 && p[3] == "strategy" {
			a.projectStrategyAPI(w, r, x, old, p[4:])
			return
		}
		if kind == "projects" && len(p) >= 4 && p[3] == "previews" {
			if len(p) == 5 && p[4] == "protection" {
				a.protectionAPI(w, r, x, old, "", true)
				return
			}
			if r.Method == "GET" && len(p) == 4 {
				if !x.can(old, "project.view") {
					forbidden(w)
					return
				}
				items := []apiRecord{}
				for _, preview := range a.previews(old.ID) {
					if x.visible(preview) {
						items = append(items, x.publicRecord(preview))
					}
				}
				reply(w, 200, items)
				return
			}
			if r.Method == "DELETE" && len(p) == 5 {
				if !x.can(old, "deploy") {
					forbidden(w)
					return
				}
				preview, err := a.store.Get(p[4])
				if err != nil || preview.Kind != "previews" || preview.ProjectID != old.ID {
					fail(w, 404, "preview not found")
					return
				}
				if err = a.removePreview(preview); err != nil {
					fail(w, 500, err.Error())
					return
				}
				a.audit(r.Context(), uid, "preview.delete", preview.Name, scopeProject, old.ID, nil)
				reply(w, 200, map[string]bool{"deleted": true})
				return
			}
			fail(w, 405, "method not allowed")
			return
		}
		if len(p) == 4 && kind == "projects" && p[3] == "uptime" {
			if !x.productionAllows(old, "project.view") {
				forbidden(w)
				return
			}
			a.projectUptime(w, r, old)
			return
		}
		if kind == "projects" && len(p) >= 4 && p[3] == "cron" {
			if !x.productionAllows(old, "project.view") {
				forbidden(w)
				return
			}
			a.projectCronAPI(w, r, old, x, uid, p[4:])
			return
		}
		if len(p) == 4 && kind == "workspaces" && p[3] == "status-page" {
			a.workspaceStatusPage(w, r, old, x, uid)
			return
		}
		if len(p) >= 4 && kind == "workspaces" && p[3] == "notifications" {
			a.workspaceNotifications(w, r, old, x, p[4:])
			return
		}
		if len(p) == 4 && kind == "projects" && p[3] == "traffic" {
			if !x.can(old, "traffic.view") || !x.productionAllows(old, "traffic.view") {
				forbidden(w)
				return
			}
			a.projectTraffic(w, r, old)
			return
		}
		if len(p) == 4 && kind == "projects" && (p[3] == "sleep" || p[3] == "wake") && r.Method == "POST" {
			if !x.can(old, "deploy") || !x.productionAllows(old, "deploy") {
				forbidden(w)
				return
			}
			var err error
			if p[3] == "sleep" {
				err = a.sleepProject(old.ID, false)
			} else {
				err = a.wakeProject(r.Context(), old.ID)
			}
			if err != nil {
				if errors.Is(err, errStaticSleep) {
					fail(w, 400, err.Error())
					return
				}
				fail(w, 503, err.Error())
				return
			}
			workspace, project := x.scope(old)
			a.auditRecord(r.Context(), uid, p[3], old, workspace, project)
			current, _ := a.store.Get(old.ID)
			reply(w, 200, x.publicRecord(current))
			return
		}
		if len(p) == 4 && (kind == "projects" || kind == "apps") && (p[3] == "deploy" || p[3] == "redeploy") && r.Method == "POST" && !x.can(old, "deploy") {
			forbidden(w)
			return
		}
		if len(p) == 4 && kind == "projects" && (p[3] == "deploy" || p[3] == "redeploy") && r.Method == "POST" {
			if !x.productionAllows(old, "deploy") {
				forbidden(w)
				return
			}
			a.projectDeployAPI(w, r, old, uid, p[3])
			return
		}
		if containers && len(p) == 4 && p[3] == "logs" {
			if !x.can(old, "logs.view") {
				forbidden(w)
				return
			}
			a.containerLogs(w, r, old)
			return
		}
		if kind == "apps" && old.ReleaseID != "" && r.Method != "GET" && r.Method != "DELETE" {
			fail(w, 405, "detected containers are configured and deployed through their project")
			return
		}
		if len(p) == 4 && kind == "apps" && (p[3] == "deploy" || p[3] == "redeploy") && r.Method == "POST" {
			var options struct {
				NoCache      bool   `json:"no_cache"`
				DeploymentID string `json:"deployment_id"`
			}
			if e := json.NewDecoder(r.Body).Decode(&options); e != nil && e != io.EOF {
				fail(w, 400, "invalid deployment options")
				return
			}
			next := Record{NoCache: options.NoCache}
			if p[3] == "redeploy" {
				sourceID := options.DeploymentID
				if sourceID == "" {
					sourceID = old.Active
				}
				if sourceID == "" {
					fail(w, 409, "app has no active release")
					return
				}
				source, e := a.store.Get(sourceID)
				if e != nil || source.Kind != "deployments" || source.AppID != old.ID || source.Owner != old.Owner {
					fail(w, 404, "release not found")
					return
				}
				if source.Status != "running" && source.Status != "superseded" {
					fail(w, 409, "only successful releases can be redeployed")
					return
				}
				if e := releaseAvailable(source); e != nil {
					fail(w, 409, e.Error())
					return
				}
				next = Record{RedeployOf: source.ID, Image: source.Image, StaticDir: source.StaticDir, Commit: source.Commit, Pipeline: source.Pipeline}
			} else if _, e := a.projectSource(old); e != nil {
				fail(w, 400, e.Error())
				return
			}
			d, e := a.enqueueDeployment(old, next)
			if e != nil {
				fail(w, 500, e.Error())
				return
			}
			workspace, project := x.scope(old)
			a.auditRecord(r.Context(), uid, p[3], old, workspace, project)
			reply(w, 202, publicRecord(d))
			return
		}
		if r.Method == "GET" {
			if len(p) > 2 {
				result := x.publicRecord(old)
				if containers {
					result = a.containerRecord(old)
				}
				if old.Kind == "releases" && old.PreviewID == "" && (old.Status == "running" || old.Status == "superseded") {
					result.Redeployable = a.projectReleaseAvailable(old) == nil
				}
				if old.Kind == "deployments" && (old.Status == "running" || old.Status == "superseded") {
					result.Redeployable = releaseAvailable(old) == nil
				}
				reply(w, 200, result)
				return
			}
			out := []apiRecord{}
			for _, v := range a.store.List(kind, "") {
				if !x.visible(v) {
					continue
				}
				if routeEnvironment != "" {
					var environment string
					if v.ProjectID != routeProject || a.store.DB.QueryRow("SELECT environment_id FROM environment_routes WHERE id=?", v.ID).Scan(&environment) != nil || environment != routeEnvironment {
						continue
					}
				}
				if parent := r.URL.Query().Get("project_id"); parent != "" && v.ProjectID != parent {
					continue
				}
				if parent := r.URL.Query().Get("workspace_id"); parent != "" && v.WorkspaceID != parent {
					continue
				}
				if parent := r.URL.Query().Get("app_id"); parent != "" && v.AppID != parent {
					continue
				}
				if (kind == "deployments" || kind == "releases") && r.URL.Query().Get("logs") == "false" {
					v.Log = ""
				}
				result := x.publicRecord(v)
				if containers {
					result = a.containerRecord(v)
				}
				out = append(out, result)
			}
			reply(w, 200, out)
			return
		}
		if kind == "deployments" || kind == "releases" {
			fail(w, 405, "read only")
			return
		}
		if r.Method == "DELETE" && len(p) == 3 {
			if !x.can(old, map[string]string{"workspaces": "workspace.manage", "projects": "project.delete", "apps": "project.settings", "routes": "domains.manage"}[kind]) {
				forbidden(w)
				return
			}
			if old.Kind != "projects" {
				for _, k := range []string{"projects", "apps", "routes"} {
					for _, v := range a.store.List(k, old.Owner) {
						if v.Parent == old.ID || (k == "routes" && v.AppID == old.ID) {
							fail(w, 409, "delete children first")
							return
						}
					}
				}
			}
			if old.Kind == "apps" {
				for _, d := range a.store.List("deployments", old.Owner) {
					if d.AppID == old.ID && (d.Status == "queued" || d.Status == "building" || d.Status == "testing" || d.Status == "starting") {
						fail(w, 409, "wait for deployments to finish")
						return
					}
				}
				a.removeActive(old)
				for _, d := range a.store.List("deployments", "") {
					if d.Parent == old.ID {
						a.store.Delete(d)
					}
				}
			}
			if old.Kind == "workspaces" && len(listResources[recipeApp](a, "recipe_apps", old.ID)) > 0 {
				fail(w, 409, "delete workspace apps first")
				return
			}
			if old.Kind == "workspaces" && (len(listResources[Service](a, "services", old.ID)) > 0 || len(listResources[Volume](a, "volumes", old.ID)) > 0) {
				fail(w, 409, "delete workspace services and volumes first")
				return
			}
			if old.Kind == "workspaces" {
				var held bool
				if err := a.store.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM records WHERE kind='build_bots' AND parent=?)", old.ID).Scan(&held); err != nil {
					fail(w, 500, "Build Bot project state unavailable")
					return
				}
				if held {
					fail(w, 409, "delete workspace Build Bot projects first")
					return
				}
				if err := a.store.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM workload_placements WHERE workspace_id=? AND state!='released')", old.ID).Scan(&held); err != nil {
					fail(w, 500, "placement state unavailable")
					return
				}
				if held {
					fail(w, 409, "wait for agent workloads to stop")
					return
				}
				a.store.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM backup_destinations WHERE workspace_id=?) OR EXISTS (SELECT 1 FROM backup_runs WHERE workspace_id=?)", old.ID, old.ID).Scan(&held)
				if held {
					fail(w, 409, "delete workspace backups and backup destinations first")
					return
				}
			}
			workspace, project := x.scope(old)
			deleteRecord := a.store.Delete
			if old.Kind == "workspaces" {
				deleteRecord = func(ws Record) error {
					if _, err := a.store.DB.Exec("DELETE FROM github_connect_attempts WHERE workspace_id=?", ws.ID); err != nil {
						return err
					}
					if _, err := a.store.DB.Exec("DELETE FROM github_integrations WHERE workspace_id=?", ws.ID); err != nil {
						return err
					}
					if _, err := a.store.DB.Exec("DELETE FROM backup_targets WHERE workspace_id=?", ws.ID); err != nil {
						return err
					}
					return a.store.Delete(ws)
				}
			}
			if old.Kind == "projects" {
				deleteRecord = func(p Record) error { return a.deleteProject(r.Context(), uid, p) }
			}
			if old.Kind == "routes" {
				deleteRecord = func(route Record) error {
					return a.store.Tx(func(tx *store.Tx) error {
						if err := tx.Delete(route); err != nil {
							return err
						}
						return auditRouteRelease(r.Context(), tx, uid, route.Host, activityScope{kind: scopeProject, id: project, workspace: workspace})
					})
				}
			}
			if err := deleteRecord(old); err != nil {
				if errors.Is(err, errProjectDeploying) {
					fail(w, 409, err.Error())
				} else {
					fail(w, 500, "delete failed")
				}
				return
			}
			if old.Kind != "projects" {
				a.auditRecord(r.Context(), uid, "delete", old, workspace, project)
			}
			if old.Kind == "projects" || old.Kind == "routes" {
				a.publishDomains(workspace)
			}
			if old.Kind == "workspaces" || old.Kind == "projects" {
				a.removeScopeAccess(strings.TrimSuffix(old.Kind, "s"), old.ID)
			}
			if old.Kind == "projects" {
				a.refreshTLSCertificates()
				for _, preview := range a.previews(old.ID) {
					if err := a.removePreview(preview); err != nil {
						fail(w, 500, err.Error())
						return
					}
				}
				a.detachProjectServices(old.ID)
				lock := projectBuildLock(old.ID)
				lock.Lock()
				removeProjectBuilders(old.ID, "", nil)
				lock.Unlock()
				network := "startship-" + old.ID
				if self := selfContainer(); self != "" {
					command("", nil, "docker", "network", "disconnect", network, self)
				}
				command("", nil, "docker", "network", "rm", network)
			}
			a.refresh()
			reply(w, 200, map[string]bool{"ok": true})
			return
		}
		if r.Method != "POST" && r.Method != "PUT" && r.Method != "PATCH" {
			fail(w, 405, "method not allowed")
			return
		}
		v := old
		fields := map[string]json.RawMessage{}
		var err error
		if kind == "projects" {
			fields, err = projectMutationFields(body)
		} else {
			err = json.Unmarshal(body, &fields)
		}
		if err != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		for field := range fields {
			if strings.EqualFold(field, "project_icon") {
				fail(w, 400, "use the project icon API to configure an icon")
				return
			}
			if strings.EqualFold(field, "build_bot") || strings.EqualFold(field, "build_result") {
				fail(w, 400, "use the Build Bot API to configure CI projects")
				return
			}
			if strings.EqualFold(field, "source_archive") || strings.EqualFold(field, "source_archive_id") {
				fail(w, 400, "upload a ZIP file to set the project archive")
				return
			}
			if (field != "github" && strings.EqualFold(field, "github")) ||
				(field != "webhook_filters" && strings.EqualFold(field, "webhook_filters")) {
				fail(w, 400, "use lower-case project field names")
				return
			}
			if kind == "projects" && projectFieldPermissions[field] == "" {
				fail(w, 400, "unknown or non-writable project field")
				return
			}
		}
		if _, ok := fields["pipeline"]; ok {
			v.Pipeline = nil
		}
		if _, ok := fields["github"]; ok {
			v.GitHub = nil
		}
		if _, ok := fields["webhook_filters"]; ok {
			v.WebhookFilters = nil
		}
		if json.Unmarshal(body, &v) != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		if routeProject != "" && old.ID == "" {
			if v.ProjectID != "" && v.ProjectID != routeProject {
				fail(w, 400, "route project does not match the environment")
				return
			}
			v.ProjectID = routeProject
		}
		if archiveID != "" {
			fields["source_archive"] = nil
		}
		if old.ID != "" && (v.WorkspaceID != old.WorkspaceID || v.ProjectID != old.ProjectID) {
			fail(w, 400, "records cannot be moved to another workspace or project")
			return
		}
		if old.ID != "" && !x.canUpdate(old, fields) {
			forbidden(w)
			return
		}
		if old.ID == "" && kind == "workspaces" && !x.platform("workspaces.create") {
			forbidden(w)
			return
		}
		v.Kind = kind
		v.Owner = old.Owner
		if old.ID == "" {
			v.Owner = uid
		}
		v.Name = strings.TrimSpace(v.Name)
		if v.Name == "" && kind != "routes" {
			fail(w, 400, "name is required")
			return
		}
		if old.ID == "" {
			v.ID = randomID()
			v.Created = time.Now().UTC()
			v.Active = ""
			v.WebhookSecret = ""
		} else {
			v.ID = old.ID
			v.Created = old.Created
			v.Active = old.Active
			v.WebhookSecret = old.WebhookSecret
		}
		switch kind {
		case "projects":
			if v.PreviewNamespace != "" {
				var valid bool
				v.PreviewNamespace, valid = canonicalHostname(v.PreviewNamespace)
				if !valid || len(v.PreviewNamespace) > 235 {
					fail(w, 400, "enter a valid preview namespace like previews.example.com")
					return
				}
			}
			if e := validateWebhookFilters(v.WebhookFilters); e != nil {
				fail(w, 400, e.Error())
				return
			}
			if archiveID != "" {
				v.GitHub, v.GitURL, v.GitToken, v.Branch, v.WebhookSecret = nil, "", "", "", ""
				v.AutoDeploy, v.Previews = false, false
			} else if v.GitURL != "" || v.GitHub != nil {
				v.SourceArchiveID, v.SourceArchive = "", ""
			}
			if _, changed := fields["github"]; changed && v.GitHub != nil {
				if e := a.selectGitHubSource(r.Context(), &v, x); e != nil {
					fail(w, 400, e.Error())
					return
				}
			}
			if v.GitHub != nil {
				v.GitURL, v.GitToken = githubCloneURL(v.GitHub.Repository), ""
			} else if old.GitHub != nil && archiveID == "" {
				if _, changed := fields["git_url"]; !changed {
					fail(w, 400, "provide a Git URL when changing to a manual source")
					return
				}
			}
			v.Sleeping = old.Sleeping
			v.UptimeSince = old.UptimeSince
			if v.SleepAfter < 0 || v.SleepAfter > 10080 {
				fail(w, 400, "sleep_after must be between 0 and 10080 minutes")
				return
			}
			if v.SleepAfter > 0 && a.staticProject(old) {
				fail(w, 400, errStaticSleep.Error())
				return
			}
			if v.Pipeline != nil {
				if err := v.Pipeline.Validate(); err != nil {
					fail(w, 400, err.Error())
					return
				}
				if old.Pipeline == nil || old.Pipeline.Build.Engine != v.Pipeline.Build.Engine {
					if reason := engineUnavailable(v.Pipeline.Build.Engine); reason != "" {
						fail(w, 400, reason)
						return
					}
				}
			}
			if v.BuildType == "custom" && v.Pipeline == nil {
				fail(w, 400, "custom requires a pipeline")
				return
			}
			v.Parent = v.WorkspaceID
			if v.RootDir == "" {
				v.RootDir = "."
			}
			if v.BuildType == "" {
				v.BuildType = "auto"
			}
			if !safeRoot(v.RootDir) || v.Port < 0 || v.Port > 65535 || !detect.ValidBuildType(v.BuildType) {
				fail(w, 400, "invalid project configuration")
				return
			}
			if v.GitURL != "" {
				if e := a.validateGitSource(v.GitURL, false); e != nil {
					fail(w, 400, e.Error())
					return
				}
				if v.Branch == "" {
					v.Branch = "main"
				}
				if v.WebhookSecret == "" {
					v.WebhookSecret = randomID()
				}
			} else if old.GitURL != "" && archiveID == "" {
				fail(w, 400, "project source cannot be empty")
				return
			}
		case "apps":
			v.Parent = v.ProjectID
			if v.GitURL != "" || v.GitToken != "" || v.Branch != "" || v.GitHub != nil {
				fail(w, 400, "source is configured on the project, not on individual apps")
				return
			}
			if _, e := a.projectSource(v); e != nil {
				fail(w, 400, e.Error())
				return
			}
			if v.RootDir == "" {
				v.RootDir = "."
			}
			if v.BuildType == "" {
				v.BuildType = "auto"
			}
			if v.Port == 0 {
				v.Port = 8080
			}
			if !safeRoot(v.RootDir) || v.Port < 1 || v.Port > 65535 || !detect.ValidBuildType(v.BuildType) {
				fail(w, 400, "invalid app configuration")
				return
			}
		case "routes":
			a.certMu.Lock()
			defer a.certMu.Unlock()
			v.Parent = v.ProjectID
			if v.Port < 0 || v.Port > 65535 {
				fail(w, 400, "container port must be between 1 and 65535, or 0 for the detected port")
				return
			}
			if v.ContainerID != "" {
				v.AppID = v.ContainerID
			}
			v.ContainerID = ""
			var valid bool
			v.Host, valid = canonicalHostname(v.Host)
			if !valid {
				fail(w, 400, "enter a hostname like app.example.com")
				return
			}
			if v.CertificateID != "" {
				c, err := a.certificate(v.CertificateID)
				if err != nil || c.WorkspaceID != projectWorkspace(x.project(v.ProjectID)) || !c.covers(v.Host) {
					fail(w, 400, "certificate must belong to the workspace and cover the route host")
					return
				}
			}
			v.PathPrefix = routing.NormalizePrefix(v.PathPrefix)
			if v.AppID == "" && v.RootDir != "" && old.ID == "" && routeEnvironment == "" {
				project := x.project(v.ProjectID)
				if project.ID == "" || !safeRoot(v.RootDir) {
					fail(w, 400, "invalid project or route root")
					return
				}
				if !x.recordEnvironmentAllows(project, project.ID, "domains.manage") {
					forbidden(w)
					return
				}
				v.EnvironmentID = ""
				break
			}
			app, e := a.store.Get(v.AppID)
			if e != nil || app.Kind != "apps" || app.ProjectID != v.ProjectID || v.Host == "" || !strings.HasPrefix(v.PathPrefix, "/") {
				fail(w, 400, "invalid route")
				return
			}
			if app.BuildType == "compose" && (app.Port == 0 || v.Port != 0 && v.Port != app.Port) {
				fail(w, 400, "routes must use the configured Compose ingress service and port")
				return
			}
			v.EnvironmentID = app.EnvironmentID
			if old.EnvironmentID != "" && a.productionEnvironment(old.ProjectID) == old.EnvironmentID {
				old.EnvironmentID = ""
			}
			if old.ID != "" && old.EnvironmentID != v.EnvironmentID {
				fail(w, 400, "a route cannot move between environments")
				return
			}
			if !x.recordEnvironmentAllows(app, v.ProjectID, "domains.manage") {
				forbidden(w)
				return
			}
		}
		if kind != "workspaces" {
			parent, e := a.store.Get(v.Parent)
			expected := "workspaces"
			if kind == "apps" || kind == "routes" {
				expected = "projects"
			}
			if e != nil || parent.Kind != expected || !x.visible(parent) {
				fail(w, 400, "invalid parent")
				return
			}
			create := map[string]string{"projects": "projects.create", "apps": "project.settings", "routes": "domains.manage"}[kind]
			if old.ID == "" && !x.can(parent, create) {
				forbidden(w)
				return
			}
			if kind == "apps" && !x.recordEnvironmentAllows(v, parent.ID, "project.settings") {
				forbidden(w)
				return
			}
			v.Owner = parent.Owner
		}
		if archiveID != "" {
			v.SourceArchiveID, v.SourceArchive = archiveID, archiveName
		}
		save := a.store.Save
		if kind == "routes" {
			save = func(route Record) error {
				return a.store.Tx(func(tx *store.Tx) error {
					environment := routeEnvironment
					if environment == "" {
						environment = route.EnvironmentID
					}
					return a.saveEnvironmentRoute(r.Context(), tx, uid, route, environment, x.admin)
				})
			}
		}
		if kind == "projects" {
			updateUptime := old.ID != "" && old.UptimeMonitoring != v.UptimeMonitoring
			if updateUptime {
				v.UptimeSince = time.Now().UnixMilli()
			}
			save = func(p Record) error { return a.saveProject(r.Context(), uid, p, old.ID == "", updateUptime) }
		}
		if e := save(v); e != nil {
			reportDomainError(w, e, "save failed")
			return
		}
		archiveID = ""
		if kind == "projects" && old.ID != "" && projectSourceIdentityChanged(old, v) {
			a.clearProjectGitHubPush(v.ID)
		}
		if kind == "projects" && !v.Previews {
			for _, preview := range a.previews(v.ID) {
				if err := a.removePreview(preview); err != nil {
					fail(w, 500, err.Error())
					return
				}
			}
		}
		if kind == "workspaces" && old.ID == "" {
			if tx, e := a.store.DB.Begin(); e == nil {
				a.grant(tx, uid, "administrator", scopeWorkspace, v.ID, uid)
				tx.Commit()
			}
		}
		verb := "update"
		if old.ID == "" {
			verb = "create"
		}
		workspace, project := x.scope(v)
		if kind != "projects" {
			a.auditRecord(r.Context(), uid, verb, v, workspace, project)
		}
		if kind == "routes" {
			a.publishDomains(workspace)
		}
		a.refresh()
		reply(w, 200, a.accessFor(requestSession(r.Context())).publicRecord(v))
	})
}
func verifySignature(secret string, body []byte, signature string) bool {
	if !strings.HasPrefix(signature, "sha256=") {
		return false
	}
	got, e := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if e != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}
func (a *Server) webhook(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != "POST" {
		fail(w, 405, "method not allowed")
		return
	}
	project, e := a.store.Get(id)
	if e != nil || (project.Kind != "projects" && project.Kind != buildBotProjectKind) {
		fail(w, 404, "not found")
		return
	}
	limit := int64(mutationBodyLimit)
	if project.Kind == buildBotProjectKind {
		limit *= 2
	}
	body, e := readMutationBody(w, r, limit)
	if e != nil || project.WebhookSecret == "" || !verifySignature(project.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		fail(w, 401, "invalid signature")
		return
	}
	kind, delivery := r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
	buildBot := project.Kind == buildBotProjectKind
	if buildBot && kind == "ping" {
		reply(w, 200, map[string]bool{"ok": true})
		return
	}
	var event githubWebhookEvent
	if buildBot && (delivery == "" || len(delivery) > 128) {
		fail(w, 400, "invalid GitHub delivery")
		return
	}
	if json.Unmarshal(body, &event) != nil {
		if buildBot {
			fail(w, 400, "invalid GitHub delivery")
			return
		}
		fail(w, 400, "invalid JSON")
		return
	}
	status, result := a.dispatchProjectWebhook(r.Context(), project, kind, delivery, event)
	reply(w, status, result)
}

func (a *Server) dispatchProjectWebhook(ctx context.Context, verified Record, kind, delivery string, event githubWebhookEvent) (int, any) {
	a.transferMu.Lock()
	defer a.transferMu.Unlock()
	project, err := a.store.Get(verified.ID)
	if err != nil || project.Kind != verified.Kind {
		return 404, map[string]string{"error": "not found"}
	}
	if project.WebhookSecret != verified.WebhookSecret {
		return 401, map[string]string{"error": "invalid signature"}
	}
	if project.Kind == buildBotProjectKind {
		return a.dispatchBuildBotWebhook(project, kind, delivery, event)
	}
	return a.handleGitHubEventWithSource(ctx, project, kind, event, delivery, "webhook")
}

func (a *Server) handleGitHubEvent(ctx context.Context, project Record, kind string, event githubWebhookEvent, delivery string) (int, any) {
	return a.handleGitHubEventWithSource(ctx, project, kind, event, delivery, "webhook")
}

func (a *Server) handleGitHubEventWithSource(ctx context.Context, project Record, kind string, event githubWebhookEvent, delivery, source string) (int, any) {
	branch := strings.TrimPrefix(event.Ref, "refs/heads/")
	remove := kind == "push" && event.Deleted
	if kind == "delete" && event.RefType == "branch" {
		branch, remove = event.Ref, true
	}
	if kind == "pull_request" && event.Action == "closed" {
		branch, remove = event.PullRequest.Head.Ref, true
	}
	recordPush := func(outcome, reasonCode, summary, detail, deploymentID string, count int) {
		if kind != "push" {
			return
		}
		recordedBranch := ""
		if strings.HasPrefix(event.Ref, "refs/heads/") {
			recordedBranch = branch
		}
		a.recordProjectGitHubPush(project.ID, projectGitHubPush{
			Source:           source,
			DeliveryID:       delivery,
			Ref:              event.Ref,
			Branch:           recordedBranch,
			CommitSHA:        event.After,
			Outcome:          outcome,
			ReasonCode:       reasonCode,
			Summary:          summary,
			Detail:           detail,
			DeploymentID:     deploymentID,
			DeploymentsCount: count,
		})
	}
	productionBranch, productionEnabled := project.Branch, true
	productionRefKind, productionState := "", "enabled"
	var matching []store.Environment
	var disabledBranchEnv string
	err := a.store.Tx(func(tx *store.Tx) error {
		envs, err := tx.EnvironmentsForProject(project.ID)
		if err != nil {
			return err
		}
		for _, env := range envs {
			ref := project.Branch
			if env.SourceRef != nil {
				ref = *env.SourceRef
			}
			if env.Production {
				productionBranch = ref
				productionRefKind, productionState = env.RefKind, env.State
				productionEnabled = env.State == "enabled" && env.RefKind != "tag"
			}
			if !env.Production && env.Kind == "persistent" && env.RefKind != "tag" && env.State == "enabled" && env.AutoDeploy && ref == branch {
				matching = append(matching, env)
			} else if !env.Production && env.Kind == "persistent" && env.RefKind != "tag" && ref == branch && disabledBranchEnv == "" {
				disabledBranchEnv = env.Name
			}
		}
		return nil
	})
	if err != nil {
		recordPush("failed", "environment_lookup_failed", "Could not evaluate deployment environments", "Startship could not read this project's deployment environments when the push arrived.", "", 0)
		return 500, map[string]string{"error": "could not read deployment environments"}
	}
	isPush := kind == "push" && !remove && strings.HasPrefix(event.Ref, "refs/heads/")
	if isPush && len(matching) > 0 {
		releases := []apiRecord{}
		var firstReleaseID string
		var lastRejection pushFilterDecision
		if productionEnabled && project.AutoDeploy && productionBranch == branch {
			matching = append(matching, store.Environment{})
		}
		for _, env := range matching {
			dec := a.evaluateDeclarativePush(project, env.ID, branch, event)
			if !dec.Allowed {
				lastRejection = dec
				continue
			}
			release, err := a.enqueueProjectWith(ctx, project, Record{EnvironmentID: env.ID, Commit: event.After},
				projectDispatch{trigger: "webhook", delivery: delivery})
			if err != nil {
				recordPush("failed", "enqueue_failed", "Deployment could not be queued", err.Error(), "", 0)
				return 409, map[string]string{"error": err.Error()}
			}
			if firstReleaseID == "" {
				firstReleaseID = release.ID
			}
			releases = append(releases, publicRecord(release))
		}
		if len(releases) == 0 {
			recordPush("skipped", lastRejection.ReasonCode, lastRejection.Summary, lastRejection.Detail, "", 0)
			return 200, map[string]bool{"ignored": true}
		}
		summary := "Queued deployment"
		if len(releases) > 1 {
			summary = fmt.Sprintf("Queued %d deployments", len(releases))
		}
		detail := fmt.Sprintf("Pushed to %q and matched %d auto-deploy %s.", branch, len(releases), map[bool]string{true: "environment", false: "environments"}[len(releases) == 1])
		recordPush("queued", "queued", summary, detail, firstReleaseID, len(releases))
		return 202, map[string]any{"deployments": releases}
	}
	if project.Previews && branch != "" && branch != productionBranch && (kind == "push" && strings.HasPrefix(event.Ref, "refs/heads/") || (kind == "pull_request" || kind == "delete") && remove) {
		if remove {
			for _, preview := range a.previews(project.ID) {
				if preview.Branch == branch {
					if err := a.removePreview(preview); err != nil {
						recordPush("failed", "preview_delete_failed", "Could not remove preview", err.Error(), "", 0)
						return 500, map[string]string{"error": err.Error()}
					}
					a.audit(ctx, "", "preview.delete", preview.Name, scopeProject, project.ID, nil)
				}
			}
			recordPush("deleted", "preview_deleted", "Branch deleted; preview removed", fmt.Sprintf("Branch %q was deleted, so matching preview deployments were removed.", branch), "", 0)
			return 200, map[string]bool{"deleted": true}
		}
		if project.AutoDeploy {
			dec := evaluateWebhookPush(project.WebhookFilters, branch, event)
			if !dec.Allowed {
				recordPush("skipped", dec.ReasonCode, dec.Summary, dec.Detail, "", 0)
				return 200, map[string]bool{"ignored": true}
			}
			preview, err := a.previewForBranch(project, branch)
			if err != nil {
				recordPush("failed", "preview_create_failed", "Could not create preview", err.Error(), "", 0)
				return 500, map[string]string{"error": err.Error()}
			}
			project.Branch = branch
			d, err := a.enqueueProjectWith(ctx, project, Record{PreviewID: preview.ID, Commit: event.After},
				projectDispatch{trigger: "preview", delivery: delivery})
			if err != nil {
				recordPush("failed", "enqueue_failed", "Preview deployment could not be queued", err.Error(), "", 0)
				return 409, map[string]string{"error": err.Error()}
			}
			recordPush("queued", "queued", "Queued preview deployment", fmt.Sprintf("Pushed to %q and queued a preview deployment.", branch), d.ID, 1)
			return 202, publicRecord(d)
		}
	}
	if !strings.HasPrefix(event.Ref, "refs/heads/") {
		recordPush("skipped", "non_branch_ref", "Skipped non-branch push", fmt.Sprintf("Ref %q is not a branch under refs/heads/.", event.Ref), "", 0)
		return 200, map[string]bool{"ignored": true}
	}
	if remove {
		recordPush("deleted", "branch_deleted", "Branch deleted", fmt.Sprintf("Branch %q deletion events do not queue deployments.", branch), "", 0)
		return 200, map[string]bool{"ignored": true}
	}
	if !isPush {
		return 200, map[string]bool{"ignored": true}
	}
	if branch != productionBranch {
		if project.Previews && !project.AutoDeploy {
			recordPush("skipped", "auto_deploy_disabled", "Skipped: automatic deployments off", fmt.Sprintf("Pushed to %q, which would deploy a preview, but automatic deployments are disabled.", branch), "", 0)
		} else {
			detail := fmt.Sprintf("Pushed to %q, but production tracks %q.", branch, productionBranch)
			if disabledBranchEnv != "" {
				detail = fmt.Sprintf("Pushed to %q; production tracks %q and environment %q has automatic deployments off or disabled.", branch, productionBranch, disabledBranchEnv)
			}
			recordPush("skipped", "branch_mismatch", "Skipped: branch mismatch", detail, "", 0)
		}
		return 200, map[string]bool{"ignored": true}
	}
	if !productionEnabled {
		if productionRefKind == "tag" {
			recordPush("skipped", "production_pinned_tag", "Skipped: production pinned to tag", "Production deploys from a Git tag rather than branch pushes.", "", 0)
		} else {
			recordPush("skipped", "production_disabled", "Skipped: production disabled", fmt.Sprintf("The production environment is %s.", productionState), "", 0)
		}
		return 200, map[string]bool{"ignored": true}
	}
	if !project.AutoDeploy {
		recordPush("skipped", "auto_deploy_disabled", "Skipped: automatic deployments off", fmt.Sprintf("Pushed to tracked branch %q, but automatic deployments are disabled for this project.", branch), "", 0)
		return 200, map[string]bool{"ignored": true}
	}
	dec := a.evaluateDeclarativePush(project, "", branch, event)
	if !dec.Allowed {
		recordPush("skipped", dec.ReasonCode, dec.Summary, dec.Detail, "", 0)
		return 200, map[string]bool{"ignored": true}
	}
	d, err := a.enqueueProjectWith(ctx, project, Record{Commit: event.After},
		projectDispatch{trigger: "webhook", delivery: delivery})
	if err != nil {
		recordPush("failed", "enqueue_failed", "Deployment could not be queued", err.Error(), "", 0)
		return 409, map[string]string{"error": err.Error()}
	}
	recordPush("queued", "queued", "Queued production deployment", fmt.Sprintf("Pushed to tracked branch %q and queued a deployment.", branch), d.ID, 1)
	return 202, publicRecord(d)
}
func safeRoot(root string) bool {
	return !filepath.IsAbs(root) && root != ".." && !strings.HasPrefix(filepath.Clean(root), ".."+string(filepath.Separator))
}
