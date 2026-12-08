package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestCanarySelection(t *testing.T) {
	stable := Target{Deployment: store.Record{ID: "stable"}, Port: 80}
	rule := CanaryRoute{Deployment: store.Record{ID: "candidate", ReleaseID: "release"}, Port: 81, Sticky: true, HeaderOverride: true}
	for _, tc := range []struct {
		name           string
		weight         int
		header, cookie string
		want           bool
	}{
		{"zero", 0, "", "release.1", false},
		{"all", 100, "", "release.99", true},
		{"force canary", 0, "canary", "", true},
		{"force stable", 100, "stable", "", false},
		{"sticky canary", 30, "", "release.29", true},
		{"sticky stable", 30, "", "release.30", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "https://example.com/", nil)
			req.Header.Set(canaryHeader, tc.header)
			req.AddCookie(&http.Cookie{Name: canaryCookie, Value: tc.cookie})
			req.AddCookie(&http.Cookie{Name: "session", Value: "test"})
			rule.Weight = tc.weight
			selected, forward, useCanary := rule.selectTarget(w, req, stable)
			if useCanary != tc.want || (selected.Port == 81) != tc.want {
				t.Fatalf("selected %+v, canary %t, want canary %t", selected, useCanary, tc.want)
			}
			if forward.Header.Get(canaryHeader) != "" || forward.Header.Get("Cookie") != "session=test" ||
				w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("forward = %+v, response = %+v", forward.Header, w.Header())
			}
			if tc.weight == 30 {
				cookies := w.Result().Cookies()
				if len(cookies) != 1 || cookies[0].Value != tc.cookie || !cookies[0].Secure || !cookies[0].HttpOnly {
					t.Fatalf("sticky cookies = %+v", cookies)
				}
			}
		})
	}
	rule.Sticky, rule.HeaderOverride, rule.Weight = false, false, 40
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(canaryHeader, "stable")
	var selected int
	for range 1000 {
		if _, _, useCanary := rule.selectTarget(httptest.NewRecorder(), req, stable); useCanary {
			selected++
		}
	}
	if selected < 300 || selected > 500 {
		t.Fatalf("40%% split routed %d/1000 requests to canary", selected)
	}
}
