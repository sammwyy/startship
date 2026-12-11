package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sammwyy/startship/internal/store"
	"golang.org/x/net/html"
)

const maxFaviconBytes = 256 << 10

var (
	errFaviconUnavailable = errors.New("no favicon found in a running HTTP container")
	errFaviconBusy        = errors.New("favicon extraction is busy; try again")
	errIconChanged        = errors.New("project icon settings changed; try again")
	faviconWorkers        = make(chan struct{}, 4)
)

type projectIconInput struct {
	Type   string `json:"type"`
	Symbol string `json:"symbol"`
	Source string `json:"source"`
}

type faviconImage struct {
	mediaType string
	body      []byte
}

func (a *Server) projectIconAPI(w http.ResponseWriter, r *http.Request, x *access, id string) {
	if r.Method == http.MethodPut {
		if _, err := bufferMutationBody(w, r, 4096); err != nil {
			fail(w, 400, "invalid project icon settings")
			return
		}
		a.transferMu.Lock()
		defer a.transferMu.Unlock()
	}
	p, err := a.store.Get(id)
	if err != nil || p.Kind != "projects" || !x.visible(p) {
		fail(w, 404, "project not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !x.productionAllows(p, "project.view") || p.ProjectIcon == nil || p.ProjectIcon.Type != "favicon" {
			fail(w, 404, "favicon unavailable")
			return
		}
		image, err := a.projectFavicon(r.Context(), p, false)
		if err != nil {
			fail(w, 404, "favicon unavailable")
			return
		}
		w.Header().Set("Content-Type", image.mediaType)
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Write(image.body)
	case http.MethodPut, http.MethodPost:
		if !x.can(p, "project.settings") || !x.productionAllows(p, "project.settings") {
			forbidden(w)
			return
		}
		if r.Method == http.MethodPost {
			if p.ProjectIcon == nil || p.ProjectIcon.Type != "favicon" {
				fail(w, 400, "choose the favicon icon type first")
				return
			}
			if _, err := a.projectFavicon(r.Context(), p, true); err != nil {
				status := 503
				if errors.Is(err, errIconChanged) || errors.Is(err, errFaviconUnavailable) {
					status = 409
				}
				fail(w, status, err.Error())
				return
			}
			p, err = a.store.Get(p.ID)
			if err != nil {
				fail(w, 404, "project not found")
				return
			}
			reply(w, 200, x.publicRecord(p))
			return
		}

		var in projectIconInput
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
			fail(w, 400, "invalid project icon settings")
			return
		}
		var icon *store.ProjectIcon
		switch in.Type {
		case "default":
		case "symbol":
			in.Symbol = strings.TrimSpace(in.Symbol)
			if in.Symbol == "" || utf8.RuneCountInString(in.Symbol) > 8 || strings.ContainsFunc(in.Symbol, unicode.IsControl) {
				fail(w, 400, "enter an icon symbol of up to 8 characters")
				return
			}
			icon = &store.ProjectIcon{Type: in.Type, Symbol: in.Symbol, Revision: randomID()}
		case "favicon":
			if in.Source != "" {
				app, err := a.store.Get(in.Source)
				if err != nil || !projectFaviconApp(app, p.ID) {
					fail(w, 400, "choose an HTTP container from this project's production environment")
					return
				}
			}
			icon = &store.ProjectIcon{Type: in.Type, Source: in.Source, Revision: randomID()}
		default:
			fail(w, 400, "icon type must be default, symbol or favicon")
			return
		}
		if err := a.store.Tx(func(tx *store.Tx) error {
			current, err := tx.Get(p.ID)
			if err != nil {
				return err
			}
			current.ProjectIcon = icon
			if _, err := tx.Exec("DELETE FROM project_favicons WHERE project_id=?", p.ID); err != nil {
				return err
			}
			p = current
			return tx.Save(current)
		}); err != nil {
			fail(w, 500, "could not save project icon")
			return
		}
		reply(w, 200, x.publicRecord(p))
	default:
		w.Header().Set("Allow", "GET, PUT, POST")
		fail(w, 405, "method not allowed")
	}
}

func projectFaviconApp(app Record, id string) bool {
	return app.Kind == "apps" && app.ProjectID == id && app.EnvironmentID == "" &&
		app.Port > 0 && app.Port <= 65535 && (app.Pipeline == nil || !app.Pipeline.Deploy.Static)
}

