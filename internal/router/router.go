// Package router owns the public HTTP data plane. The daemon publishes snapshots
// and receives observations through hooks; dashboard/API state stays in server.
package router

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sammwyy/startship/internal/firewall"
	"github.com/sammwyy/startship/internal/routing"
	"github.com/sammwyy/startship/internal/store"
)

type Target = routing.Target
type Snapshot struct {
	Asleep         map[string]bool
	Targets        []Target
	RouteWorkspace map[string]string
	Policies       map[string]*firewall.Engine
	Maintenance    map[string]MaintenancePolicy
	Protection     map[string]ProtectionScope
	Canaries       map[string]CanaryRoute
	RoutingRules   map[string]*RoutingRules
}
type Traffic struct {
	ProjectID, Method, Route   string
	WorkspaceID, EnvironmentID string
	Status                     int
	Duration                   time.Duration
	Time                       time.Time
	CanaryRollout              string
	CanaryVariant              bool
	CanaryEnvironment          string
}
type Ban struct {
	WorkspaceID, IP  string
	Seconds          int
	RuleID, RuleName string
}
type Hooks struct {
	Wake                func(context.Context, string) error
	Activity            func(string) func()
	Challenge           func(http.ResponseWriter, *http.Request) bool
	Dashboard           func(http.ResponseWriter, *http.Request) bool
	Traffic             func(Traffic)
	Event               func(firewall.Event)
	Observe             func(workspace string, request *firewall.Request, decision firewall.Decision)
	Ban                 func(Ban) error
	Remote              func(store.Record, int) http.RoundTripper
	ReadProtection      func(ProtectionScope) (store.Protection, error)
	ProtectionAccess    func(ProtectionScope, string) bool
	ProtectionDashboard func() string
	Inspected           func(projectID, environmentID string)
}
type Options struct {
	TrustedProxies []netip.Prefix
	GeoIP          firewall.GeoIP
	HTTPSPort      string
}
type Router struct {
	snapshot       atomic.Pointer[Snapshot]
	httpsPort      atomic.Value
	httpPort       atomic.Value
	trustedProxies atomic.Pointer[[]netip.Prefix]
	protection     protectionGate
	hooks          Hooks
	options        Options
	inspector      *Inspector
}

func New(hooks Hooks, options Options) *Router {
	options.TrustedProxies = append([]netip.Prefix(nil), options.TrustedProxies...)
	r := &Router{hooks: hooks, options: options}
	r.inspector = newInspector(func(project, environment string) {
		if r.hooks.Inspected != nil {
			r.hooks.Inspected(project, environment)
		}
	})
	r.protection.init()
	r.SetHTTPPort("")
	r.SetHTTPSPort(options.HTTPSPort)
	r.Update(Snapshot{})
	return r
}

// Inspector exposes the request capture rings fed by ServeHTTP.
func (r *Router) Inspector() *Inspector { return r.inspector }

func (r *Router) SetHTTPPort(port string) {
	r.httpPort.Store(port)
}

func (r *Router) SetHTTPSPort(port string) {
	r.httpsPort.Store(port)
}

func (r *Router) HTTPSPort() string {
	return r.httpsPort.Load().(string)
}

func (r *Router) SetTrustedProxies(proxies []netip.Prefix) {
	copied := append([]netip.Prefix(nil), proxies...)
	r.trustedProxies.Store(&copied)
}

func (r *Router) getTrustedProxies() []netip.Prefix {
	if p := r.trustedProxies.Load(); p != nil {
		return *p
	}
	return r.options.TrustedProxies
}

