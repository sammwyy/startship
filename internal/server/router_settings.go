package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/firewall"
	"github.com/sammwyy/startship/internal/setup"
)

type listenerKey struct {
	group int
	addr  string
}

type boundServer struct {
	server   *http.Server
	listener net.Listener
	name     string
}

func bindServer(srv *http.Server, group int) (*boundServer, error) {
	names := [...]string{"dashboard", "proxy", "HTTPS proxy"}
	variables := [...]string{"STARTSHIP_DASHBOARD_ADDR", "STARTSHIP_HTTP_ADDR", "STARTSHIP_HTTPS_ADDR"}
	fallbacks := [...]string{":18080", ":8081", ":8443"}
	l, err := listen(names[group], srv.Addr, variables[group], fallbacks[group])
	if err != nil {
		return nil, err
	}
	return &boundServer{server: srv, listener: l, name: names[group]}, nil
}

func (b *boundServer) start() {
	go func() {
		var err error
		if b.server.TLSConfig != nil {
			err = b.server.ServeTLS(b.listener, "", "")
		} else {
			err = b.server.Serve(b.listener)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			log.Fatal(err)
		}
	}()
	log.Printf("Startship %s listening on %s", b.name, b.listener.Addr())
}

func (b *boundServer) drain() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.server.Shutdown(ctx); err != nil {
		b.server.Close()
	}
}

type routerListeners struct {
	mu               sync.Mutex
	settings         config.Daemon
	dashboardHandler http.Handler
	httpHandler      http.Handler
	active           map[listenerKey]*boundServer
	stopped          bool
}

func listenersOverlap(a, b string) bool {
	hostA, portA, errA := net.SplitHostPort(a)
	hostB, portB, errB := net.SplitHostPort(b)
	if errA != nil || errB != nil || portA != portB || portA == "" || portA == "0" {
		return false
	}
	if hostA == "" || hostB == "" {
		return true
	}
	ipA := net.ParseIP(hostA)
	ipB := net.ParseIP(hostB)
	if ipA == nil || ipB == nil {
		return hostA == hostB
	}
	return ipA.IsUnspecified() || ipB.IsUnspecified() || ipA.Equal(ipB)
}

func (a *Server) rollbackReleasedListeners(released map[listenerKey]*boundServer) error {
	var restoreErr error
	for key, old := range released {
		srv := &http.Server{
			Addr:              old.server.Addr,
			Handler:           old.server.Handler,
			ReadHeaderTimeout: old.server.ReadHeaderTimeout,
		}
		if key.group == 2 {
			srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.tlsCertificate}
		}
		b, err := bindServer(srv, key.group)
		if err != nil {
			log.Printf("rollback listener %s: %v", key.addr, err)
			restoreErr = errors.Join(restoreErr, fmt.Errorf("listener %s was not restored: %w", key.addr, err))
			delete(a.routerListeners.active, key)
			continue
		}
		b.start()
		a.routerListeners.active[key] = b
		go old.drain()
	}
	return restoreErr
}

type preparedListeners struct {
	next     map[listenerKey]*boundServer
	opened   []*boundServer
	released map[listenerKey]*boundServer
}

func (a *Server) rollbackPrepared(p preparedListeners) error {
	closeBoundServers(p.opened)
	return a.rollbackReleasedListeners(p.released)
}

