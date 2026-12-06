package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestMaintenanceModeHTMLAndJSON(t *testing.T) {
	r, calls, healthy := setup(t, activePolicy(), Hooks{}, nil)
	snap := healthy
	snap.Maintenance = map[string]MaintenancePolicy{
		"route": {
			Enabled:           true,
			Headline:          "Database upgrade <v2>",
			Message:           "Line one\nLine two",
			RetryAfterSeconds: 600,
			ETA:               "15 minutes",
			EnvironmentName:   "Production",
		},
	}
	r.Update(snap)

	// HTML default response
	req := httptest.NewRequest("GET", "http://app.test/", nil)
	req.Host = "app.test"
	req.RemoteAddr = "198.51.100.10:1234"
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	if w.Header().Get("Retry-After") != "600" {
		t.Fatalf("Retry-After = %q, want 600", w.Header().Get("Retry-After"))
	}
	if w.Header().Get("X-Startship-Maintenance") != "1" {
		t.Fatalf("missing X-Startship-Maintenance header")
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("Content-Type = %q", w.Header().Get("Content-Type"))
	}
	body := w.Body.String()
	if !strings.Contains(body, "Database upgrade &lt;v2&gt;") || !strings.Contains(body, "Line one<br>Line two") || !strings.Contains(body, "15 minutes") {
		t.Fatalf("unexpected HTML body: %s", body)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream called %d times during maintenance", calls.Load())
	}

	// JSON content negotiation
	reqJSON := httptest.NewRequest("GET", "http://app.test/api/ping", nil)
	reqJSON.Host = "app.test"
	reqJSON.RemoteAddr = "198.51.100.10:1234"
	reqJSON.Header.Set("Accept", "application/json")
	wJSON := httptest.NewRecorder()
	r.ServeHTTP(wJSON, reqJSON)

	if wJSON.Code != http.StatusServiceUnavailable {
		t.Fatalf("json status = %d", wJSON.Code)
	}
	if !strings.Contains(wJSON.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("json Content-Type = %q", wJSON.Header().Get("Content-Type"))
	}
	var payload map[string]any
	if err := json.Unmarshal(wJSON.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["maintenance"] != true || payload["headline"] != "Database upgrade <v2>" || payload["retry_after"] != float64(600) {
		t.Fatalf("unexpected JSON payload: %+v", payload)
	}

	// HEAD returns headers with no body
	reqHead := httptest.NewRequest("HEAD", "http://app.test/", nil)
	reqHead.Host = "app.test"
	reqHead.RemoteAddr = "198.51.100.10:1234"
	wHead := httptest.NewRecorder()
	r.ServeHTTP(wHead, reqHead)
	if wHead.Code != http.StatusServiceUnavailable || wHead.Body.Len() != 0 || wHead.Header().Get("Retry-After") != "600" {
		t.Fatalf("HEAD status=%d len=%d retry=%q", wHead.Code, wHead.Body.Len(), wHead.Header().Get("Retry-After"))
	}
}

func TestMaintenanceBypassIPAndToken(t *testing.T) {
	r, calls, healthy := setup(t, activePolicy(), Hooks{}, nil)
	r.options.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	snap := healthy
	snap.Maintenance = map[string]MaintenancePolicy{
		"route": {
			Enabled:        true,
			BypassPrefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")},
			BypassToken:    "adm-secret-99",
		},
	}
	r.Update(snap)

	// Non-bypassed IP & wrong token -> 503
	req := httptest.NewRequest("GET", "http://app.test/?startship_bypass=wrong", nil)
	req.Host = "app.test"
	req.RemoteAddr = "198.51.100.5:4444"
	req.Header.Set(MaintenanceBypassHeader, "also-wrong")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable || calls.Load() != 0 {
		t.Fatalf("wrong bypass got status=%d calls=%d", w.Code, calls.Load())
	}

	// Bypass via CIDR (through trusted proxy X-Forwarded-For)
	reqCIDR := httptest.NewRequest("GET", "http://app.test/", nil)
	reqCIDR.Host = "app.test"
	reqCIDR.RemoteAddr = "10.0.0.1:4444"
	reqCIDR.Header.Set("X-Forwarded-For", "203.0.113.42")
	wCIDR := httptest.NewRecorder()
	r.ServeHTTP(wCIDR, reqCIDR)
	if wCIDR.Code != http.StatusOK || wCIDR.Header().Get(MaintenanceBypassHeader) != "1" || calls.Load() != 1 {
		t.Fatalf("CIDR bypass got status=%d header=%q calls=%d", wCIDR.Code, wCIDR.Header().Get(MaintenanceBypassHeader), calls.Load())
	}

	// Bypass via header token
	reqHdr := httptest.NewRequest("GET", "http://app.test/", nil)
	reqHdr.Host = "app.test"
	reqHdr.RemoteAddr = "198.51.100.5:4444"
	reqHdr.Header.Set(MaintenanceBypassHeader, "adm-secret-99")
	wHdr := httptest.NewRecorder()
	r.ServeHTTP(wHdr, reqHdr)
	if wHdr.Code != http.StatusOK || wHdr.Header().Get(MaintenanceBypassHeader) != "1" || calls.Load() != 2 {
		t.Fatalf("header bypass got status=%d calls=%d", wHdr.Code, calls.Load())
	}

	// Bypass via query token
	reqQ := httptest.NewRequest("GET", "http://app.test/?startship_bypass=adm-secret-99", nil)
	reqQ.Host = "app.test"
	reqQ.RemoteAddr = "198.51.100.5:4444"
	wQ := httptest.NewRecorder()
	r.ServeHTTP(wQ, reqQ)
	if wQ.Code != http.StatusOK || wQ.Header().Get(MaintenanceBypassHeader) != "1" || calls.Load() != 3 {
		t.Fatalf("query bypass got status=%d calls=%d", wQ.Code, calls.Load())
	}
}

func TestMaintenanceDoesNotWakeSleepingProject(t *testing.T) {
	wakes := 0
	r, _, healthy := setup(t, activePolicy(), Hooks{
		Wake: func(context.Context, string) error {
			wakes++
			return nil
		},
	}, nil)
	snap := healthy
	snap.Asleep = map[string]bool{"project": true}
	snap.Maintenance = map[string]MaintenancePolicy{
		"route": {Enabled: true},
	}
	r.Update(snap)

	w := request(r, "GET", "/", "", "")
	if w.Code != http.StatusServiceUnavailable || wakes != 0 {
		t.Fatalf("status=%d wakes=%d, want 503 and 0 wakes", w.Code, wakes)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBrandedProxyErrors502And504HTMLAndJSON(t *testing.T) {
	r, _, healthy := setup(t, activePolicy(), Hooks{
		Remote: func(store.Record, int) http.RoundTripper {
			return roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, context.DeadlineExceeded
			})
		},
	}, nil)

	// 504 Gateway Timeout on remote timeout
	snapTimeout := healthy
	snapTimeout.Targets = append([]Target(nil), healthy.Targets...)
	snapTimeout.Targets[0].Deployment.RemoteRuntime = "node-1"
	r.Update(snapTimeout)

	reqHTML := httptest.NewRequest("GET", "http://app.test/slow", nil)
	reqHTML.Host = "app.test"
	reqHTML.RemoteAddr = "198.51.100.9:1111"
	wHTML := httptest.NewRecorder()
	r.ServeHTTP(wHTML, reqHTML)
	if wHTML.Code != http.StatusGatewayTimeout || !strings.Contains(wHTML.Body.String(), "504 · GATEWAY TIMEOUT") || wHTML.Header().Get("X-Startship-Ray") == "" {
		t.Fatalf("504 HTML: status=%d body=%s", wHTML.Code, wHTML.Body.String())
	}

	reqJSON := httptest.NewRequest("GET", "http://app.test/slow", nil)
	reqJSON.Host = "app.test"
	reqJSON.RemoteAddr = "198.51.100.9:1111"
	reqJSON.Header.Set("Accept", "application/json")
	wJSON := httptest.NewRecorder()
	r.ServeHTTP(wJSON, reqJSON)
	if wJSON.Code != http.StatusGatewayTimeout || !strings.Contains(wJSON.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("504 JSON: status=%d ct=%q", wJSON.Code, wJSON.Header().Get("Content-Type"))
	}
	var payload map[string]any
	if err := json.Unmarshal(wJSON.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["error"] != "gateway_timeout" || payload["status"] != float64(504) {
		t.Fatalf("504 JSON payload = %+v", payload)
	}

	// 502 Bad Gateway when deployment is not running
	snapDown := healthy
	snapDown.Targets = append([]Target(nil), healthy.Targets...)
	snapDown.Targets[0].Deployment.Status = "failed"
	r.Update(snapDown)

	req502 := httptest.NewRequest("GET", "http://app.test/", nil)
	req502.Host = "app.test"
	req502.RemoteAddr = "198.51.100.9:1111"
	req502.Header.Set("Accept", "application/json")
	w502 := httptest.NewRecorder()
	r.ServeHTTP(w502, req502)
	if w502.Code != http.StatusBadGateway || !strings.Contains(w502.Body.String(), `"bad_gateway"`) {
		t.Fatalf("502 JSON: status=%d body=%s", w502.Code, w502.Body.String())
	}
}
