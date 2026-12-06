package router

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/sammwyy/startship/internal/pipeline"
)

func applyRepositoryRoutes(w http.ResponseWriter, r *http.Request, deploy pipeline.Deploy) (*http.Request, bool) {
	for _, rule := range deploy.Headers {
		if params := pipeline.MatchRoute(rule.Source, r.URL.Path); params != nil {
			for _, header := range rule.Headers {
				w.Header().Set(header.Key, header.Value)
			}
		}
	}
	for _, rule := range deploy.Redirects {
		if params := pipeline.MatchRoute(rule.Source, r.URL.Path); params != nil {
			to := pipeline.RouteDestination(rule.Destination, params)
			code := rule.StatusCode
			if code == 0 {
				code = http.StatusTemporaryRedirect
			}
			http.Redirect(w, r, to, code)
			return r, true
		}
	}
	for _, rule := range deploy.Rewrites {
		if params := pipeline.MatchRoute(rule.Source, r.URL.Path); params != nil {
			to, err := url.ParseRequestURI(pipeline.RouteDestination(rule.Destination, params))
			if err != nil || to.IsAbs() || !strings.HasPrefix(to.Path, "/") || strings.HasPrefix(to.Path, "//") {
				continue
			}
			r = r.Clone(r.Context())
			r.URL.Path, r.URL.RawPath = to.Path, to.RawPath
			if to.RawQuery != "" {
				if r.URL.RawQuery != "" {
					r.URL.RawQuery += "&"
				}
				r.URL.RawQuery += to.RawQuery
			}
			return r, false
		}
	}
	return r, false
}
