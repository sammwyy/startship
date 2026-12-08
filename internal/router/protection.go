package router

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/routing"
	"golang.org/x/crypto/bcrypt"
)

const (
	bypassName       = "x-startship-protection-bypass"
	unlockParam      = "__startship_unlock"
	grantParam       = "__startship_grant"
	protectionCookie = "startship_protection_"
)

type ProtectionScope struct {
	Project, Environment string
	Preview              bool
}

type protectionGate struct {
	key            [32]byte
	passwordChecks chan struct{}
}

func (g *protectionGate) init() {
	rand.Read(g.key[:])
	g.passwordChecks = make(chan struct{}, 4)
}

type protectionClaims struct {
	Type, Route, Version, Return, Nonce, Session string
	Expires                                      int64
}

func (g *protectionGate) sign(c protectionClaims) string {
	data, _ := json.Marshal(c)
	payload := base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, g.key[:])
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (g *protectionGate) verify(token, kind string) (c protectionClaims, ok bool) {
	if len(token) > 8192 {
		return c, false
	}
	payload, signature, found := strings.Cut(token, ".")
	if !found {
		return c, false
	}
	mac := hmac.New(sha256.New, g.key[:])
	mac.Write([]byte(payload))
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		return c, false
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	ok = err == nil && json.Unmarshal(data, &c) == nil && c.Type == kind && c.Expires > time.Now().Unix()
	return c, ok
}

type protectionCredentials struct {
	header, query, action, grant string
	cookies                      map[string]string
}

func takeProtectionCredentials(r *http.Request) protectionCredentials {
	c := protectionCredentials{header: r.Header.Get(bypassName)}
	r.Header.Del(bypassName)
	for _, cookie := range r.Cookies() {
		if strings.HasPrefix(cookie.Name, protectionCookie) {
			if c.cookies == nil {
				c.cookies = map[string]string{}
			}
			c.cookies[cookie.Name] = cookie.Value
		}
	}
	var cookies []string
	filtered := false
	for _, header := range r.Header.Values("Cookie") {
		for _, part := range strings.Split(header, ";") {
			part = strings.TrimSpace(part)
			name, _, _ := strings.Cut(part, "=")
			if strings.HasPrefix(name, protectionCookie) || name == "startship_session" || name == "startship_refresh" {
				filtered = true
				continue
			}
			if part != "" {
				cookies = append(cookies, part)
			}
		}
	}
	if filtered {
		r.Header.Del("Cookie")
		if len(cookies) > 0 {
			r.Header.Set("Cookie", strings.Join(cookies, "; "))
		}
	}
	var keep []string
	for _, pair := range strings.Split(r.URL.RawQuery, "&") {
		name, raw, _ := strings.Cut(pair, "=")
		key, _ := url.QueryUnescape(name)
		value, _ := url.QueryUnescape(raw)
		switch key {
		case bypassName:
			c.query = value
		case unlockParam:
			c.action = value
		case grantParam:
			c.grant = value
		default:
			keep = append(keep, pair)
		}
	}
	r.URL.RawQuery = strings.Join(keep, "&")
	return c
}

func publicProtectionPath(p string, paths []string) bool {
	if (p != path.Clean(p) && p != path.Clean(p)+"/") || strings.ContainsAny(p, "\\%\x00") {
		return false
	}
	for _, rule := range paths {
		if prefix, wildcard := strings.CutSuffix(rule, "/*"); wildcard {
			if strings.HasPrefix(p, prefix+"/") {
				return true
			}
		} else if p == rule {
			return true
		}
	}
	return false
}

func validBypass(value, hash string) bool {
	if value == "" || hash == "" || len(value) > 256 {
		return false
	}
	sum := sha256.Sum256([]byte(value))
	return hmac.Equal([]byte(hex.EncodeToString(sum[:])), []byte(hash))
}

func protectionCookieName(route string) string {
	digest := sha256.Sum256([]byte(route))
	return protectionCookie + hex.EncodeToString(digest[:12])
}

func protectionURL(u *url.URL, key, value string) string {
	local := &url.URL{Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}
	if key != "" {
		if local.RawQuery != "" {
			local.RawQuery += "&"
		}
		local.RawQuery += url.QueryEscape(key) + "=" + url.QueryEscape(value)
	}
	result := local.RequestURI()
	if strings.HasPrefix(result, "//") {
		result = "/%2F" + result[2:]
	}
	return result
}

func (a *Router) protectionOrigin(r *http.Request, target Target) string {
	host := routing.NormalizeHost(target.Route.Host)
	scheme, port, defaultPort := "http", a.httpPort.Load().(string), "80"
	if r.TLS != nil {
		scheme, port, defaultPort = "https", a.HTTPSPort(), "443"
	}
	if port != "" && port != defaultPort {
		host = net.JoinHostPort(strings.Trim(host, "[]"), port)
	}
	return scheme + "://" + host
}

func setProtectionCookie(w http.ResponseWriter, r *http.Request, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
}