func (a *Server) projectFavicon(ctx context.Context, p Record, refresh bool) (faviconImage, error) {
	var image faviconImage
	icon := *p.ProjectIcon
	if !refresh {
		var release string
		var retryAfter int64
		err := a.store.DB.QueryRowContext(ctx, "SELECT release_id,retry_after,media_type,image FROM project_favicons WHERE project_id=? AND revision=?",
			p.ID, icon.Revision).Scan(&release, &retryAfter, &image.mediaType, &image.body)
		if err == nil {
			if len(image.body) != 0 {
				return image, nil
			}
			if release == p.Active && retryAfter > time.Now().Unix() {
				return faviconImage{}, errFaviconUnavailable
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return faviconImage{}, errFaviconUnavailable
		}
	}
	if p.Active == "" || p.Sleeping || p.MaintenanceStopped {
		return faviconImage{}, errFaviconUnavailable
	}
	select {
	case faviconWorkers <- struct{}{}:
		defer func() { <-faviconWorkers }()
	case <-ctx.Done():
		return faviconImage{}, errFaviconUnavailable
	default:
		return faviconImage{}, errFaviconBusy
	}
	image = a.extractProjectFavicon(ctx, p, icon.Source)
	if ctx.Err() != nil || (refresh && len(image.body) == 0) {
		return faviconImage{}, errFaviconUnavailable
	}
	if refresh {
		a.transferMu.Lock()
		defer a.transferMu.Unlock()
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		current, err := tx.Get(p.ID)
		if err != nil || current.ProjectIcon == nil || current.ProjectIcon.Revision != icon.Revision ||
			current.Active != p.Active || current.WorkspaceID != p.WorkspaceID {
			return errIconChanged
		}
		if refresh {
			icon.Revision = randomID()
			current.ProjectIcon = &icon
			if err := tx.Save(current); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`INSERT INTO project_favicons(project_id,revision,release_id,retry_after,media_type,image)
			VALUES(?,?,?,?,?,?) ON CONFLICT(project_id) DO UPDATE SET revision=excluded.revision,
			release_id=excluded.release_id,retry_after=excluded.retry_after,media_type=excluded.media_type,image=excluded.image
			WHERE excluded.image IS NOT NULL OR project_favicons.image IS NULL`,
			p.ID, icon.Revision, p.Active, time.Now().Add(time.Minute).Unix(), image.mediaType, image.body)
		return err
	})
	if errors.Is(err, errIconChanged) {
		return faviconImage{}, err
	}
	if err != nil {
		return faviconImage{}, errors.New("could not cache project favicon")
	}
	if len(image.body) == 0 {
		return faviconImage{}, errFaviconUnavailable
	}
	return image, nil
}

func (a *Server) extractProjectFavicon(ctx context.Context, p Record, source string) faviconImage {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	release, err := a.store.Get(p.Active)
	if err != nil || release.Kind != "releases" || release.ProjectID != p.ID || release.Status != "running" {
		return faviconImage{}
	}
	outputs, err := a.readyProjectOutputs()
	if err != nil {
		return faviconImage{}
	}
	for _, id := range release.ContainerReleases {
		if ctx.Err() != nil {
			break
		}
		d, err := a.store.Get(id)
		if err != nil || d.Kind != "deployments" || d.Status != "running" || d.ReleaseID != release.ID ||
			d.StaticDir != "" || d.MaintenanceStopped || d.Port < 1 || d.Port > 65535 ||
			(source != "" && d.AppID != source) || !outputs.allows(d, p.ID, "") {
			continue
		}
		host := "remote.startship.invalid"
		var transport http.RoundTripper
		if d.RemoteRuntime != "" {
			transport = a.remoteTransport(d, d.Port)
			if transport == nil {
				continue
			}
		} else {
			ip, err := netip.ParseAddr(d.IP)
			if err != nil || !ip.IsPrivate() {
				continue
			}
			host = ip.String()
			transport = &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32 << 10}
		}
		origin := &url.URL{Scheme: "http", Host: net.JoinHostPort(host, fmt.Sprint(d.Port))}
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		image := extractFavicon(probe, origin, transport)
		stop()
		if len(image.body) != 0 {
			return image
		}
	}
	return faviconImage{}
}

func extractFavicon(ctx context.Context, origin *url.URL, transport http.RoundTripper) faviconImage {
	sameOrigin := func(u *url.URL) bool {
		return u.Scheme == origin.Scheme && u.Host == origin.Host && u.User == nil
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 4 || !sameOrigin(req.URL) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	get := func(u *url.URL, limit int64) ([]byte, *url.URL) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, u
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, u
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return nil, res.Request.URL
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
		if err != nil || int64(len(body)) > limit {
			return nil, res.Request.URL
		}
		return body, res.Request.URL
	}
	page, base := get(origin, 512<<10)
	var candidates []string
	tokens := html.NewTokenizer(bytes.NewReader(page))
	for len(candidates) < 8 {
		token := tokens.Next()
		if token == html.ErrorToken {
			break
		}
		if token != html.StartTagToken && token != html.SelfClosingTagToken {
			continue
		}
		el := tokens.Token()
		if el.Data != "link" {
			continue
		}
		var rel, href string
		for _, attr := range el.Attr {
			switch attr.Key {
			case "rel":
				rel = attr.Val
			case "href":
				href = strings.TrimSpace(attr.Val)
			}
		}
		for _, word := range strings.Fields(strings.ToLower(rel)) {
			if href != "" && (word == "icon" || word == "apple-touch-icon") {
				candidates = append(candidates, href)
				break
			}
		}
	}
	candidates = append(candidates, "/favicon.ico")
	for _, href := range candidates {
		u, err := base.Parse(href)
		if err != nil || !sameOrigin(u) {
			continue
		}
		data, _ := get(u, maxFaviconBytes)
		if media := faviconMediaType(data); media != "" {
			return faviconImage{media, data}
		}
	}
	return faviconImage{}
}

func faviconMediaType(data []byte) string {
	switch media := http.DetectContentType(data); media {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/x-icon", "image/vnd.microsoft.icon", "image/bmp":
		return media
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	for {
		token, err := decoder.Token()
		if err != nil {
			return ""
		}
		if start, ok := token.(xml.StartElement); ok {
			if start.Name.Space == "http://www.w3.org/2000/svg" && start.Name.Local == "svg" {
				return "image/svg+xml"
			}
			return ""
		}
	}
}
