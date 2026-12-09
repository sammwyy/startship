package router

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func header(list []CapturedHeader, name string) (CapturedHeader, bool) {
	for _, h := range list {
		if strings.EqualFold(h.Name, name) {
			return h, true
		}
	}
	return CapturedHeader{}, false
}

func TestInspectorCaptureAndRedaction(t *testing.T) {
	var notified atomic.Int64
	r, _, _ := setup(t, activePolicy(), Hooks{Inspected: func(project, environment string) {
		if project != "project" || environment != "" {
			t.Errorf("notify %q %q", project, environment)
		}
		notified.Add(1)
	}}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "server-secret", Path: "/"})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Token", "upstream-secret")
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"received":%d,"access_token":"response-secret"}`, len(body))
	}))
	inspector := r.Inspector()
	request(r, "GET", "/before", "", "")
	if view := inspector.View("project", ""); len(view.Requests) != 0 || view.Enabled {
		t.Fatalf("captured while disabled: %+v", view)
	}
	inspector.Configure("project", "", InspectorSettings{Enabled: true})
	req := httptest.NewRequest("POST", "http://app.test/api/login?user=ana&api_key=query-secret&x=1", strings.NewReader(`{"user":"ana","password":"body-secret"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer header-secret")
	req.Header.Set("Cookie", "theme=dark; session=cookie-secret")
	req.Header.Set("X-Api-Key", "key-secret")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	view := inspector.View("project", "")
	if len(view.Requests) != 1 || notified.Load() < 2 {
		t.Fatalf("requests = %d, notified = %d", len(view.Requests), notified.Load())
	}
	e := view.Requests[0]
	if e.Method != "POST" || e.Path != "/api/login" || e.Status != 201 || e.Host != "app.test" || e.ResponseSize == 0 || e.RequestSize == 0 {
		t.Fatalf("summary %+v", e.RequestSummary)
	}
	if e.Query != "user=ana&api_key=%5Bredacted%5D&x=1" {
		t.Fatalf("query %q", e.Query)
	}
	if e.RequestBody != nil || e.ResponseBody != nil {
		t.Fatal("bodies captured while body capture was off")
	}
	for name, want := range map[string]string{"Authorization": redacted, "X-Api-Key": redacted, "Cookie": "theme=[redacted]; session=[redacted]", "Accept": "application/json"} {
		if h, _ := header(e.RequestHeaders, name); h.Value != want {
			t.Fatalf("%s = %q", name, h.Value)
		}
	}
	for name, want := range map[string]string{"Set-Cookie": "sid=[redacted]", "X-Upstream-Token": redacted} {
		if h, _ := header(e.ResponseHeaders, name); h.Value != want || !h.Redacted {
			t.Fatalf("%s = %+v", name, h)
		}
	}
	if reason := ReplayBlocker(e); !strings.Contains(reason, "body capture was off") {
		t.Fatalf("replay blocker %q", reason)
	}

	inspector.Configure("project", "", InspectorSettings{Enabled: true, CaptureBodies: true})
	r.ServeHTTP(httptest.NewRecorder(), func() *http.Request {
		req := httptest.NewRequest("POST", "http://app.test/api/login", strings.NewReader(`{"user":"ana","password":"body-secret","nested":{"client_secret":"x"}}`))
		req.Header.Set("Content-Type", "application/json")
		return req
	}())
	view = inspector.View("project", "")
	e = view.Requests[1]
	if e.RequestBody == nil || !e.RequestBody.Redacted || strings.Contains(e.RequestBody.Data, "body-secret") || strings.Contains(e.RequestBody.Data, `"x"`) || !strings.Contains(e.RequestBody.Data, `"user":"ana"`) {
		t.Fatalf("request body %+v", e.RequestBody)
	}
	if e.ResponseBody == nil || strings.Contains(e.ResponseBody.Data, "response-secret") {
		t.Fatalf("response body %+v", e.ResponseBody)
	}
	for _, entry := range view.Requests {
		dump := fmt.Sprintf("%+v %+v %+v %+v %+v", entry.RequestSummary, entry.RequestHeaders, entry.ResponseHeaders, entry.RequestBody, entry.ResponseBody)
		for _, secret := range []string{"query-secret", "header-secret", "cookie-secret", "key-secret", "body-secret", "server-secret", "upstream-secret", "response-secret"} {
			if strings.Contains(dump, secret) {
				t.Fatalf("leaked %s in %s", secret, dump)
			}
		}
	}

	inspector.Configure("project", "", InspectorSettings{})
	request(r, "GET", "/after", "", "")
	if len(inspector.View("project", "").Requests) != 2 {
		t.Fatal("disabled capture should keep entries without adding new ones")
	}
	inspector.Clear("project", "")
	if view := inspector.View("project", ""); len(view.Requests) != 0 || view.Enabled {
		t.Fatalf("clear: %+v", view)
	}
}