// Update takes ownership of copies of the routing slices and maps. Engines are immutable.
func (r *Router) Update(s Snapshot) {
	copy := Snapshot{
		Targets:        append([]Target(nil), s.Targets...),
		RouteWorkspace: map[string]string{},
		Policies:       map[string]*firewall.Engine{},
		Asleep:         map[string]bool{},
		Maintenance:    map[string]MaintenancePolicy{},
		Protection:     map[string]ProtectionScope{},
		Canaries:       maps.Clone(s.Canaries),
		RoutingRules:   maps.Clone(s.RoutingRules),
	}
	for id, asleep := range s.Asleep {
		copy.Asleep[id] = asleep
	}
	for id, ws := range s.RouteWorkspace {
		copy.RouteWorkspace[id] = ws
	}
	for ws, e := range s.Policies {
		copy.Policies[ws] = e
	}
	for id, m := range s.Maintenance {
		copy.Maintenance[id] = m.clone()
	}
	for id, scope := range s.Protection {
		copy.Protection[id] = scope
	}
	r.snapshot.Store(&copy)
}

func (r *Router) UpdateEnvironmentRoutingRules(environment string, rules *RoutingRules) {
	for {
		old := r.snapshot.Load()
		next := *old
		next.RoutingRules = maps.Clone(old.RoutingRules)
		for id, scope := range old.Protection {
			if scope.Environment != environment {
				continue
			}
			if rules == nil {
				delete(next.RoutingRules, id)
			} else {
				if next.RoutingRules == nil {
					next.RoutingRules = make(map[string]*RoutingRules)
				}
				next.RoutingRules[id] = rules
			}
		}
		if len(next.RoutingRules) == 0 {
			next.RoutingRules = nil
		}
		if r.snapshot.CompareAndSwap(old, &next) {
			return
		}
	}
}

