package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const testFaviconSVG = `<svg xmlns="http://www.w3.org/2000/svg"><circle r="2"/></svg>`

func TestExtractFavicon(t *testing.T) {
	for _, tt := range []struct {
		name string
		link string
		path string
	}{
		{"icon", `<link rel="ICON" href="/mark.svg">`, "/mark.svg"},
		{"shortcut", `<link href="mark.svg" rel="shortcut icon">`, "/page/mark.svg"},
		{"apple", `<link rel="apple-touch-icon" href="/touch.svg">`, "/touch.svg"},
		{"default", "", "/favicon.ico"},
		{"invalid type", `<link rel="icon" href="/invalid">`, "/favicon.ico"},
		{"large image", `<link rel="icon" href="/large">`, "/favicon.ico"},
		{"cross origin", `<link rel="icon" href="OUTSIDE/icon">`, "/favicon.ico"},
		{"cross origin redirect", `<link rel="icon" href="/redirect">`, "/favicon.ico"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("extractor contacted a different origin")
				w.Write([]byte(testFaviconSVG))
			}))
			defer outside.Close()
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/":
					http.Redirect(w, r, "/page/", http.StatusFound)
				case "/page/":
					w.Write([]byte(strings.ReplaceAll(tt.link, "OUTSIDE", outside.URL)))
				case tt.path:
					w.Write([]byte(testFaviconSVG))
				case "/invalid":
					w.Header().Set("Content-Type", "image/png")
					w.Write([]byte("<html>not an image</html>"))
				case "/large":
					w.Write(bytes.Repeat([]byte("a"), maxFaviconBytes+1))
				case "/redirect":
					http.Redirect(w, r, outside.URL, http.StatusFound)
				default:
					w.WriteHeader(404)
				}
			}))
			defer app.Close()
			origin, _ := url.Parse(app.URL)
			if image := extractFavicon(t.Context(), origin, app.Client().Transport); string(image.body) != testFaviconSVG || image.mediaType != "image/svg+xml" {
				t.Errorf("unexpected icon: %+v", image)
			}
		})
	}
}

func TestProjectIconAPI(t *testing.T) {
	f := newRBACFixture(t)
	path := "projects/" + f.project.ID + "/icon"
	accountRequest(t, f.h, "GET", path, "", f.alice, 404)
	accountRequest(t, f.h, "PUT", path, `{"type":"symbol","symbol":"A"}`, f.bob, 404)
	accountRequest(t, f.h, "PUT", path, `{"type":"favicon","source":"https://example.com"}`, f.alice, 400)
	accountRequest(t, f.h, "PATCH", "projects/"+f.project.ID, `{"project_icon":{"type":"favicon"}}`, f.alice, 400)
	symbol := decodeBody[Record](t, accountRequest(t, f.h, "PUT", path, `{"type":"symbol","symbol":" 🚀 "}`, f.alice, 200).Body.Bytes())
	if symbol.ProjectIcon == nil || symbol.ProjectIcon.Type != "symbol" || symbol.ProjectIcon.Symbol != "🚀" {
		t.Fatalf("unexpected symbol: %+v", symbol.ProjectIcon)
	}
	app := Record{ID: "web-app", Kind: "apps", Name: "Web", Owner: f.aliceID, Parent: f.project.ID, ProjectID: f.project.ID, Port: 8080}
	if err := f.a.store.Save(app); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, f.h, "PUT", "projects/"+f.second.ID+"/icon", `{"type":"favicon","source":"web-app"}`, f.alice, 400)
	favicon := decodeBody[Record](t, accountRequest(t, f.h, "PUT", path, `{"type":"favicon","source":"web-app"}`, f.alice, 200).Body.Bytes())
	if favicon.ProjectIcon == nil || favicon.ProjectIcon.Source != app.ID {
		t.Fatalf("unexpected favicon settings: %+v", favicon.ProjectIcon)
	}
	accountRequest(t, f.h, "GET", path, "", f.alice, 404)
	if _, err := f.a.store.DB.Exec("INSERT INTO project_favicons VALUES(?,?,?,?,?,?)",
		favicon.ID, favicon.ProjectIcon.Revision, "", 0, "image/svg+xml", []byte(testFaviconSVG)); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, f.h, "GET", path, "", f.bob, 404)
	accountRequest(t, f.h, "POST", path, "", f.alice, 409)
	w := accountRequest(t, f.h, "GET", path, "", f.alice, 200)
	if w.Body.String() != testFaviconSVG || w.Header().Get("Content-Type") != "image/svg+xml" ||
		w.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
		t.Fatalf("unexpected favicon response: %v %q", w.Header(), w.Body.String())
	}
	cleared := decodeBody[Record](t, accountRequest(t, f.h, "PUT", path, `{"type":"default"}`, f.alice, 200).Body.Bytes())
	if cleared.ProjectIcon != nil {
		t.Fatalf("icon was not cleared: %+v", cleared.ProjectIcon)
	}
	accountRequest(t, f.h, "GET", path, "", f.alice, 404)
}