func (a *Server) prepareListenerSpecs(specs []listenerKey, sameGroup func(int) bool, makeServer func(listenerKey) *http.Server, preflight bool) (preparedListeners, error) {
	next := map[listenerKey]*boundServer{}
	desired := map[listenerKey]bool{}
	for _, key := range specs {
		desired[key] = true
	}
	removable := map[listenerKey]*boundServer{}
	for key, b := range a.routerListeners.active {
		if sameGroup(key.group) && !desired[key] {
			removable[key] = b
		}
	}

	var nonOverlapping, overlapping []listenerKey
	for _, key := range specs {
		if old := a.routerListeners.active[key]; old != nil {
			next[key] = old
			continue
		}
		overlaps := false
		for remKey := range removable {
			if listenersOverlap(remKey.addr, key.addr) {
				overlaps = true
				break
			}
		}
		if overlaps {
			overlapping = append(overlapping, key)
		} else {
			nonOverlapping = append(nonOverlapping, key)
		}
	}

	var opened []*boundServer
	released := map[listenerKey]*boundServer{}

	// Bind non-overlapping listeners first so failures leave existing listeners untouched.
	for _, key := range nonOverlapping {
		b, err := bindServer(makeServer(key), key.group)
		if err != nil {
			closeBoundServers(opened)
			return preparedListeners{}, err
		}
		next[key] = b
		opened = append(opened, b)
	}
	if preflight {
		// Overlapping binds can only be checked when replacing the old listener.
		closeBoundServers(opened)
		return preparedListeners{}, nil
	}

	// Release only the old listeners whose port/address overlaps a new listener, then bind.
	for _, key := range overlapping {
		for remKey, rem := range removable {
			if released[remKey] == nil && listenersOverlap(remKey.addr, key.addr) {
				rem.listener.Close()
				released[remKey] = rem
			}
		}
		b, err := bindServer(makeServer(key), key.group)
		if err != nil {
			closeBoundServers(opened)
			return preparedListeners{}, errors.Join(err, a.rollbackReleasedListeners(released))
		}
		next[key] = b
		opened = append(opened, b)
	}

	return preparedListeners{next: next, opened: opened, released: released}, nil
}

// prepareDashboardListeners retains unchanged dashboard endpoints and binds all others,
// releasing overlapping old dashboard listeners first when switching interfaces on the same port.
func (a *Server) prepareDashboardListeners(settings config.Daemon, preflight bool) (preparedListeners, error) {
	addresses, err := config.Resolve(settings.DashboardListen)
	if err != nil {
		return preparedListeners{}, err
	}
	specs := make([]listenerKey, 0, len(addresses))
	for _, addr := range addresses {
		specs = append(specs, listenerKey{0, addr})
	}
	return a.prepareListenerSpecs(
		specs,
		func(group int) bool { return group == 0 },
		func(key listenerKey) *http.Server {
			return &http.Server{Addr: key.addr, Handler: a.routerListeners.dashboardHandler, ReadHeaderTimeout: 10 * time.Second}
		},
		preflight,
	)
}

// prepareRouterListeners retains unchanged endpoints and binds all others,
// releasing overlapping old router listeners first when switching interfaces on the same port.
func (a *Server) prepareRouterListeners(settings config.Daemon, preflight bool) (preparedListeners, error) {
	if settings.RouterDisabled {
		return preparedListeners{next: map[listenerKey]*boundServer{}}, nil
	}
	var specs []listenerKey
	for i, entries := range [][]string{settings.HTTPListen, settings.HTTPSListen} {
		group := i + 1
		addresses, err := config.Resolve(entries)
		if err != nil {
			return preparedListeners{}, err
		}
		for _, addr := range addresses {
			specs = append(specs, listenerKey{group, addr})
		}
	}
	return a.prepareListenerSpecs(
		specs,
		func(group int) bool { return group != 0 },
		func(key listenerKey) *http.Server {
			srv := &http.Server{Addr: key.addr, Handler: a.routerListeners.httpHandler, ReadHeaderTimeout: 10 * time.Second}
			if key.group == 2 {
				srv.Handler = a
				srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.tlsCertificate}
			}
			return srv
		},
		preflight,
	)
}

func closeBoundServers(servers []*boundServer) {
	for _, b := range servers {
		b.listener.Close()
	}
}

func (a *Server) setRouterPorts(settings config.Daemon) {
	port := ""
	if len(settings.HTTPSListen) > 0 {
		_, port, _ = net.SplitHostPort(settings.HTTPSListen[0])
	}
	r := a.publicRouter()
	a.routerOptions.HTTPSPort = port
	r.SetHTTPSPort(port)
	httpPort := ""
	if len(settings.HTTPListen) > 0 {
		_, httpPort, _ = net.SplitHostPort(settings.HTTPListen[0])
	}
	r.SetHTTPPort(httpPort)
	if settings.RouterDisabled {
		a.reserveServicePorts(settings.DashboardListen)
	} else {
		a.reserveServicePorts(settings.DashboardListen, settings.HTTPListen, settings.HTTPSListen)
	}
}

