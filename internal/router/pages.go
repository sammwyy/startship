package router

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/firewall"
	"github.com/sammwyy/startship/internal/store"
)

const (
	MaintenanceBypassHeader = "X-Startship-Maintenance-Bypass"
	MaintenanceBypassQuery  = "startship_bypass"
	defaultRetryAfter       = 300
)

// MaintenancePolicy defines runtime maintenance behavior for a route.
type MaintenancePolicy struct {
	Enabled           bool
	Headline          string
	Message           string
	RetryAfterSeconds int
	ETA               string
	BypassPrefixes    []netip.Prefix
	BypassToken       string
	ProjectName       string
	EnvironmentName   string
}

func (p MaintenancePolicy) clone() MaintenancePolicy {
	out := p
	if len(p.BypassPrefixes) > 0 {
		out.BypassPrefixes = append([]netip.Prefix(nil), p.BypassPrefixes...)
	}
	return out
}

func (p MaintenancePolicy) effectiveHeadline() string {
	if s := strings.TrimSpace(p.Headline); s != "" {
		return s
	}
	return store.DefaultMaintenanceHeadline
}

func (p MaintenancePolicy) effectiveMessage() string {
	if s := strings.TrimSpace(p.Message); s != "" {
		return s
	}
	return store.DefaultMaintenanceMessage
}

func (p MaintenancePolicy) effectiveRetryAfter(now time.Time) int {
	if p.RetryAfterSeconds > 0 {
		return p.RetryAfterSeconds
	}
	if p.ETA != "" {
		if t, err := time.Parse(time.RFC3339, p.ETA); err == nil {
			if delta := int(t.Sub(now).Seconds()); delta > 0 {
				if delta < 60 {
					return 60
				}
				return delta
			}
		}
	}
	return defaultRetryAfter
}

func (a *Router) maintenanceBypassed(r *http.Request, policy MaintenancePolicy) bool {
	if policy.BypassToken != "" {
		want := []byte(policy.BypassToken)
		if hdr := r.Header.Get(MaintenanceBypassHeader); len(hdr) == len(want) && subtle.ConstantTimeCompare([]byte(hdr), want) == 1 {
			return true
		}
		if q := r.URL.Query().Get(MaintenanceBypassQuery); len(q) == len(want) && subtle.ConstantTimeCompare([]byte(q), want) == 1 {
			return true
		}
	}
	if len(policy.BypassPrefixes) > 0 {
		ip, _ := firewall.ResolveClient(r.RemoteAddr, r.Header, a.options.TrustedProxies, nil)
		if addr, err := netip.ParseAddr(ip); err == nil {
			addr = addr.Unmap()
			for _, prefix := range policy.BypassPrefixes {
				if prefix.Contains(addr) {
					return true
				}
			}
		}
	}
	return false
}

func newRayID() string {
	var id [12]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// wantsJSON returns true when the request's Accept header explicitly prefers
// application/json (or +json) over text/html.
func wantsJSON(r *http.Request) bool {
	accept := strings.TrimSpace(r.Header.Get("Accept"))
	if accept == "" {
		return false
	}
	jsonQ := -1.0
	htmlQ := -1.0
	for _, part := range strings.Split(accept, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		media, params, _ := strings.Cut(part, ";")
		media = strings.ToLower(strings.TrimSpace(media))
		q := 1.0
		for _, param := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = parsed
				}
			}
		}
		if q <= 0 {
			continue
		}
		switch {
		case media == "application/json" || strings.HasSuffix(media, "+json"):
			if q > jsonQ {
				jsonQ = q
			}
		case media == "text/html" || media == "application/xhtml+xml":
			if q > htmlQ {
				htmlQ = q
			}
		}
	}
	return jsonQ > 0 && jsonQ >= htmlQ
}

func writeMaintenanceResponse(w http.ResponseWriter, r *http.Request, policy MaintenancePolicy) {
	now := time.Now().UTC()
	retryAfter := policy.effectiveRetryAfter(now)
	ray := newRayID()
	headline := policy.effectiveHeadline()
	message := policy.effectiveMessage()

	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Startship-Maintenance", "1")
	w.Header().Set("X-Startship-Ray", ray)

	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":      http.StatusServiceUnavailable,
			"error":       "service_unavailable",
			"maintenance": true,
			"headline":    headline,
			"message":     message,
			"retry_after": retryAfter,
			"eta":         policy.ETA,
			"request_id":  ray,
		})
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(RenderMaintenanceHTML(policy, r.Host, ray, retryAfter)))
}

func errorCodeSlug(status int) string {
	switch status {
	case http.StatusBadGateway:
		return "bad_gateway"
	case http.StatusServiceUnavailable:
		return "service_unavailable"
	case http.StatusGatewayTimeout:
		return "gateway_timeout"
	default:
		return "proxy_error"
	}
}

func errorBadgeLabel(status int) string {
	switch status {
	case http.StatusBadGateway:
		return "502 · BAD GATEWAY"
	case http.StatusServiceUnavailable:
		return "503 · SERVICE UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "504 · GATEWAY TIMEOUT"
	default:
		return fmt.Sprintf("%d · PROXY ERROR", status)
	}
}

