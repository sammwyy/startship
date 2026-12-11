package server

import (
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/store"
	"golang.org/x/crypto/bcrypt"
)

type protectionView struct {
	Mode                  string   `json:"mode"`
	Version               string   `json:"version"`
	PasswordConfigured    bool     `json:"password_configured"`
	BypassTokenConfigured bool     `json:"bypass_token_configured"`
	PublicPaths           []string `json:"public_paths"`
	Editable              bool     `json:"editable"`
}

type protectionPatch struct {
	Mode        *string   `json:"mode"`
	Version     *string   `json:"version"`
	Password    *string   `json:"password"`
	BypassToken *string   `json:"bypass_token"`
	PublicPaths *[]string `json:"public_paths"`
}

func (a *Server) protectionAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, envID string, previews bool) {
	if !x.can(project, "project.view") {
		forbidden(w)
		return
	}
	put := r.Method == http.MethodPut
	if !put && r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	editable := x.can(project, "environments.manage")
	if put && !editable {
		forbidden(w)
		return
	}
	var patch protectionPatch
	if put && decode(w, r, &patch) != nil {
		fail(w, 400, "invalid deployment protection settings")
		return
	}
	var hash []byte
	if patch.Password != nil && *patch.Password != "" {
		if len(*patch.Password) < 8 || len(*patch.Password) > 72 {
			fail(w, 400, "password must be between 8 and 72 bytes")
			return
		}
		var err error
		hash, err = bcrypt.GenerateFromPassword([]byte(*patch.Password), bcrypt.DefaultCost)
		if err != nil {
			fail(w, 500, "could not hash password")
			return
		}
	}
	scope := activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}
	var cfg store.Protection
	var bad error
	err := a.store.Tx(func(tx *store.Tx) error {
		if !previews {
			env, err := tx.GetEnvironment(project.ID, envID)
			if err != nil {
				return err
			}
			if env.Kind != "persistent" || env.State == "archived" || !x.environmentAllows(tx, project, env.ID, "project.view") {
				return sql.ErrNoRows
			}
			envID = env.ID
			editable = editable && x.environmentAllows(tx, project, envID, "environments.manage")
		}
		var err error
		cfg, err = store.ReadProtection(tx, project.ID, envID)
		if err != nil || !put {
			return err
		}
		if !editable {
			return errEnvironmentDenied
		}
		if patch.Version != nil && *patch.Version != cfg.Version {
			return store.ErrConflict
		}
		if patch.Password != nil {
			cfg.PasswordHash = string(hash)
		}
		if patch.BypassToken != nil {
			cfg.BypassHash = ""
			if *patch.BypassToken != "" {
				if len(*patch.BypassToken) < 16 || len(*patch.BypassToken) > 256 || strings.ContainsAny(*patch.BypassToken, " \t\r\n") {
					bad = errors.New("bypass token must be 16 to 256 bytes with no whitespace")
					return bad
				}
				cfg.BypassHash = digestToken(*patch.BypassToken)
			}
		}
		if patch.Mode != nil {
			cfg.Mode = *patch.Mode
		}
		switch cfg.Mode {
		case "off", "login":
			cfg.PasswordHash = ""
			if cfg.Mode == "login" && a.protectionDashboard() == "" {
				bad = errors.New("Startship Login requires STARTSHIP_PROTECTION_DASHBOARD_URL or a dashboard domain")
			}
		case "password":
			if cfg.PasswordHash == "" {
				bad = errors.New("password mode requires a password")
			}
		default:
			bad = errors.New("mode must be off, password, or login")
		}
		if bad == nil && patch.PublicPaths != nil {
			cfg.PublicPaths, bad = protectionPaths(*patch.PublicPaths)
		}
		if bad != nil {
			return bad
		}
		cfg.Version = randomID()
		if err := tx.SetProtection(project.ID, envID, cfg); err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), x.uid, "deployment.protection.update", envID, "system", scope, map[string]string{"mode": cfg.Mode})
	})
	if !environmentWriteResult(w, err, bad) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if put {
		a.publishActivity(x.uid, scope)
		a.live.publish(liveEvent{changeKey: "deployment_protection:" + project.ID})
	}
	reply(w, 200, protectionView{cfg.Mode, cfg.Version, cfg.PasswordHash != "", cfg.BypassHash != "", cfg.PublicPaths, editable})
}

func protectionPaths(paths []string) ([]string, error) {
	out := []string{}
	if len(paths) > 100 {
		return nil, errors.New("no more than 100 public paths are allowed")
	}
	for _, value := range paths {
		value = strings.TrimSpace(value)
		p := strings.TrimSuffix(value, "/*")
		if p == "" || !strings.HasPrefix(p, "/") || path.Clean(p) != p || len(value) > 512 || strings.ContainsAny(p, "*?#\\% \t\r\n") {
			return nil, errors.New("public paths must be absolute paths or end in /* (for example, /api/webhooks/*)")
		}
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out, nil
}

func (a *Server) protectionDashboard() string {
	raw := strings.TrimSpace(os.Getenv("STARTSHIP_PROTECTION_DASHBOARD_URL"))
	dashboard := a.currentDashboardDomain()
	if raw == "" && dashboard != "" {
		host, ok := canonicalHostname(dashboard)
		if !ok {
			return ""
		}
		if a.https || a.hasUsableDashboardCertificate(host) {
			if port := a.publicRouter().HTTPSPort(); port != "" && port != "443" {
				host = net.JoinHostPort(host, port)
			}
			raw = "https://" + host
		} else {
			_, port, _ := net.SplitHostPort(os.Getenv("STARTSHIP_HTTP_ADDR"))
			if port != "" && port != "80" {
				host = net.JoinHostPort(host, port)
			}
			raw = "http://" + host
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (a *Server) protectionAccess(scope router.ProtectionScope, session string) bool {
	if session == "" {
		return false
	}
	var uid string
	if err := a.store.DB.QueryRow(`SELECT u.id FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.id=? AND s.expires>? AND s.refresh_digest IS NOT NULL AND u.must_change_password=0`, session, time.Now().Unix()).Scan(&uid); err != nil {
		return false
	}
	project, err := a.store.Get(scope.Project)
	if err != nil || project.Kind != "projects" {
		return false
	}
	x := a.access(uid)
	return x.can(project, "project.view") && x.environmentAllows(a.store.DB, project, scope.Environment, "project.view")
}

func (a *Server) protectionLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	s := a.authenticate(r)
	if s.local || s.token != nil || s.sessionID == "" {
		fail(w, 401, "Sign in to Startship to access this deployment.")
		return
	}
	destination, ok := a.publicRouter().ProtectionLogin(r.URL.Query().Get("state"), s.sessionID)
	if !ok {
		fail(w, 403, "This sign-in request expired or your account does not have access to the deployment.")
		return
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}