func (a *Router) protect(w http.ResponseWriter, r *http.Request, target Target, scope ProtectionScope, credentials protectionCredentials) bool {
	if scope.Project == "" || a.hooks.ReadProtection == nil {
		return false
	}
	cfg, err := a.hooks.ReadProtection(scope)
	if err == nil && cfg.Mode == "off" {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if err != nil || cfg.Mode != "password" && cfg.Mode != "login" {
		http.Error(w, "Deployment protection is unavailable.", http.StatusServiceUnavailable)
		return true
	}
	if publicProtectionPath(r.URL.Path, cfg.PublicPaths) || validBypass(credentials.header, cfg.BypassHash) || validBypass(credentials.query, cfg.BypassHash) {
		return false
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	name := protectionCookieName(target.Route.ID)
	if claim, ok := a.protection.verify(credentials.cookies[name], cfg.Mode); ok && claim.Route == target.Route.ID && claim.Version == cfg.Version {
		if cfg.Mode == "password" || a.hooks.ProtectionAccess != nil && a.hooks.ProtectionAccess(scope, claim.Session) {
			if credentials.grant != "" || credentials.action != "" {
				http.Redirect(w, r, protectionURL(r.URL, "", ""), http.StatusSeeOther)
				return true
			}
			return false
		}
	}
	unlock := func(session string) {
		const lifetime = 12 * time.Hour
		token := a.protection.sign(protectionClaims{Type: cfg.Mode, Route: target.Route.ID, Version: cfg.Version, Session: session, Expires: time.Now().Add(lifetime).Unix()})
		setProtectionCookie(w, r, name, token, int(lifetime/time.Second))
		http.Redirect(w, r, protectionURL(r.URL, "", ""), http.StatusSeeOther)
	}
	page := protectionPageData{Password: cfg.Mode == "password"}
	origin := a.protectionOrigin(r, target)
	if cfg.Mode == "password" {
		page.Action = protectionURL(r.URL, unlockParam, "password")
		if credentials.action == "password" && r.Method == http.MethodPost {
			if requestOrigin := r.Header.Get("Origin"); requestOrigin != "" && requestOrigin != origin &&
				!(requestOrigin == "null" && r.Header.Get("Sec-Fetch-Site") == "same-origin") {
				http.Error(w, "Cross-origin unlock request rejected.", http.StatusForbidden)
				return true
			}
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if r.ParseForm() == nil && len(r.PostForm.Get("password")) <= 72 {
				select {
				case a.protection.passwordChecks <- struct{}{}:
					valid := bcrypt.CompareHashAndPassword([]byte(cfg.PasswordHash), []byte(r.PostForm.Get("password"))) == nil
					<-a.protection.passwordChecks
					if valid {
						unlock("")
						return true
					}
				default:
					w.Header().Set("Retry-After", "1")
					http.Error(w, "Too many unlock attempts. Try again shortly.", http.StatusTooManyRequests)
					return true
				}
			}
			page.Error = "That password did not match. Please try again."
		}
	} else {
		dashboard := ""
		if a.hooks.ProtectionDashboard != nil {
			dashboard = a.hooks.ProtectionDashboard()
		}
		if r.Method == http.MethodGet && credentials.grant != "" {
			c, ok := a.protection.verify(credentials.grant, "grant")
			if ok && c.Nonce != "" && hmac.Equal([]byte(c.Nonce), []byte(credentials.cookies[name+"_state"])) && c.Route == target.Route.ID && c.Version == cfg.Version &&
				c.Return == origin+protectionURL(r.URL, "", "") && a.hooks.ProtectionAccess != nil && a.hooks.ProtectionAccess(scope, c.Session) {
				setProtectionCookie(w, r, name+"_state", "", -1)
				unlock(c.Session)
				return true
			}
			page.Error = "This sign-in link expired or access changed. Please try again."
		}
		if dashboard == "" {
			page.Error = "Startship sign-in is not configured for this deployment."
		} else if len(r.URL.RequestURI()) <= 2048 {
			page.Action = protectionURL(r.URL, unlockParam, "login")
			if r.Method == http.MethodGet && credentials.action == "login" {
				nonce := make([]byte, 24)
				rand.Read(nonce)
				state := protectionClaims{Type: "state", Route: target.Route.ID, Version: cfg.Version, Return: origin + protectionURL(r.URL, "", ""), Nonce: base64.RawURLEncoding.EncodeToString(nonce), Expires: time.Now().Add(10 * time.Minute).Unix()}
				setProtectionCookie(w, r, name+"_state", state.Nonce, 600)
				http.Redirect(w, r, dashboard+"/?deployment_protection="+url.QueryEscape(a.protection.sign(state)), http.StatusSeeOther)
				return true
			}
		}
	}
	writeProtectionPage(w, r, page)
	return true
}

// ProtectionLogin exchanges a signed router challenge for a short-lived grant.
func (a *Router) ProtectionLogin(state, session string) (string, bool) {
	c, ok := a.protection.verify(state, "state")
	if !ok || session == "" || a.hooks.ReadProtection == nil || a.hooks.ProtectionAccess == nil {
		return "", false
	}
	scope := a.snapshot.Load().Protection[c.Route]
	if scope.Project == "" || !a.hooks.ProtectionAccess(scope, session) {
		return "", false
	}
	cfg, err := a.hooks.ReadProtection(scope)
	if err != nil || cfg.Mode != "login" || cfg.Version != c.Version {
		return "", false
	}
	c.Type, c.Session, c.Expires = "grant", session, time.Now().Add(time.Minute).Unix()
	separator := "?"
	if strings.Contains(c.Return, "?") {
		separator = "&"
	}
	return c.Return + separator + grantParam + "=" + url.QueryEscape(a.protection.sign(c)), true
}
