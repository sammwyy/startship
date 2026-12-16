package server

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/firewall"
	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/routing"
	"github.com/sammwyy/startship/internal/store"
)

type Target = routing.Target

func certificateRouteURL(route Record) string {
	host := strings.Trim(routing.NormalizeHost(route.Host), "[]")
	_, port, _ := net.SplitHostPort(config.Env("STARTSHIP_HTTPS_ADDR", ":443"))
	if port != "" && port != "443" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return (&url.URL{Scheme: "https", Host: host, Path: route.PathPrefix}).String()
}
func routeURL(route Record) string {
	scheme, addr, defaultPort := "http", config.Env("STARTSHIP_HTTP_ADDR", ":80"), "80"
	if os.Getenv("STARTSHIP_ACME_EMAIL") != "" {
		scheme, addr, defaultPort = "https", config.Env("STARTSHIP_HTTPS_ADDR", ":443"), "443"
	}
	_, port, _ := net.SplitHostPort(addr)
	host := strings.Trim(routing.NormalizeHost(route.Host), "[]")
	if port != "" && port != defaultPort {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return (&url.URL{Scheme: scheme, Host: host, Path: route.PathPrefix}).String()
}

func previewRouteURL(route Record) string {
	if route.CertificateID != "" {
		return certificateRouteURL(route)
	}
	_, port, _ := net.SplitHostPort(config.Env("STARTSHIP_HTTP_ADDR", ":80"))
	host := route.Host
	if port != "" && port != "80" {
		host = net.JoinHostPort(host, port)
	}
	return (&url.URL{Scheme: "http", Host: host, Path: route.PathPrefix}).String()
}
func (a *Server) publicRouter() *router.Router {
	a.routerOnce.Do(func() {
		options := a.routerOptions
		if options.HTTPSPort == "" {
			_, options.HTTPSPort, _ = net.SplitHostPort(config.Env("STARTSHIP_HTTPS_ADDR", ":443"))
		}
		a.router = router.New(router.Hooks{
			Challenge:      a.serveChallenge,
			PublicWebhooks: a.servePublicWebhooks,
			Inspected: func(project, environment string) {
				a.live.publish(liveEvent{changeKey: "requests:" + project + ":" + environment})
			},
			Remote: a.remoteTransport,
			ReadProtection: func(scope router.ProtectionScope) (store.Protection, error) {
				environment := scope.Environment
				if scope.Preview {
					environment = ""
				}
				return store.ReadProtection(a.store.DB, scope.Project, environment)
			},
			ProtectionAccess:    a.protectionAccess,
			ProtectionDashboard: a.protectionDashboard,
			Dashboard: func(w http.ResponseWriter, r *http.Request) bool {
				dashboard := a.currentDashboardDomain()
				if dashboard == "" || routing.NormalizeHost(r.Host) != routing.NormalizeHost(dashboard) {
					return false
				}
				if r.TLS != nil {
					a.api().ServeHTTP(w, r)
					return true
				}
				if a.https || a.hasUsableDashboardCertificate(dashboard) {
					host := routing.NormalizeHost(r.Host)
					if port := a.publicRouter().HTTPSPort(); port != "" && port != "443" {
						host = net.JoinHostPort(strings.Trim(host, "[]"), port)
					}
					http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
					return true
				}
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "Startship: HTTPS is required on the dashboard domain; TLS certificate is not ready yet.", http.StatusServiceUnavailable)
				return true
			},
			Wake:     a.wakeProject,
			Activity: a.projectRequest,
			Traffic: func(t router.Traffic) {
				a.observeCanary(t)
				a.projectActivity(t.ProjectID)
				a.observeTraffic(t)
				a.traffic.record(t.ProjectID, t.Method, t.Route, t.Status, t.Duration, t.Time)
			},
			Event:   a.recordFirewallEvent,
			Observe: a.observeFirewall,
			Ban:     a.recordFirewallBan,
		}, options)
		_, port, _ := net.SplitHostPort(config.Env("STARTSHIP_HTTP_ADDR", ":80"))
		a.router.SetHTTPPort(port)
	})
	return a.router
}
func (a *Server) refresh() {
	a.routerRefresh.Lock()
	defer a.routerRefresh.Unlock()
	a.refreshTLSCertificates()
	if err := a.refreshLocked(); err != nil {
		log.Printf("firewall: refresh: %v", err)
	}
}
func (a *Server) refreshLocked() error {
	active, err := a.readyProjectOutputs()
	if err != nil {
		return err
	}
	targets := []Target{}
	var previewTargets []Target
	var previewClaims []previewRouteClaim
	previewWorkspaces := map[string]string{}
	routeWorkspace := map[string]string{}
	asleep := map[string]bool{}
	addresses := map[string][]string{}
	maintenance := map[string]router.MaintenancePolicy{}
	protection := map[string]router.ProtectionScope{}
	envByID := map[string]store.Environment{}
	prodEnvByProject := map[string]store.Environment{}
	envs, err := a.store.ActiveEnvironments()
	if err != nil {
		return err
	}
	for _, env := range envs {
		envByID[env.ID] = env
		if env.Production {
			prodEnvByProject[env.ProjectID] = env
		}
	}
	for _, p := range a.store.List("projects", "") {
		asleep[p.ID] = p.Sleeping
	}
	for _, p := range a.store.List("previews", "") {
		asleep[p.ID] = p.Sleeping
		addresses[p.ID] = nil
	}
	for _, r := range a.store.List("routes", "") {
		if !a.committedEnvironmentRoute(r) {
			continue
		}
		app, err := a.store.Get(r.AppID)
		if err != nil {
			continue
		}
		d, _ := a.store.Get(app.Active)
		port := r.Port
		if port == 0 {
			port = app.Port
		}
		projectID := r.ProjectID
		if projectID == "" {
			projectID = app.ProjectID
		}
		if projectID == "" {
			projectID = app.Parent
		}
		if (app.BuildType != "compose" || app.Port > 0 && port == app.Port) &&
			(d.ReleaseID == "" || active.allows(d, projectID, app.EnvironmentID)) {
			targets = append(targets, Target{Route: r, Deployment: d, Port: port})
		}
		project, err := a.store.Get(projectID)
		if err == nil {
			ws := project.WorkspaceID
			if ws == "" {
				ws = project.Parent
			}
			routeWorkspace[r.ID] = ws
			envID := r.EnvironmentID
			if envID == "" {
				envID = app.EnvironmentID
			}
			var routeEnv store.Environment
			var hasEnv bool
			if envID != "" {
				routeEnv, hasEnv = envByID[envID]
			} else {
				routeEnv, hasEnv = prodEnvByProject[projectID]
			}
			if hasEnv {
				protection[r.ID] = router.ProtectionScope{Project: projectID, Environment: routeEnv.ID, Preview: routeEnv.Kind == "preview"}
				if cfg := routeEnv.MaintenanceConfig(); cfg.Enabled {
					maintenance[r.ID] = router.MaintenancePolicy{
						Enabled:           true,
						Headline:          cfg.Headline,
						Message:           cfg.Message,
						RetryAfterSeconds: cfg.RetryAfterSeconds,
						ETA:               cfg.ETA,
						BypassPrefixes:    cfg.ParseBypassPrefixes(),
						BypassToken:       cfg.BypassToken,
						ProjectName:       project.Name,
						EnvironmentName:   routeEnv.Name,
					}
				}
			}
			if app.EnvironmentID != "" || app.BuildType == "compose" {
				continue
			}
			for _, preview := range a.previews(projectID) {
				if !project.Previews || project.PreviewNamespace == "" {
					continue
				}
				release, e := a.store.Get(preview.Active)
				if e != nil || release.Status != "running" {
					continue
				}
				pr := r
				pr.ID, pr.ProjectID = r.ID+":"+preview.ID, preview.ID
				pr.EnvironmentID = preview.ID
				pr.Host = previewHost(project, preview, r.Host)
				pr.CertificateID, pr.ForceHTTPS = "", false
				if _, ok := canonicalHostname(pr.Host); !ok {
					continue
				}
				pr.ForceHTTPS = r.ForceHTTPS
				pr.CertificateID = r.CertificateID
				for _, id := range release.ContainerReleases {
					pd, e := a.store.Get(id)
					if e == nil && pd.AppID == app.ID && pd.Status == "running" && active.allows(pd, projectID, preview.ID) {
						previewTargets = append(previewTargets, Target{Route: pr, Deployment: pd, Port: port})
						previewClaims = append(previewClaims, previewRouteClaim{pr.ID, r.ID, ws, preview.ID, pr.Host, pr.PathPrefix})
						previewWorkspaces[pr.ID] = ws
						protection[pr.ID] = router.ProtectionScope{Project: projectID, Environment: preview.ID, Preview: true}
					}
				}
			}
		}
	}
	accepted, err := a.syncPreviewClaims(previewClaims)
	if err != nil {
		return err
	}
	for _, t := range previewTargets {
		if !accepted[t.Route.ID] {
			continue
		}
		pr := &t.Route
		ws := previewWorkspaces[pr.ID]
		if c := a.storedCertificate(pr.Host); c != nil && c.WorkspaceID == ws {
			pr.CertificateID = c.ID
		} else {
			if a.acmeSettings().Email != "" && (pr.CertificateID != "" || pr.ForceHTTPS || a.https) {
				go a.ensurePreviewCertificate(pr.ProjectID, ws, pr.Host)
			}
			pr.CertificateID, pr.ForceHTTPS = "", false
		}
		targets = append(targets, t)
		routeWorkspace[pr.ID] = ws
		address := previewRouteURL(*pr)
		if !slices.Contains(addresses[pr.ProjectID], address) {
			addresses[pr.ProjectID] = append(addresses[pr.ProjectID], address)
		}
	}
	for _, t := range a.recipeAppTargets() {
		targets = append(targets, t)
		routeWorkspace[t.Route.ID] = t.Route.WorkspaceID
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Route.ID < targets[j].Route.ID })
	policies := map[string]*firewall.Engine{}
	for _, ws := range routeWorkspace {
		if _, ok := policies[ws]; ok {
			continue
		}
		p, lists, err := a.loadFirewall(ws)
		if err != nil {
			return err
		}
		a.firewall.mu.Lock()
		if a.firewall.states == nil {
			a.firewall.states = map[string]*firewall.State{}
		}
		if a.firewall.states[ws] == nil {
			a.firewall.states[ws] = firewall.NewState()
		}
		state := a.firewall.states[ws]
		a.firewall.mu.Unlock()
		engine, err := firewall.Compile(p, lists, state)
		if err != nil {
			return err
		}
		policies[ws] = engine
	}
	canaries, err := a.canaryRoutes(targets, protection)
	if err != nil {
		return err
	}
	configured, err := a.store.AllEnvironmentRoutingRules()
	if err != nil {
		return err
	}
	byEnvironment := make(map[string]*router.RoutingRules, len(configured))
	for id, raw := range configured {
		view, err := decodeRoutingRules(raw)
		if err != nil {
			return err
		}
		byEnvironment[id], err = router.CompileRoutingRules(view.Rules)
		if err != nil {
			return err
		}
	}
	var routingRules map[string]*router.RoutingRules
	for id, scope := range protection {
		if rules := byEnvironment[scope.Environment]; rules != nil {
			if routingRules == nil {
				routingRules = make(map[string]*router.RoutingRules)
			}
			routingRules[id] = rules
		}
	}
	a.publicRouter().Update(router.Snapshot{Targets: targets, RouteWorkspace: routeWorkspace, Policies: policies, Asleep: asleep, Maintenance: maintenance, Protection: protection, Canaries: canaries, RoutingRules: routingRules})
	for id, values := range addresses {
		p, err := a.store.Get(id)
		if err != nil || slices.Equal(p.Addresses, values) {
			continue
		}
		body, _ := json.Marshal(values)
		if _, err := a.store.DB.Exec("UPDATE records SET body=jsonb_set(body::jsonb,'{addresses}',?::jsonb)::text WHERE id=?", string(body), id); err != nil {
			return err
		}
		if p, err = a.store.Get(id); err == nil {
			a.store.Notify(p)
		}
	}
	a.firewall.mu.Lock()
	for ws := range policies {
		a.firewall.states[ws].ClearBans()
	}
	a.firewall.mu.Unlock()
	return nil
}
func (a *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.publicRouter().ServeHTTP(w, r) }