func TestInspectorRingAndBodyBounds(t *testing.T) {
	r, _, _ := setup(t, activePolicy(), Hooks{}, nil)
	r.Inspector().Configure("project", "", InspectorSettings{Enabled: true, CaptureBodies: true})
	before := r.Inspector().View("project", "").Generation
	large := strings.Repeat("a", InspectorBodyLimit*3)
	for i := range InspectorCapacity + 25 {
		body := ""
		if i == InspectorCapacity+24 {
			body = large
		}
		request(r, "POST", fmt.Sprintf("/item/%d", i), body, "text/plain")
	}
	view := r.Inspector().View("project", "")
	if len(view.Requests) != InspectorCapacity || view.Generation != before {
		t.Fatalf("len = %d", len(view.Requests))
	}
	if first, last := view.Requests[0], view.Requests[len(view.Requests)-1]; first.Path != "/item/25" || last.Path != fmt.Sprintf("/item/%d", InspectorCapacity+24) || first.Seq >= last.Seq {
		t.Fatalf("order %s..%s", first.Path, last.Path)
	}
	last := view.Requests[len(view.Requests)-1]
	if b := last.RequestBody; b == nil || !b.Truncated || len(b.Data) != InspectorBodyLimit || b.Size != int64(len(large)) {
		t.Fatalf("request body bound: %+v", b)
	}
	if b := last.ResponseBody; b == nil || !b.Truncated || len(b.Data) != InspectorBodyLimit {
		t.Fatalf("response body bound")
	}
	if reason := ReplayBlocker(last); !strings.Contains(reason, "larger than the capture limit") {
		t.Fatal(reason)
	}
	if _, err := r.Replay(context.Background(), last); !errors.Is(err, ErrNotReplayable) {
		t.Fatal(err)
	}
	if _, ok := r.Inspector().Get("project", "", view.Requests[3].ID); !ok {
		t.Fatal("get by id")
	}
	if _, ok := r.Inspector().Get("project", "other", view.Requests[3].ID); ok {
		t.Fatal("entry leaked across environments")
	}
}

func TestInspectorReplayAndCurl(t *testing.T) {
	var seen atomic.Value
	r, calls, _ := setup(t, activePolicy(), Hooks{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen.Store(r.Method + " " + r.URL.RequestURI() + " auth=" + r.Header.Get("Authorization") + " trace=" + r.Header.Get("X-Trace") + " body=" + string(body))
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "replayed")
	}))
	r.Inspector().Configure("project", "", InspectorSettings{Enabled: true, CaptureBodies: true})
	req := httptest.NewRequest("PUT", "http://app.test/items/1?token=abc&page=2", strings.NewReader("it's here"))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-Trace", "trace-1")
	req.Header.Set("Content-Type", "text/plain")
	r.ServeHTTP(httptest.NewRecorder(), req)
	original := r.Inspector().View("project", "").Requests[0]
	curl := Curl(original)
	for _, want := range []string{"curl -X PUT 'http://app.test/items/1?token=%5Bredacted%5D&page=2'", "-H 'Authorization: [redacted]'", "-H 'X-Trace: trace-1'", `--data-raw 'it'\''s here'`} {
		if !strings.Contains(curl, want) {
			t.Fatalf("curl missing %q:\n%s", want, curl)
		}
	}
	if strings.Contains(curl, "secret") {
		t.Fatal(curl)
	}
	result, err := r.Replay(context.Background(), original)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != 200 || result.Body == nil || result.Body.Data != "replayed" || calls.Load() != 2 {
		t.Fatalf("result %+v calls %d", result, calls.Load())
	}
	if got := seen.Load().(string); got != "PUT /items/1?token=%5Bredacted%5D&page=2 auth= trace=trace-1 body=it's here" {
		t.Fatal(got)
	}
	view := r.Inspector().View("project", "")
	if len(view.Requests) != 2 || view.Requests[1].ReplayOf != original.ID || result.RequestID != view.Requests[1].ID || view.Requests[1].ClientIP != "127.0.0.1" {
		t.Fatalf("replay capture %+v result %+v", view.Requests[1].RequestSummary, result)
	}
}

func TestInspectorConcurrent(t *testing.T) {
	r, _, _ := setup(t, activePolicy(), Hooks{}, nil)
	inspector := r.Inspector()
	inspector.Configure("project", "", InspectorSettings{Enabled: true, CaptureBodies: true})
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 20 {
				request(r, "POST", fmt.Sprintf("/c/%d/%d", i, j), "payload", "text/plain")
				if j%5 == 0 {
					view := inspector.View("project", "")
					for _, e := range view.Requests {
						_ = Curl(e)
					}
				}
				if i == 0 && j == 10 {
					inspector.Configure("project", "", InspectorSettings{Enabled: true})
				}
			}
		}()
	}
	wg.Wait()
	if n := len(inspector.View("project", "").Requests); n != InspectorCapacity {
		t.Fatalf("len = %d", n)
	}
}

func TestRedactionHelpers(t *testing.T) {
	for _, name := range []string{"Authorization", "cookie", "X-API-Key", "x-github-token", "client_secret", "Password", "sig", "X-Hub-Signature-256", "X-Startship-Bypass"} {
		if !SensitiveName(name) {
			t.Errorf("%s should be sensitive", name)
		}
	}
	for _, name := range []string{"Accept", "Content-Type", "User-Agent", "page", "X-Request-Id"} {
		if SensitiveName(name) {
			t.Errorf("%s should not be sensitive", name)
		}
	}
	if got := RedactQuery("a=1&access_token=xyz&b&code=c"); got != "a=1&access_token=%5Bredacted%5D&b&code=%5Bredacted%5D" {
		t.Fatal(got)
	}
	if body, ok := redactBody([]byte("user=a&password=b"), "application/x-www-form-urlencoded; charset=utf-8"); !ok || string(body) != "user=a&password=%5Bredacted%5D" {
		t.Fatal(string(body))
	}
	if b := encodeBody([]byte{0xff, 0xfe}, 2, "application/octet-stream"); b.Encoding != "base64" || b.Data != "//4=" {
		t.Fatalf("%+v", b)
	}
	if got := clip("héllo", 2); got != "h…" {
		t.Fatal(got)
	}
}
