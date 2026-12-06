package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sammwyy/startship/internal/pipeline"
)

func TestRepositoryRoutes(t *testing.T) {
	cfg := pipeline.Deploy{
		Headers:   []pipeline.HeaderRule{{Source: "/:path*", Headers: []pipeline.Header{{Key: "X-Project", Value: "example"}}}},
		Rewrites:  []pipeline.RouteRule{{Source: "/docs/:path*", Destination: "/manual/:path*?version=2"}},
		Redirects: []pipeline.RouteRule{{Source: "/old/:slug", Destination: "/new/:slug", StatusCode: 308}},
	}
	r := httptest.NewRequest("GET", "http://example.test/docs/a%20b/topic?test=1", nil)
	w := httptest.NewRecorder()
	resolved, redirected := applyRepositoryRoutes(w, r, cfg)
	if redirected || resolved.URL.EscapedPath() != "/manual/a%20b/topic" || resolved.URL.RawQuery != "test=1&version=2" || r.URL.Path != "/docs/a b/topic" || w.Header().Get("X-Project") != "example" {
		t.Fatalf("got %+v, redirected=%t, headers=%v", resolved.URL, redirected, w.Header())
	}
	w = httptest.NewRecorder()
	_, redirected = applyRepositoryRoutes(w, httptest.NewRequest("GET", "http://example.test/old/path", nil), cfg)
	if !redirected || w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "/new/path" {
		t.Fatalf("unexpected redirect: %d %v", w.Code, w.Header())
	}
}
