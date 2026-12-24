package server

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/setup"
	"golang.org/x/crypto/bcrypt"
)

type setupInput struct {
	Token         string     `json:"token"`
	Username      string     `json:"username"`
	DisplayName   string     `json:"display_name"`
	Email         string     `json:"email"`
	Password      string     `json:"password"`
	WorkspaceName string     `json:"workspace_name"`
	Mode          setup.Mode `json:"mode"`
	EnforceTOTP   bool       `json:"enforce_totp"`
}

func (a *Server) setupAPI(w http.ResponseWriter, r *http.Request, path []string) {
	w.Header().Set("Cache-Control", "no-store")
	if len(path) != 0 {
		switch strings.Join(path, "/") {
		case "token", "token/regenerate":
			a.setupTokenAPI(w, r, path)
		case "verify":
			a.verifySetupAPI(w, r)
		default:
			fail(w, 404, "not found")
		}
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		fail(w, 405, "method not allowed")
		return
	}
	var input setupInput
	var invalidJSON bool
	if r.Method == http.MethodPost {
		invalidJSON = decode(w, r, &input) != nil
	}
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	var n int
	if err := a.store.DB.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil {
		fail(w, 500, "setup unavailable")
		return
	}
	if r.Method == http.MethodGet {
		reply(w, 200, map[string]bool{"required": n == 0, "completed": a.setupComplete(), "token_required": n == 0 && a.setupToken != ""})
		return
	}
	if n != 0 {
		fail(w, 409, "already configured")
		return
	}
	if invalidJSON {
		fail(w, 400, "invalid JSON")
		return
	}
	if a.setupToken != "" && !localRequest(r) && !a.validSetupToken(input.Token) {
		fail(w, 401, "invalid setup code")
		return
	}
	a.completeSetup(w, r, input)
}

// completeSetup must be called with setupMu held.
func (a *Server) completeSetup(w http.ResponseWriter, r *http.Request, input setupInput) {
	profile := accountProfile{
		Username: strings.TrimSpace(input.Username), DisplayName: strings.TrimSpace(input.DisplayName), Email: strings.TrimSpace(input.Email),
	}
	switch {
	case len(profile.Username) < 1 || len(profile.Username) > 100:
		fail(w, 400, "username must be between 1 and 100 bytes")
		return
	case len(profile.DisplayName) > 100:
		fail(w, 400, "display name must be at most 100 bytes")
		return
	case !validAccountEmail(profile.Email):
		fail(w, 400, "invalid email address")
		return
	case len(input.Password) < 8 || len(input.Password) > 72:
		fail(w, 400, "password must be between 8 and 72 bytes")
		return
	case input.Mode != "" && input.Mode != setup.ModeSolo && input.Mode != setup.ModeTeam:
		fail(w, 400, "mode must be solo or team")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		fail(w, 500, "setup failed")
		return
	}
	a.store.Lock()
	defer a.store.Unlock()
	tx, err := a.store.DB.Begin()
	if err != nil {
		fail(w, 500, "setup failed")
		return
	}
	defer tx.Rollback()
	// Another daemon can be sharing this database, so claim setup before creating an account.
	if _, err := tx.Exec("LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		fail(w, 500, "setup failed")
		return
	}
	var hasUsers bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM users)").Scan(&hasUsers); err != nil {
		fail(w, 500, "setup failed")
		return
	}
	if hasUsers {
		fail(w, 409, "already configured")
		return
	}
	id, ws, err := a.insertUserTx(tx, profile, string(hash), false, true, strings.TrimSpace(input.WorkspaceName))
	if err == nil && (input.Mode != "" || input.EnforceTOTP) {
		p := platformPoliciesFrom(tx)
		if input.Mode != "" {
			preset := setup.RecommendPolicies(input.Mode)
			p.GitSource = GitSourcePolicy{AllowLocal: preset.AllowLocalGit, AllowPrivateNetwork: preset.AllowPrivateGit}
			p.Domains = DomainPlatformPolicy{
				RequireDNSVerification: preset.RequireDNSVerification, RestrictProjectDomains: preset.RestrictProjectDomains, AdminBypass: preset.AdminBypass,
			}
		}
		if input.EnforceTOTP {
			p.Security.RequireTOTP = true
		}
		var b []byte
		if b, err = json.Marshal(p); err == nil {
			_, err = tx.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", platformPoliciesSettingKey, string(b))
		}
	}
	if err == nil {
		_, err = tx.Exec(markSetupCompleteSQL, nowStamp())
	}
	var session newLoginSession
	if err == nil {
		session, err = createLoginSession(tx, r, id, string(hash))
	}
	if err != nil || tx.Commit() != nil {
		fail(w, 500, "setup failed")
		return
	}
	a.setupToken = ""
	a.store.Notify(ws)
	a.finishLogin(w, r, id, session)
	reply(w, 201, map[string]string{"id": id, "workspace_id": ws.ID, "workspace_name": ws.Name})
}

