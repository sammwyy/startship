package web

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestProductionDashboard(t *testing.T) {
	handler := Handler()
	index := httptest.NewRecorder()
	handler.ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	if index.Code != http.StatusOK || !strings.Contains(index.Body.String(), "type=\"module\"") || strings.Contains(index.Body.String(), "/src/main.tsx") {
		t.Fatalf("dashboard must serve the Vite production entrypoint: %d %s", index.Code, index.Body.String())
	}
	if index.Header().Get("Cache-Control") != "no-cache" {
		t.Fatal("dashboard entrypoint must revalidate after upgrades")
	}
	assets, err := fs.Glob(files, "dist/assets/*.js")
	if err != nil || len(assets) == 0 {
		t.Fatalf("missing production scripts: %v", err)
	}
	for _, name := range assets {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, strings.TrimPrefix(name, "dist"), nil))
		if r.Code != http.StatusOK || r.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatalf("production script unavailable or not immutable: %s", name)
		}
	}
	for _, path := range []string{"/src/main.tsx", "/package.json", "/app.js"} {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		if r.Code != http.StatusNotFound {
			t.Fatalf("development source exposed at %s", path)
		}
	}
}

func TestProductionDashboardBrandKit(t *testing.T) {
	handler := Handler()
	get := func(path string) string {
		t.Helper()
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		if r.Code != http.StatusOK || r.Body.Len() == 0 {
			t.Fatalf("brand asset unavailable: %s (%d)", path, r.Code)
		}
		return r.Body.String()
	}
	index := get("/")
	if !strings.Contains(index, `property="og:image" content="/og-image.png"`) {
		t.Error("dashboard does not link to the local Startship social image")
	}
	if !strings.HasPrefix(get("/og-image.png"), "\x89PNG\r\n\x1a\n") {
		t.Error("dashboard social image is not a PNG")
	}
	for _, path := range []string{"/favicon.svg", "/favicon.ico", "/apple-touch-icon.png", "/site.webmanifest", "/tokens.css"} {
		if !strings.Contains(index, `href="`+path+`"`) {
			t.Errorf("dashboard does not link to %s", path)
		}
		get(path)
	}
	var manifest struct {
		Icons []struct{ Src string }
	}
	if err := json.Unmarshal([]byte(get("/site.webmanifest")), &manifest); err != nil {
		t.Fatal(err)
	}
	base := &url.URL{Path: "/site.webmanifest"}
	icons := make(map[string]bool)
	for _, icon := range manifest.Icons {
		parsed, err := base.Parse(icon.Src)
		if err != nil || parsed.Host != "" || parsed.Scheme != "" {
			t.Fatalf("manifest icon is not a local URL: %q", icon.Src)
		}
		icons[parsed.Path] = true
	}
	for _, path := range []string{"/android-chrome-192x192.png", "/android-chrome-512x512.png", "/maskable-512x512.png"} {
		if !icons[path] {
			t.Errorf("manifest does not link to %s", path)
		}
		get(path)
	}
	if get("/logo-brand.svg") != string(BrandLogo) {
		t.Error("dashboard and protection pages must use the same brand logo")
	}
	for _, path := range []string{"/logo-currentcolor.svg", "/mark-currentcolor.svg", "/logo-on-light.svg"} {
		get(path)
	}
}
