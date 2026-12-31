package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

const githubWebhookDiagnosticsPath = "system/github-app/webhook-diagnostics"

func TestGitHubAppWebhookDiagnosticsAccess(t *testing.T) {
	a := &Server{}
	p := strings.Split("api/"+githubWebhookDiagnosticsPath, "/")
	for _, tc := range []struct {
		method string
		admin  bool
		code   int
	}{
		{http.MethodGet, false, http.StatusForbidden},
		{http.MethodPost, true, http.StatusMethodNotAllowed},
		{http.MethodHead, true, http.StatusMethodNotAllowed},
	} {
		r := httptest.NewRequest(tc.method, "/api/"+githubWebhookDiagnosticsPath, nil)
		w := httptest.NewRecorder()
		if handled := a.githubSystemAPI(w, r, p, "", &access{admin: tc.admin}); !handled || w.Code != tc.code {
			t.Errorf("handled %t, got HTTP %d, want %d", handled, w.Code, tc.code)
		}
	}
}

func TestGitHubAppWebhookDiagnostics(t *testing.T) {
	f := newRBACFixture(t)
	accountRequest(t, f.h, http.MethodGet, githubWebhookDiagnosticsPath, "", f.alice, 403)
	accountRequest(t, f.h, http.MethodPost, githubWebhookDiagnosticsPath, "", f.root, 405)
	w := accountRequest(t, f.h, http.MethodGet, githubWebhookDiagnosticsPath, "", f.root, 409)
	if !strings.Contains(w.Body.String(), "configure the GitHub App first") {
		t.Fatal("missing configuration guidance", w.Body.String())
	}
	configureGitHubApp(t, f)
	f.a.setPublicWebhookURL("https://hooks.example.com")
	const expected = "https://hooks.example.com/_public/webhooks/github/app"
	const legacy = "https://user:pass@hooks.example.com/path?token=abc#frag"
	const delivery = `[{"id":135,"delivered_at":"2025-09-20T10:30:00Z","event":"pull_request","action":"opened","status":"OK","status_code":200,"duration":0.15,"redelivery":true,"request":{"payload":"private-payload","headers":{"Authorization":"private-header"}},"response":{"payload":"private-response"}}]`
	const failure = `[{"id":136,"delivered_at":"2025-09-21T10:30:00Z","event":"push","status":"Unauthorized","status_code":401}]`
	const timeout = `[{"event":"push","status":"timed out","status_code":0}]`
	for _, tc := range []struct {
		name, remoteURL, contentType, deliveries, state, guidance string
		code, deliveryCode                                        int
		urlMatches                                                bool
	}{
		{"mismatch with older success", legacy, "json", delivery, "mismatch", "may have targeted a different URL", 200, 200, false},
		{"mismatch hidden URL details", expected + "?token=abc", "json", delivery, "mismatch", "hidden from this check", 200, 200, false},
		{"mismatch content type", expected, "form", delivery, "mismatch", "Sync webhook URL", 200, 200, true},
		{"unauthorized", expected, "json", failure, "delivery_failed", "without dashboard authentication", 200, 401, true},
		{"timeout", expected, "json", timeout, "delivery_failed", "proxy routes it to Startship", 200, 0, true},
		{"no deliveries", expected, "json", "[]", "no_deliveries", "a push to a repository where the App is installed", 200, -1, true},
		{"success", expected, "json", delivery, "ok", "does not verify today’s URL", 200, 200, true},
		{"GitHub list error", expected, "json", "", "", "GitHub API returned HTTP 403", 502, -1, false},
		{"GitHub config error", "", "", "", "", "GitHub API returned HTTP 403", 502, -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.Method+" "+r.URL.RequestURI())
				mu.Unlock()
				if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); !ok || strings.Count(token, ".") != 2 {
					t.Error("expected App JWT authorization")
				}
				switch r.URL.Path {
				case "/app/hook/config":
					if tc.remoteURL == "" {
						http.Error(w, "super-secret", http.StatusForbidden)
						return
					}
					json.NewEncoder(w).Encode(map[string]string{
						"url": tc.remoteURL, "content_type": tc.contentType, "insecure_ssl": "0", "secret": "super-secret",
					})
				case "/app/hook/deliveries":
					if tc.deliveries == "" {
						http.Error(w, "private-payload", http.StatusForbidden)
						return
					}
					w.Write([]byte(tc.deliveries))
				default:
					http.NotFound(w, r)
				}
			}))
			defer api.Close()
			f.a.githubAPIBase = api.URL
			w := accountRequest(t, f.h, http.MethodGet, githubWebhookDiagnosticsPath, "", f.root, tc.code)
			wantRequests := []string{"GET /app/hook/config"}
			if tc.remoteURL != "" {
				wantRequests = append(wantRequests, "GET /app/hook/deliveries?per_page=1")
			}
			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(gotRequests, wantRequests) {
				t.Errorf("GitHub requests = %v, want %v", gotRequests, wantRequests)
			}
			for _, forbidden := range []string{"super-secret", "user:pass", "token=abc", "#frag", "private-payload", "private-header", "private-response"} {
				if strings.Contains(w.Body.String(), forbidden) {
					t.Errorf("response includes forbidden data %q", forbidden)
				}
			}
			if tc.code != http.StatusOK {
				if !strings.Contains(w.Body.String(), tc.guidance) {
					t.Errorf("unexpected error response: %s", w.Body)
				}
				return
			}
			d := decodeBody[githubWebhookDiagnostics](t, w.Body.Bytes())
			wantURL := expected
			if tc.remoteURL == legacy {
				wantURL = "https://hooks.example.com/path"
			}
			if d.ExpectedURL != expected || d.GitHubURL != wantURL || d.URLMatches != tc.urlMatches ||
				d.ContentType != tc.contentType || d.InsecureSSL != "0" ||
				d.ConfigMatches != (tc.urlMatches && tc.contentType == "json") || d.Status != tc.state ||
				d.Summary == "" || !strings.Contains(d.Guidance, tc.guidance) {
				t.Errorf("unexpected diagnostic: %+v", d)
			}
			if tc.deliveryCode < 0 {
				if d.LatestDelivery != nil {
					t.Errorf("expected no delivery, got %+v", d.LatestDelivery)
				}
			} else if got := d.LatestDelivery; got == nil || got.StatusCode != tc.deliveryCode || got.Succeeded != (tc.deliveryCode == 200) {
				t.Errorf("unexpected delivery: %+v", got)
			} else if got.Succeeded && (got.ID != 135 || got.DeliveredAt != "2025-09-20T10:30:00Z" || got.Event != "pull_request" ||
				got.Action != "opened" || got.Status != "OK" || got.Duration != 0.15 || !got.Redelivery) {
				t.Errorf("missing safe delivery information: %+v", got)
			}
		})
	}
}

func TestGitHubAppWebhookDiagnosticsSanitizeURL(t *testing.T) {
	for raw, want := range map[string]string{
		"": "",
		"http://localhost:8080/encoded%2Fpath?token=x#fragment": "http://localhost:8080/encoded%2Fpath",
		"ftp://ftp.example.com/path":                            "(invalid URL)",
		"not a URL":                                             "(invalid URL)",
		"https://%zz":                                           "(invalid URL)",
	} {
		if got := sanitizeDiagnosticURL(raw); got != want {
			t.Errorf("sanitize %q = %q, want %q", raw, got, want)
		}
	}
}