func (a *Server) setupTokenAPI(w http.ResponseWriter, r *http.Request, path []string) {
	if !localRequest(r) {
		fail(w, 403, "setup token is only available locally")
		return
	}
	if r.Method != http.MethodPost && (r.Method != http.MethodGet || len(path) != 1) {
		allow := "POST"
		if len(path) == 1 {
			allow = "GET, POST"
		}
		w.Header().Set("Allow", allow)
		fail(w, 405, "method not allowed")
		return
	}
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	var hasUsers bool
	if err := a.store.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM users)").Scan(&hasUsers); err != nil {
		fail(w, 500, "setup unavailable")
		return
	}
	if hasUsers || a.setupComplete() || a.setupToken == "" {
		fail(w, 409, "setup is already complete")
		return
	}
	if r.Method == http.MethodPost {
		if err := a.rotateSetupToken(); err != nil {
			fail(w, 500, "could not regenerate setup code")
			return
		}
	}
	listen := a.setupListeners()
	port, urls := setupURLs(listen, a.detectSetupNetwork())
	reply(w, 200, map[string]any{"token": a.setupToken, "port": port, "listen": listen, "urls": urls})
}

func (a *Server) verifySetupAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(w, 405, "method not allowed")
		return
	}
	var input struct {
		Token string `json:"token"`
	}
	invalidJSON := decode(w, r, &input) != nil
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	var hasUsers bool
	if err := a.store.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM users)").Scan(&hasUsers); err != nil {
		fail(w, 500, "setup unavailable")
		return
	}
	if hasUsers {
		fail(w, 409, "already configured")
		return
	}
	if invalidJSON {
		fail(w, 400, "invalid JSON")
		return
	}
	if !a.validSetupToken(input.Token) {
		fail(w, 401, "invalid setup code")
		return
	}
	result := a.setupNetworkInfo(setup.ModeSolo)
	result["ok"] = true
	reply(w, 200, result)
}

func (a *Server) networkDetectAPI(w http.ResponseWriter, r *http.Request, x *access) {
	if !x.admin {
		forbidden(w)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		fail(w, 405, "method not allowed")
		return
	}
	mode := setup.ModeSolo
	if r.URL.Query().Get("mode") == string(setup.ModeTeam) {
		mode = setup.ModeTeam
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, 200, a.setupNetworkInfo(mode))
}

func (a *Server) detectSetupNetwork() setup.Network {
	probes := setup.SystemProbes()
	probes.Interfaces = a.hostInterfaces
	return setup.Detect(probes)
}

func (a *Server) setupNetworkInfo(mode setup.Mode) map[string]any {
	n := a.detectSetupNetwork()
	return map[string]any{
		"network": n, "recommendation": setup.RecommendExposure(n, mode),
		"suggested_public_url": n.PublicURLSuggestion(), "default_port": config.DefaultDashboardPort,
	}
}

func (a *Server) setupListeners() []string {
	rt := &a.routerListeners
	rt.mu.Lock()
	defer rt.mu.Unlock()
	var listen []string
	for key, bound := range rt.active {
		if key.group != 0 {
			continue
		}
		host, _, _ := net.SplitHostPort(key.addr)
		addr, port, _ := net.SplitHostPort(bound.listener.Addr().String())
		if host == "" {
			addr = ""
		}
		listen = append(listen, net.JoinHostPort(addr, port))
	}
	if len(listen) == 0 {
		listen = slices.Clone(rt.settings.DashboardListen)
	}
	if len(listen) == 0 {
		listen = []string{":" + config.DefaultDashboardPort}
	}
	sort.Strings(listen)
	return listen
}

func setupURLs(listen []string, n setup.Network) (string, []string) {
	port := ""
	urls := []string{}
	seen := map[string]bool{}
	add := func(host, port string) {
		origin := (&url.URL{Scheme: "http", Host: net.JoinHostPort(host, port)}).String()
		if !seen[origin] {
			urls = append(urls, origin)
			seen[origin] = true
		}
	}
	for _, entry := range listen {
		host, p, err := net.SplitHostPort(entry)
		if err != nil {
			continue
		}
		if port == "" {
			port = p
		}
		wildcard, _ := netip.ParseAddr(host)
		if host != "" && !wildcard.IsUnspecified() {
			if host == "127.0.0.1" || host == "::1" {
				add("localhost", p)
			}
			add(host, p)
			continue
		}
		add("localhost", p)
		for _, iface := range n.Interfaces {
			for _, addr := range iface.Addresses {
				ip, err := netip.ParseAddr(addr)
				if err == nil && ip.IsGlobalUnicast() && (host == "" || ip.Is4() == wildcard.Is4()) {
					add(ip.String(), p)
				}
			}
		}
	}
	return port, urls
}
