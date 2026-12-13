package router

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"
)

func TestEnvironmentRoutingRules(t *testing.T) {
	r, calls, snapshot := setup(t, activePolicy(), Hooks{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Replaced", "upstream")
		w.Header().Set("X-Removed", "upstream")
		fmt.Fprint(w, r.Method+" "+r.URL.RequestURI())
	}))
	rules, err := CompileRoutingRules([]RoutingRule{
		{Kind: "redirect", Match: "wildcard", Path: "/old-blog/*", Target: "/blog/$1?src=old", PreserveQuery: true, Status: 308},
		{Kind: "rewrite", Match: "wildcard", Path: "/api/v1/*", Target: "/v1/$1"},
		{Kind: "redirect", Match: "exact", Path: "/api/v1/post", Target: "/shadowed", Status: 302},
		{Kind: "header", Match: "prefix", Path: "/api", Action: "set", Name: "X-Replaced", Value: "edge"},
		{Kind: "header", Match: "prefix", Path: "/api", Action: "append", Name: "X-Replaced", Value: "second"},
		{Kind: "header", Match: "exact", Path: "/api/v1/post", Action: "remove", Name: "X-Removed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot.RoutingRules = map[string]*RoutingRules{"route": rules}
	r.Update(snapshot)
	redirectPath := "/old-blog/posts/a%3Fb?a=1"
	dry, err := TestRoutingRules(rules, redirectPath, "GET")
	if err != nil || dry.Redirect == nil || dry.Redirect.Location != "/blog/posts/a%3Fb?src=old&a=1" {
		t.Fatalf("redirect test: %+v, %v", dry, err)
	}
	w := request(r, "GET", redirectPath, "", "")
	if w.Code != dry.Redirect.Status || w.Header().Get("Location") != dry.Redirect.Location || calls.Load() != 0 {
		t.Fatalf("live redirect: %d, %v, upstream calls: %d", w.Code, w.Header(), calls.Load())
	}
	path := "/api/v1/post?q=1"
	dry, err = TestRoutingRules(rules, path, "POST")
	if err != nil || dry.Rewrite == nil || dry.UpstreamPath != "/v1/post?q=1" || len(dry.Headers) != 3 {
		t.Fatalf("rewrite test: %+v, %v", dry, err)
	}
	w = request(r, "POST", path, "", "")
	if w.Code != 200 || w.Body.String() != "POST "+dry.UpstreamPath ||
		!reflect.DeepEqual(w.Header().Values("X-Replaced"), []string{"edge", "second"}) || w.Header().Get("X-Removed") != "" {
		t.Fatalf("live rewrite: %d, %v, %s", w.Code, w.Header(), w.Body)
	}
	w = request(r, "GET", "/apiary", "", "")
	if w.Header().Get("X-Replaced") != "upstream" {
		t.Fatalf("prefix matched outside its segment: %v", w.Header())
	}
	snapshot.RoutingRules = nil
	r.Update(snapshot)
	w = request(r, "GET", path, "", "")
	if w.Body.String() != "GET "+path || w.Header().Get("X-Replaced") != "upstream" {
		t.Fatalf("rules not cleared: %d, %v, %s", w.Code, w.Header(), w.Body)
	}
}

func TestRoutingRuleValidation(t *testing.T) {
	for _, target := range []string{"../blog", "https://example.test/blog"} {
		rules, err := CompileRoutingRules([]RoutingRule{{Kind: "redirect", Match: "exact", Path: "/old/post", Target: target, Status: 301}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := TestRoutingRules(rules, "/old/post", "GET")
		if err != nil || got.Redirect == nil || got.Redirect.Location != target {
			t.Errorf("redirect to %q: %+v (%v)", target, got, err)
		}
	}
	for _, target := range []string{"javascript:alert(1)", "//evil.test", "/%2Fevil.test", "/%5cevil.test", "https://user@evil.test", "https://$1.example.test", "/ok\r\nX-Evil: yes"} {
		_, err := CompileRoutingRules([]RoutingRule{{Kind: "redirect", Match: "wildcard", Path: "/*", Target: target, Status: 301}})
		if err == nil {
			t.Errorf("accepted invalid target %q", target)
		}
	}
	for _, pair := range [][2]string{{"X-Bad", "yes\r\nInjected: true"}, {"Bad Name", "yes"}, {"trANSfer-encoding", "chunked"}, {"Connection", "keep-alive"}} {
		_, err := CompileRoutingRules([]RoutingRule{{Kind: "header", Match: "exact", Path: "/", Action: "set", Name: pair[0], Value: pair[1]}})
		if err == nil {
			t.Errorf("accepted invalid header %q", pair)
		}
	}
	rules, err := CompileRoutingRules([]RoutingRule{{Kind: "redirect", Match: "wildcard", Path: "/old/*", Target: "/$1", Status: 307}})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/old/%2Fevil.test", "/old/%5cevil.test"} {
		if got, err := TestRoutingRules(rules, path, "GET"); err != nil || got.Redirect != nil {
			t.Errorf("unsafe capture %q redirected: %+v, %v", path, got, err)
		}
	}
	rules, err = CompileRoutingRules([]RoutingRule{{Kind: "redirect", Match: "wildcard", Path: "/old/*", Target: "$1", Status: 307}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := TestRoutingRules(rules, "/old/https://evil.test", "GET"); err != nil || got.Redirect != nil {
		t.Errorf("relative template redirected to a captured host: %+v, %v", got, err)
	}
}
