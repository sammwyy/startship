package router

import (
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

const canaryCookie = "__startship_canary"
const canaryHeader = "X-Startship-Release"

type CanaryRoute struct {
	Deployment             store.Record
	EnvironmentID          string
	Port, Weight           int
	Sticky, HeaderOverride bool
}

func (c CanaryRoute) selectTarget(w http.ResponseWriter, r *http.Request, stable Target) (Target, *http.Request, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	override := r.Header.Get(canaryHeader)
	cookies := r.Cookies()
	r = r.Clone(r.Context())
	r.Header.Del(canaryHeader)
	if c.Sticky {
		r.Header.Del("Cookie")
		for _, cookie := range cookies {
			if cookie.Name != canaryCookie {
				r.AddCookie(cookie)
			}
		}
	}
	useCanary := false
	switch {
	case c.HeaderOverride && override == "canary":
		useCanary = true
	case c.HeaderOverride && override == "stable":
	case c.Weight == 100:
		useCanary = true
	case c.Weight > 0:
		bucket := rand.IntN(100)
		if c.Sticky {
			prefix := c.Deployment.ReleaseID + "."
			for _, cookie := range cookies {
				if cookie.Name == canaryCookie && strings.HasPrefix(cookie.Value, prefix) {
					if n, err := strconv.Atoi(strings.TrimPrefix(cookie.Value, prefix)); err == nil && n >= 0 && n < 100 {
						bucket = n
						break
					}
				}
			}
			path := stable.Route.PathPrefix
			if path == "" {
				path = "/"
			}
			http.SetCookie(w, &http.Cookie{Name: canaryCookie, Value: prefix + strconv.Itoa(bucket),
				Path: path, HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteLaxMode})
		}
		useCanary = bucket < c.Weight
	}
	if useCanary {
		stable.Deployment, stable.Port = c.Deployment, c.Port
	}
	return stable, r, useCanary
}