func writeProxyError(w http.ResponseWriter, r *http.Request, status int, title, detail string) {
	ray := newRayID()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Startship-Ray", ray)

	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     status,
			"error":      errorCodeSlug(status),
			"title":      title,
			"message":    detail,
			"request_id": ray,
		})
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(RenderErrorHTML(status, title, detail, r.Host, ray)))
}

func formatRetryWindow(seconds int) string {
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	if seconds < 3600 {
		mins := seconds / 60
		if mins == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", mins)
	}
	hours := seconds / 3600
	if hours == 1 {
		return "1 hour"
	}
	return fmt.Sprintf("%d hours", hours)
}

func escapeMultiline(s string) string {
	return strings.ReplaceAll(html.EscapeString(s), "\n", "<br>")
}

const startshipMarkSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="28" height="28" viewBox="0 0 512 512" role="img" aria-label="Startship"><path fill="currentColor" fill-rule="evenodd" d="M200.01 95.16Q208.99 74.17 220.69 72.53Q232.39 70.88 246.81 88.58L285.07 135.53Q296.95 150.1 315.67 151.8L375.99 157.26Q398.73 159.32 403.91 169.94Q409.09 180.56 396.71 199.75L363.88 250.64Q354.52 265.16 357.28 281.8Q329.04 305.5 293 328.02Q217.8 375.01 152.86 389.25Q151.16 383.2 150.69 374.83L147.34 314.36Q146.3 295.59 132.15 283.21L86.56 243.34Q69.38 228.31 71.43 216.67Q73.48 205.03 94.76 196.79L151.24 174.91Q168.77 168.12 176.17 150.84ZM489.44 122.94C520.09 171.99 440.43 277.06 311.5 357.63C182.57 438.19 53.22 463.73 22.56 414.67C1.83 381.49 31.57 322.67 92.9 263.15L112.84 280.6C72.4 323.07 53.69 363.13 68.11 386.21C91.69 423.95 194.92 401.97 298.69 337.13C402.46 272.28 467.47 189.13 443.89 151.4C430.14 129.4 389.31 127.69 337.09 142.95L316.64 141.1Q303.6 139.92 294.94 130.52C387.49 91.34 466.38 86.04 489.44 122.94ZM301.4 236.72C299.02 219.83 289.66 207.18 280.48 208.47C271.3 209.76 265.78 224.5 268.15 241.39C270.53 258.28 279.89 270.93 289.07 269.64C298.25 268.35 303.77 253.61 301.4 236.72ZM222.94 247.75C220.57 230.85 211.2 218.21 202.03 219.5C192.85 220.79 187.33 235.53 189.7 252.42C192.08 269.31 201.44 281.95 210.62 280.66C219.8 279.37 225.32 264.64 222.94 247.75ZM368.56 331.76 371.31 343.83Q376.37 366.08 367.87 374.29Q359.37 382.5 337.31 376.66L311.99 369.96Q314.59 368.36 317.19 366.74Q344.63 349.59 368.56 331.76Z"/></svg>`

// RenderMaintenanceHTML builds the responsive Startship-branded 503 maintenance page.
func RenderMaintenanceHTML(policy MaintenancePolicy, host, ray string, retryAfter int) string {
	var meta strings.Builder
	if host != "" {
		fmt.Fprintf(&meta, `<div class="meta-item"><span class="meta-label">Host</span><span class="meta-value">%s</span></div>`, html.EscapeString(host))
	}
	if policy.EnvironmentName != "" {
		fmt.Fprintf(&meta, `<div class="meta-item"><span class="meta-label">Environment</span><span class="meta-value">%s</span></div>`, html.EscapeString(policy.EnvironmentName))
	}
	if policy.ETA != "" {
		fmt.Fprintf(&meta, `<div class="meta-item"><span class="meta-label">Estimated return</span><span class="meta-value">%s</span></div>`, html.EscapeString(policy.ETA))
	}
	if retryAfter > 0 {
		fmt.Fprintf(&meta, `<div class="meta-item"><span class="meta-label">Retry window</span><span class="meta-value">%s</span></div>`, html.EscapeString(formatRetryWindow(retryAfter)))
	}
	return renderBrandedPage(brandedPageParams{
		PageTitle: policy.effectiveHeadline() + " · Startship",
		Badge:     "503 · MAINTENANCE",
		Headline:  policy.effectiveHeadline(),
		Message:   policy.effectiveMessage(),
		MetaHTML:  meta.String(),
		Ray:       ray,
	})
}

// RenderErrorHTML builds a responsive Startship-branded proxy error page (502/503/504).
func RenderErrorHTML(status int, title, detail, host, ray string) string {
	var meta strings.Builder
	if host != "" {
		fmt.Fprintf(&meta, `<div class="meta-item"><span class="meta-label">Host</span><span class="meta-value">%s</span></div>`, html.EscapeString(host))
	}
	fmt.Fprintf(&meta, `<div class="meta-item"><span class="meta-label">Status</span><span class="meta-value">HTTP %d</span></div>`, status)
	return renderBrandedPage(brandedPageParams{
		PageTitle: fmt.Sprintf("%d %s · Startship", status, title),
		Badge:     errorBadgeLabel(status),
		Headline:  title,
		Message:   detail,
		MetaHTML:  meta.String(),
		Ray:       ray,
	})
}

type brandedPageParams struct {
	PageTitle string
	Badge     string
	Headline  string
	Message   string
	MetaHTML  string
	Ray       string
}

func renderBrandedPage(p brandedPageParams) string {
	metaSection := ""
	if p.MetaHTML != "" {
		metaSection = `<div class="meta">` + p.MetaHTML + `</div>`
	}
	rayFooter := ""
	if p.Ray != "" {
		rayFooter = fmt.Sprintf(`<span class="ray">Request ID <code>%s</code></span>`, html.EscapeString(p.Ray))
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<title>%s</title>
<style>
:root {
  --ss-lime: #BEF264;
  --ss-lime-ink: #4D7C0F;
  --ss-bg: #0D1112;
  --ss-panel: #13191B;
  --ss-surface: #192124;
  --ss-line: rgba(255, 255, 255, 0.09);
  --ss-text: #F4F7F5;
  --ss-muted: #94A3A8;
  --ss-badge-bg: rgba(190, 242, 100, 0.14);
  --ss-badge-fg: #BEF264;
  --ss-btn-bg: #BEF264;
  --ss-btn-fg: #0D1112;
  --ss-mark: #BEF264;
}
@media (prefers-color-scheme: light) {
  :root {
    --ss-bg: #F5F7F4;
    --ss-panel: #FFFFFF;
    --ss-surface: #F2F5F0;
    --ss-line: rgba(13, 17, 18, 0.10);
    --ss-text: #0D1112;
    --ss-muted: #526066;
    --ss-badge-bg: rgba(77, 124, 15, 0.11);
    --ss-badge-fg: #4D7C0F;
    --ss-btn-bg: #0D1112;
    --ss-btn-fg: #FFFFFF;
    --ss-mark: #4D7C0F;
  }
}
* { box-sizing: border-box; }
html, body { height: 100%%; margin: 0; }
body {
  font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  background: radial-gradient(900px 420px at 50%% -10%%, rgba(190, 242, 100, 0.10), transparent 65%%), var(--ss-bg);
  color: var(--ss-text);
  display: grid;
  place-items: center;
  padding: 24px;
  -webkit-font-smoothing: antialiased;
}
.card {
  width: min(560px, 100%%);
  background: var(--ss-panel);
  border: 1px solid var(--ss-line);
  border-radius: 16px;
  padding: 28px;
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.28);
}
.top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 22px;
}
.brand {
  display: inline-flex;
  align-items: center;
  gap: 10px;
  font-weight: 600;
  font-size: 14px;
  letter-spacing: -0.01em;
  color: var(--ss-text);
}
.brand svg { color: var(--ss-mark); flex: 0 0 auto; }
.badge {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.04em;
  padding: 5px 9px;
  border-radius: 6px;
  background: var(--ss-badge-bg);
  color: var(--ss-badge-fg);
}
h1 {
  margin: 0 0 10px;
  font-size: clamp(22px, 3vw, 28px);
  line-height: 1.2;
  letter-spacing: -0.025em;
  font-weight: 600;
}
.message {
  margin: 0;
  font-size: 15px;
  line-height: 1.6;
  color: var(--ss-muted);
}
.meta {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px 16px;
  margin-top: 22px;
  padding: 14px;
  border-radius: 10px;
  background: var(--ss-surface);
  border: 1px solid var(--ss-line);
}
@media (max-width: 480px) {
  .meta { grid-template-columns: 1fr; }
}
.meta-item { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
.meta-label {
  font-size: 11px;
  text-transform: uppercase;
  letter-spacing: 0.05em;
  color: var(--ss-muted);
}
.meta-value {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12.5px;
  color: var(--ss-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-top: 24px;
  padding-top: 18px;
  border-top: 1px solid var(--ss-line);
}
.btn {
  appearance: none;
  border: 0;
  border-radius: 8px;
  padding: 9px 14px;
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
  background: var(--ss-btn-bg);
  color: var(--ss-btn-fg);
}
.btn:hover { opacity: 0.9; }
.ray {
  font-size: 12px;
  color: var(--ss-muted);
}
.ray code {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  color: var(--ss-text);
}
</style>
</head>
<body>
<main class="card" role="main">
  <div class="top">
    <span class="brand">%s<span>Startship</span></span>
    <span class="badge">%s</span>
  </div>
  <h1>%s</h1>
  <p class="message">%s</p>
  %s
  <div class="footer">
    <button class="btn" type="button" onclick="window.location.reload()">Try again</button>
    %s
  </div>
</main>
</body>
</html>
`,
		html.EscapeString(p.PageTitle),
		startshipMarkSVG,
		html.EscapeString(p.Badge),
		html.EscapeString(p.Headline),
		escapeMultiline(p.Message),
		metaSection,
		rayFooter,
	)
}