func (a *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.hooks.Challenge != nil && a.hooks.Challenge(w, r) {
		return
	}
	if r.TLS != nil {
		r.Header.Set("X-Forwarded-Proto", "https")
	}
	if a.hooks.Dashboard != nil && a.hooks.Dashboard(w, r) {
		return
	}
	snapshot := a.snapshot.Load()
	if snapshot == nil {
		http.Error(w, "Startship: no route configured for this address.", 404)
		return
	}
	t := routing.MatchRoute(snapshot.Targets, r.Host, r.URL.Path)
	if t == nil {
		http.Error(w, "Startship: no route configured for this address.", 404)
		return
	}
	target := *t
	credentials := takeProtectionCredentials(r)
	if target.Route.ForceHTTPS && r.TLS == nil {
		host := strings.Trim(routing.NormalizeHost(target.Route.Host), "[]")
		port := a.HTTPSPort()
		if port != "" && port != "443" {
			host = net.JoinHostPort(host, port)
		} else if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		u := url.URL{Scheme: "https", Host: host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
		http.Redirect(w, r, u.String(), http.StatusMovedPermanently)
		return
	}
	started := time.Now()
	workspace := snapshot.RouteWorkspace[target.Route.ID]
	observed := &responseWriter{ResponseWriter: w}
	w = observed
	inspectProject, inspectEnvironment := inspectionScope(target, snapshot.Protection[target.Route.ID])
	if c := a.startCapture(r, inspectProject, inspectEnvironment); c != nil {
		if c.bodies {
			observed.body = &bytes.Buffer{}
		}
		defer a.finishCapture(c, observed, started)
	}
	var rollout CanaryRoute
	var canary bool
	defer func() {
		if a.hooks.Traffic != nil {
			a.hooks.Traffic(Traffic{
				ProjectID: target.Route.ProjectID, Method: r.Method, Route: target.Route.Host + target.Route.PathPrefix,
				WorkspaceID: workspace, EnvironmentID: targetEnvironment(target), Status: observed.statusCode(),
				Duration: time.Since(started), Time: time.Now(),
				CanaryRollout: rollout.Deployment.ReleaseID, CanaryVariant: canary, CanaryEnvironment: rollout.EnvironmentID,
			})
		}
	}()
	if engine := snapshot.Policies[workspace]; engine != nil {
		release, ok := a.enforce(w, r, target, workspace, engine)
		if !ok {
			return
		}
		defer release()
	}
	if a.protect(w, r, target, snapshot.Protection[target.Route.ID], credentials) {
		return
	}
	if policy, ok := snapshot.Maintenance[target.Route.ID]; ok && policy.Enabled {
		if a.maintenanceBypassed(r, policy) {
			w.Header().Set("X-Startship-Maintenance-Bypass", "1")
		} else {
			writeMaintenanceResponse(w, r, policy)
			return
		}
	}
	if a.hooks.Activity != nil {
		if done := a.hooks.Activity(target.Route.ProjectID); done != nil {
			defer done()
		}
	}
	snapshot = a.snapshot.Load()
	if snapshot.Asleep[target.Route.ProjectID] {
		start := time.Now()
		if a.hooks.Wake == nil || a.hooks.Wake(r.Context(), target.Route.ProjectID) != nil {
			writeProxyError(w, r, http.StatusServiceUnavailable, "Project failed to wake", "The sleeping application could not be started in time. Try again in a moment.")
			return
		}
		snapshot = a.snapshot.Load()
		t = routing.MatchRoute(snapshot.Targets, r.Host, r.URL.Path)
		if t == nil {
			http.Error(w, "Startship: no route configured for this address.", 404)
			return
		}
		target = *t
		if a.protect(w, r, target, snapshot.Protection[target.Route.ID], credentials) {
			return
		}
		w.Header().Set("X-Startship-Woke", fmt.Sprint(time.Since(start).Milliseconds()))
	}
	var ruleResult RoutingResult
	if rules := snapshot.RoutingRules[target.Route.ID]; rules != nil {
		ruleResult = rules.evaluate(r.URL)
		if redirect := ruleResult.Redirect; redirect != nil {
			w.Header().Set("Location", redirect.Location)
			w.WriteHeader(redirect.Status)
			return
		}
	}
	rollout = snapshot.Canaries[target.Route.ID]
	if rollout.Deployment.ID != "" {
		target, r, canary = rollout.selectTarget(w, r, target)
	}
	d := target.Deployment
	if d.Status != "running" {
		writeProxyError(w, r, http.StatusBadGateway, "Deployment unavailable", "This container does not have a healthy running deployment yet.")
		return
	}
	if ruleResult.upstream != nil {
		r = r.Clone(r.Context())
		r.URL.Path, r.URL.RawPath = ruleResult.upstream.Path, ruleResult.upstream.RawPath
		r.URL.RawQuery, r.URL.ForceQuery = ruleResult.upstream.RawQuery, ruleResult.upstream.ForceQuery
	} else if target.Route.StripPrefix {
		r = r.Clone(r.Context())
		u := *r.URL
		r.URL = &u
		r.URL.Path = routing.Stripped(r.URL.Path, target.Route.PathPrefix)
		r.URL.RawPath = ""
	}
	if d.Pipeline != nil {
		var redirected bool
		r, redirected = applyRepositoryRoutes(w, r, d.Pipeline.Deploy)
		if redirected {
			return
		}
	}
	if d.StaticDir != "" {
		clean := path.Clean("/" + r.URL.Path)
		file := filepath.Join(d.StaticDir, filepath.FromSlash(clean))
		resolved, err := filepath.EvalSymlinks(file)
		if err == nil {
			rel, e := filepath.Rel(d.StaticDir, resolved)
			if e != nil || !safeRoot(rel) {
				http.Error(w, "Forbidden", 403)
				return
			}
		}
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		etag := sha256.Sum256([]byte(d.ID + ":" + clean))
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, etag))
		if len(ruleResult.Headers) != 0 {
			mutateResponseHeaders(w.Header(), w.Header(), ruleResult.Headers, w.Header().Get("Cache-Control") == "private, no-store")
		}
		if ruleResult.upstream != nil {
			f, err := os.Open(file)
			if err == nil {
				defer f.Close()
				if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
					http.ServeContent(w, r, info.Name(), info.ModTime(), f)
					return
				}
			}
		}
		if _, err = os.Stat(file); os.IsNotExist(err) {
			http.ServeFile(w, r, filepath.Join(d.StaticDir, "index.html"))
			return
		}
		http.FileServer(http.Dir(d.StaticDir)).ServeHTTP(w, r)
		return
	}
	if d.IP == "" && d.RemoteRuntime == "" {
		writeProxyError(w, r, http.StatusBadGateway, "Application unavailable", "No reachable container endpoint is registered for this deployment.")
		return
	}
	host := d.IP
	if d.RemoteRuntime != "" {
		host = "remote.startship.invalid"
	}
	upstream, _ := url.Parse("http://" + net.JoinHostPort(host, fmt.Sprint(target.Port)))
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	if d.RemoteRuntime != "" {
		if a.hooks.Remote == nil {
			writeProxyError(w, r, http.StatusBadGateway, "Node agent unavailable", "The remote node agent hosting this deployment is currently unreachable.")
			return
		}
		proxy.Transport = a.hooks.Remote(d, target.Port)
		if proxy.Transport == nil {
			writeProxyError(w, r, http.StatusBadGateway, "Node agent unavailable", "The remote node agent hosting this deployment is currently unreachable.")
			return
		}
	}
	proxy.Rewrite = func(pr *httputil.ProxyRequest) { pr.SetURL(upstream); pr.Out.Host = pr.In.Host; pr.SetXForwarded() }
	proxy.Director = nil
	private := w.Header().Get("Cache-Control") == "private, no-store"
	if private || len(ruleResult.Headers) != 0 {
		proxy.ModifyResponse = func(response *http.Response) error {
			if private {
				response.Header.Del("Cache-Control")
			}
			mutateResponseHeaders(w.Header(), response.Header, ruleResult.Headers, private)
			return nil
		}
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		var max *http.MaxBytesError
		if errors.As(err, &max) {
			blocked(w, 413, 0)
			return
		}
		projectID := target.Route.ProjectID
		if projectID == "" {
			projectID = d.ProjectID
		}
		log.Printf("proxy: upstream unavailable: host=%q target=%q project=%q deployment=%q: %q", r.Host, upstream.String(), projectID, d.ID, err)
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			writeProxyError(w, r, http.StatusGatewayTimeout, "Gateway timeout", "The upstream application took too long to respond.")
			return
		}
		writeProxyError(w, r, http.StatusBadGateway, "Upstream unavailable", "The upstream application did not accept the connection or closed it unexpectedly.")
	}
	proxy.ServeHTTP(w, r)
}