func (a *Server) commitRouterListeners(settings config.Daemon, next map[listenerKey]*boundServer) {
	rt := &a.routerListeners
	old := rt.active
	merged := map[listenerKey]*boundServer{}
	for key, b := range old {
		if key.group == 0 {
			merged[key] = b
		}
	}
	for key, b := range next {
		merged[key] = b
	}
	rt.settings, rt.active = settings, merged
	a.setRouterPorts(settings)
	for key, b := range next {
		if old[key] != b {
			b.start()
		}
	}
	for key, b := range old {
		if key.group != 0 && merged[key] != b {
			b.listener.Close()
			go b.drain()
		}
	}
}

func (a *Server) commitDashboardListeners(settings config.Daemon, next map[listenerKey]*boundServer) []*boundServer {
	rt := &a.routerListeners
	old := rt.active
	merged := map[listenerKey]*boundServer{}
	for key, b := range old {
		if key.group != 0 {
			merged[key] = b
		}
	}
	for key, b := range next {
		merged[key] = b
	}
	rt.settings, rt.active = settings, merged
	a.setRouterPorts(settings)
	for key, b := range next {
		if old[key] != b {
			b.start()
		}
	}
	var removed []*boundServer
	for key, b := range old {
		if key.group == 0 && merged[key] != b {
			removed = append(removed, b)
		}
	}
	return removed
}

func (a *Server) stopRouterListeners() {
	rt := &a.routerListeners
	rt.mu.Lock()
	rt.stopped = true
	active := rt.active
	rt.active = nil
	rt.mu.Unlock()
	var wg sync.WaitGroup
	for _, b := range active {
		b.listener.Close()
		wg.Go(b.drain)
	}
	wg.Wait()
}

type routerConfig struct {
	Enabled     bool     `json:"enabled"`
	HTTPListen  []string `json:"http_listen"`
	HTTPSListen []string `json:"https_listen"`
	ConfigPath  string   `json:"config_path"`
	Overridden  []string `json:"overridden"`
}

func (a *Server) routerConfig() routerConfig {
	rt := &a.routerListeners
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return routerConfigFrom(rt.settings)
}

func routerConfigFrom(settings config.Daemon) routerConfig {
	overridden := []string{}
	if settings.RouterDisabledOverridden {
		overridden = append(overridden, "router_disabled")
	}
	return routerConfig{
		Enabled: !settings.RouterDisabled, HTTPListen: append([]string{}, settings.HTTPListen...),
		HTTPSListen: append([]string{}, settings.HTTPSListen...), ConfigPath: settings.ConfigPath, Overridden: overridden,
	}
}

func (a *Server) routerSettingsAPI(w http.ResponseWriter, r *http.Request, uid string, x *access) {
	switch r.Method {
	case http.MethodGet:
		reply(w, http.StatusOK, a.routerConfig())
	case http.MethodPut, http.MethodPost:
		if !x.admin {
			fail(w, http.StatusForbidden, "only Platform Admins can configure the router")
			return
		}
		var input struct {
			Enabled     *bool    `json:"enabled"`
			HTTPListen  []string `json:"http_listen"`
			HTTPSListen []string `json:"https_listen"`
		}
		if err := decode(w, r, &input); err != nil || input.Enabled == nil || input.HTTPListen == nil || input.HTTPSListen == nil {
			fail(w, http.StatusBadRequest, "enabled, http_listen and https_listen are required")
			return
		}
		a.updateRouterSettings(w, r, uid, *input.Enabled, input.HTTPListen, input.HTTPSListen, r.Method == http.MethodPost)
	default:
		w.Header().Set("Allow", "GET, PUT, POST")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *Server) updateRouterSettings(w http.ResponseWriter, r *http.Request, uid string, enabled bool, httpListen, httpsListen []string, preflight bool) {
	rt := &a.routerListeners
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.stopped {
		fail(w, http.StatusServiceUnavailable, "daemon is shutting down")
		return
	}
	current := rt.settings
	next := current
	next.RouterDisabled, next.HTTPListen, next.HTTPSListen = !enabled, httpListen, httpsListen
	next.DashboardListen = slices.Clone(current.DashboardListen)
	next.TrustedProxies = slices.Clone(current.TrustedProxies)
	if err := next.Validate(); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	changes := map[string][]string{}
	if !slices.Equal(next.HTTPListen, current.HTTPListen) {
		changes["http_listen"] = next.HTTPListen
	}
	if !slices.Equal(next.HTTPSListen, current.HTTPSListen) {
		changes["https_listen"] = next.HTTPSListen
	}
	if next.RouterDisabled != current.RouterDisabled {
		changes["router_disabled"] = []string{strconv.FormatBool(next.RouterDisabled)}
	}
	if len(changes) == 0 {
		reply(w, http.StatusOK, routerConfigFrom(current))
		return
	}
	if next.RouterDisabled != current.RouterDisabled && current.RouterDisabledOverridden {
		fail(w, http.StatusConflict, "router_disabled is overridden by STARTSHIP_ROUTER_DISABLED or --router-disabled; change the daemon startup configuration")
		return
	}
	a.resourcesMu.Lock()
	defer a.resourcesMu.Unlock()
	if enabled || changes["http_listen"] != nil || changes["https_listen"] != nil {
		if err := a.checkRouterPortConflicts(next); err != nil {
			fail(w, http.StatusConflict, err.Error())
			return
		}
	}
	prepared, err := a.prepareRouterListeners(next, preflight)
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	if preflight {
		if err := config.CheckSettings(current.ConfigPath, changes); err != nil {
			fail(w, http.StatusInternalServerError, fmt.Errorf("cannot save router configuration: %w", err).Error())
			return
		}
		reply(w, http.StatusOK, routerConfigFrom(current))
		return
	}
	err = a.withNetworkRouterPorts(next, func() error {
		// Persist after all binds succeed, but before replacing the old listener set.
		if err := config.EditSettings(current.ConfigPath, changes); err != nil {
			return fmt.Errorf("cannot save router configuration: %w", err)
		}
		if err := next.ExportRouter(); err != nil {
			log.Printf("export router configuration: %v", err)
		}
		a.commitRouterListeners(next, prepared.next)
		return nil
	})
	if err != nil {
		err = errors.Join(err, a.rollbackPrepared(prepared))
		log.Printf("apply router configuration: %v", err)
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.audit(r.Context(), uid, "system.router", "router", scopePlatform, "", map[string]string{
		"enabled": strconv.FormatBool(enabled), "http_listen": strings.Join(httpListen, ","), "https_listen": strings.Join(httpsListen, ","),
	})
	a.live.publish(liveEvent{id: "system_router", changeKey: "system_router"})
	reply(w, http.StatusOK, routerConfigFrom(next))
}

func (a *Server) checkRouterPortConflicts(settings config.Daemon) error {
	dashboardPorts := listenPorts(settings.DashboardListen)
	routerPorts := listenPorts(settings.HTTPListen, settings.HTTPSListen)
	for port := range routerPorts {
		if dashboardPorts[port] {
			return fmt.Errorf("router port %d is reserved by dashboard_listen", port)
		}
	}
	for _, service := range listResources[Service](a, "services", "") {
		if routerPorts[service.ExternalPort] {
			return fmt.Errorf("router port %d is used by a service external_port", service.ExternalPort)
		}
	}
	for _, app := range listResources[recipeApp](a, "recipe_apps", "") {
		for _, port := range app.Ports {
			if routerPorts[port] {
				return fmt.Errorf("router port %d is used by an app", port)
			}
		}
	}
	return nil
}

type dashboardHTTPSStatus struct {
	Configured    bool   `json:"configured"`
	Active        bool   `json:"active"`
	Status        string `json:"status"`
	ACMEEmail     string `json:"acme_email,omitempty"`
	Issuer        string `json:"issuer,omitempty"`
	NotAfter      string `json:"not_after,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	RouterEnabled bool   `json:"router_enabled"`
}

type dashboardConfig struct {
	DashboardListen    []string                 `json:"dashboard_listen"`
	DashboardDomain    string                   `json:"dashboard_domain"`
	PublicURL          string                   `json:"public_url"`
	SuggestedPublicURL string                   `json:"suggested_public_url,omitempty"`
	TrustedProxies     []string                 `json:"trusted_proxies"`
	HTTPS              dashboardHTTPSStatus     `json:"https"`
	ConfigPath         string                   `json:"config_path"`
	GitHubWebhookSync  *githubWebhookSyncResult `json:"github_webhook_sync,omitempty"`
}

func (a *Server) dashboardHTTPSStatus(settings config.Daemon) dashboardHTTPSStatus {
	domain := strings.TrimSpace(settings.DashboardDomain)
	if domain == "" {
		domain = strings.TrimSpace(a.currentDashboardDomain())
	}
	acmeEmail := ""
	if a.store != nil && a.store.DB != nil {
		acmeEmail = a.acmeSettings().Email
	}
	st := dashboardHTTPSStatus{
		Configured:    domain != "",
		ACMEEmail:     acmeEmail,
		RouterEnabled: !settings.RouterDisabled,
		Status:        "unconfigured",
	}
	if domain == "" {
		return st
	}
	if settings.RouterDisabled {
		st.Status = "router_disabled"
		return st
	}
	if c, ok := a.dashboardCertificate(); ok && c.covers(domain) {
		st.Status = c.Status
		st.Active = c.usable()
		st.Issuer = c.Issuer
		st.LastError = c.LastError
		if !c.NotAfter.IsZero() {
			st.NotAfter = c.NotAfter.UTC().Format(time.RFC3339)
		}
		return st
	}
	if a.https {
		st.Active = true
		st.Status = "active"
		return st
	}
	if acmeEmail == "" {
		st.Status = "acme_unconfigured"
		return st
	}
	st.Status = "pending"
	return st
}

func (a *Server) dashboardConfig() dashboardConfig {
	rt := &a.routerListeners
	rt.mu.Lock()
	settings := rt.settings
	rt.mu.Unlock()
	return a.dashboardConfigFrom(settings)
}

func (a *Server) dashboardConfigFrom(settings config.Daemon) dashboardConfig {
	domain := settings.DashboardDomain
	if domain == "" {
		domain = a.currentDashboardDomain()
	}
	proxies := append([]string{}, settings.TrustedProxies...)
	if proxies == nil {
		proxies = []string{}
	}
	suggestion := ""
	if settings.PublicURL == "" {
		suggestion = setup.Detect(setup.Probes{Interfaces: a.hostInterfaces}).PublicURLSuggestion()
	}
	return dashboardConfig{
		DashboardListen:    append([]string{}, settings.DashboardListen...),
		DashboardDomain:    domain,
		PublicURL:          settings.PublicURL,
		SuggestedPublicURL: suggestion,
		TrustedProxies:     proxies,
		HTTPS:              a.dashboardHTTPSStatus(settings),
		ConfigPath:         settings.ConfigPath,
	}
}

type dashboardSettingsInput struct {
	DashboardListen []string  `json:"dashboard_listen"`
	DashboardDomain *string   `json:"dashboard_domain"`
	PublicURL       *string   `json:"public_url"`
	TrustedProxies  *[]string `json:"trusted_proxies"`
	EnableRouter    bool      `json:"enable_router"`
}

func (a *Server) dashboardSettingsAPI(w http.ResponseWriter, r *http.Request, uid string, x *access) {
	switch r.Method {
	case http.MethodGet:
		reply(w, http.StatusOK, a.dashboardConfig())
	case http.MethodPut, http.MethodPost:
		if !x.admin {
			fail(w, http.StatusForbidden, "only Platform Admins can configure the dashboard")
			return
		}
		var input dashboardSettingsInput
		if err := decode(w, r, &input); err != nil || (input.DashboardListen == nil && input.DashboardDomain == nil && input.TrustedProxies == nil && input.PublicURL == nil) {
			fail(w, http.StatusBadRequest, "Provide dashboard listen addresses, an HTTPS admin domain, trusted proxy CIDRs, or a Public webhook URL")
			return
		}
		a.updateDashboardSettings(w, r, uid, input, r.Method == http.MethodPost)
	default:
		w.Header().Set("Allow", "GET, PUT, POST")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func normalizeStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (a *Server) updateDashboardSettings(w http.ResponseWriter, r *http.Request, uid string, input dashboardSettingsInput, preflight bool) {
	rt := &a.routerListeners
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.stopped {
		fail(w, http.StatusServiceUnavailable, "daemon is shutting down")
		return
	}
	current := rt.settings
	next := current
	if preflight && input.EnableRouter {
		next.RouterDisabled = false
	}
	next.HTTPListen = slices.Clone(current.HTTPListen)
	next.HTTPSListen = slices.Clone(current.HTTPSListen)
	if input.DashboardListen != nil {
		next.DashboardListen = slices.Clone(input.DashboardListen)
	} else {
		next.DashboardListen = slices.Clone(current.DashboardListen)
	}
	if input.DashboardDomain != nil {
		domain := strings.TrimSpace(*input.DashboardDomain)
		if domain != "" {
			if host, ok := canonicalHostname(domain); ok {
				domain = host
			}
		}
		next.DashboardDomain = domain
	}
	if input.TrustedProxies != nil {
		next.TrustedProxies = normalizeStringSlice(*input.TrustedProxies)
	} else {
		next.TrustedProxies = slices.Clone(current.TrustedProxies)
	}
	if input.PublicURL != nil {
		next.PublicURL = *input.PublicURL
	}
	if err := next.Validate(); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	parsedProxies, err := firewall.ParseTrustedProxies(next.TrustedProxies)
	if err != nil {
		fail(w, http.StatusBadRequest, fmt.Sprintf("trusted_proxies: %v", err))
		return
	}
	listenChanged := !slices.Equal(next.DashboardListen, current.DashboardListen)
	domainChanged := next.DashboardDomain != current.DashboardDomain
	proxiesChanged := !slices.Equal(next.TrustedProxies, current.TrustedProxies)
	publicURLChanged := next.PublicURL != current.PublicURL
	if !listenChanged && !domainChanged && !proxiesChanged && !publicURLChanged {
		reply(w, http.StatusOK, a.dashboardConfigFrom(current))
		return
	}
	if domainChanged && next.DashboardDomain != "" && a.store != nil && a.store.DB != nil {
		var targetKind string
		if err := a.store.DB.QueryRow("SELECT target_kind FROM host_claims WHERE host=?", next.DashboardDomain).Scan(&targetKind); err == nil {
			fail(w, http.StatusConflict, fmt.Sprintf("hostname %s is already claimed by an existing route", next.DashboardDomain))
			return
		}
	}
	a.resourcesMu.Lock()
	defer a.resourcesMu.Unlock()
	if publicURLChanged {
		if err := a.checkPublicWebhookHost(next.PublicURL); err != nil {
			if failure, ok := err.(domainError); ok {
				fail(w, failure.status, failure.Error())
			} else {
				fail(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
	}
	var prepared preparedListeners
	if listenChanged {
		if err := a.checkDashboardPortConflicts(next); err != nil {
			fail(w, http.StatusConflict, err.Error())
			return
		}
		prepared, err = a.prepareDashboardListeners(next, preflight)
		if err != nil {
			fail(w, http.StatusConflict, err.Error())
			return
		}
	}
	changes := map[string][]string{}
	if listenChanged {
		changes["dashboard_listen"] = next.DashboardListen
	}
	if domainChanged {
		if next.DashboardDomain == "" {
			changes["dashboard_domain"] = nil
		} else {
			changes["dashboard_domain"] = []string{next.DashboardDomain}
		}
	}
	if proxiesChanged {
		changes["trusted_proxies"] = next.TrustedProxies
	}
	if publicURLChanged {
		changes["public_url"] = []string{next.PublicURL}
	}
	if preflight {
		if input.EnableRouter && current.RouterDisabled {
			changes["router_disabled"] = []string{"false"}
		}
		if err := config.CheckSettings(current.ConfigPath, changes); err != nil {
			fail(w, http.StatusInternalServerError, fmt.Errorf("cannot save dashboard configuration: %w", err).Error())
			return
		}
		reply(w, http.StatusOK, a.dashboardConfigFrom(current))
		return
	}
	if err := config.EditSettings(current.ConfigPath, changes); err != nil {
		if listenChanged {
			err = errors.Join(err, a.rollbackPrepared(prepared))
		}
		log.Printf("apply dashboard configuration: %v", err)
		fail(w, http.StatusInternalServerError, fmt.Errorf("cannot save dashboard configuration: %w", err).Error())
		return
	}
	if err := next.ExportDashboard(); err != nil {
		log.Printf("export dashboard configuration: %v", err)
	}
	var removed []*boundServer
	if listenChanged {
		removed = a.commitDashboardListeners(next, prepared.next)
	} else {
		rt.settings = next
	}
	if domainChanged {
		a.setDashboardDomain(next.DashboardDomain)
		a.ensureDashboardCertificate()
	}
	if proxiesChanged {
		a.setTrustedProxies(parsedProxies)
	}
	if publicURLChanged {
		a.setPublicWebhookURL(next.PublicURL)
		a.ensurePublicWebhookCertificate()
	}
	a.audit(r.Context(), uid, "system.dashboard", "dashboard", scopePlatform, "", map[string]string{
		"dashboard_listen": strings.Join(next.DashboardListen, ","),
		"dashboard_domain": next.DashboardDomain,
		"trusted_proxies":  strings.Join(next.TrustedProxies, ","),
		"public_url":       next.PublicURL,
	})
	a.live.publish(liveEvent{id: "system_dashboard", changeKey: "system_dashboard"})
	result := a.dashboardConfigFrom(next)
	if publicURLChanged || (domainChanged && next.PublicURL == "") {
		syncCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		result.GitHubWebhookSync = a.syncGitHubAppWebhook(syncCtx, a.githubPublicBase(r))
	}
	reply(w, http.StatusOK, result)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	for _, b := range removed {
		b.listener.Close()
		go b.drain()
	}
}

func (a *Server) checkDashboardPortConflicts(settings config.Daemon) error {
	dashboardPorts := listenPorts(settings.DashboardListen)
	if !settings.RouterDisabled {
		routerPorts := listenPorts(settings.HTTPListen, settings.HTTPSListen)
		for port := range dashboardPorts {
			if routerPorts[port] {
				return fmt.Errorf("dashboard port %d is reserved by the public router", port)
			}
		}
	}
	for _, service := range listResources[Service](a, "services", "") {
		if dashboardPorts[service.ExternalPort] {
			return fmt.Errorf("dashboard port %d is used by a service external_port", service.ExternalPort)
		}
	}
	for _, app := range listResources[recipeApp](a, "recipe_apps", "") {
		for _, port := range app.Ports {
			if dashboardPorts[port] {
				return fmt.Errorf("dashboard port %d is used by an app", port)
			}
		}
	}
	return nil
}

func (a *Server) hostInterfaces() ([]config.NetworkInterface, error) {
	if a.listInterfaces != nil {
		return a.listInterfaces()
	}
	return config.NetworkInterfaces()
}

func (a *Server) interfacesAPI(w http.ResponseWriter, r *http.Request, _ string, _ *access) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	ifaces, err := a.hostInterfaces()
	if err != nil {
		fail(w, http.StatusInternalServerError, fmt.Sprintf("cannot list network interfaces: %v", err))
		return
	}
	reply(w, http.StatusOK, map[string]any{"interfaces": ifaces})
}