// inspectionScope prefers the resolved environment so production routes
// without an explicit environment share the production environment's ring.
func inspectionScope(target Target, scope ProtectionScope) (string, string) {
	project, environment := scope.Project, scope.Environment
	if project == "" {
		project = target.Route.ProjectID
	}
	if environment == "" {
		environment = targetEnvironment(target)
	}
	return project, environment
}

func targetEnvironment(target Target) string {
	if target.Deployment.PreviewID != "" {
		return target.Deployment.PreviewID
	}
	if target.Route.EnvironmentID != "" {
		return target.Route.EnvironmentID
	}
	return target.Deployment.EnvironmentID
}

func safeRoot(root string) bool {
	return !filepath.IsAbs(root) && root != ".." && !strings.HasPrefix(filepath.Clean(root), ".."+string(filepath.Separator))
}

type responseWriter struct {
	http.ResponseWriter
	status   int
	written  int64
	hijacked bool
	body     *bytes.Buffer
}

func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *responseWriter) statusCode() int {
	if w.status == 0 {
		return 200
	}
	return w.status
}
func (w *responseWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != 101 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *responseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(b)
	w.written += int64(n)
	if w.body != nil {
		if room := InspectorBodyLimit - w.body.Len(); room > 0 {
			w.body.Write(b[:min(n, room)])
		}
	}
	return n, err
}
func (w *responseWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.hijacked = true
	return http.NewResponseController(w.ResponseWriter).Hijack()
}
