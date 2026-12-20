package cli

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLITOTPImpact(t *testing.T) {
	want := map[string]int{"users_needing_enrollment": 8, "tokens_newly_blocked": 5, "tokens_used_recently": 2}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/system/totp-impact" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(want)
	}))
	defer srv.Close()

	var out bytes.Buffer
	c := &cli{config: config{Server: srv.URL, Token: "session"}, client: srv.Client(), out: &out}
	if err := c.run([]string{"system", "policies", "totp-impact"}); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"users_needing_enrollment: 8", "tokens_newly_blocked: 5", "tokens_used_recently: 2"} {
		if !strings.Contains(out.String(), line+"\n") {
			t.Fatalf("missing %q from %q", line, out.String())
		}
	}
	out.Reset()
	if err := c.run([]string{"--json", "system", "policies", "totp-impact"}); err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !maps.Equal(got, want) {
		t.Fatalf("unexpected impact JSON: %s (%v)", out.String(), err)
	}
}

func TestCLIPoliciesDashboardAndDomainVerify(t *testing.T) {
	var seenMethod, seenPath string
	var seenBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod, seenPath = r.Method, r.URL.Path
		seenBody = nil
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&seenBody)
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/workspaces":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "ws1", "name": "default"}})
		case r.Method == "GET" && r.URL.Path == "/api/workspaces/ws1/domains":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"can_manage": true,
				"domains":    []map[string]any{{"id": "dom1", "name": "example.com", "verified": false}},
			})
		case r.Method == "POST" && r.URL.Path == "/api/workspaces/ws1/domains/dom1/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "dom1", "name": "example.com", "verified": true})
		case r.Method == "PUT" && r.URL.Path == "/api/system/dashboard":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dashboard_listen": []string{"127.0.0.1:9000"},
				"dashboard_domain": "panel.example.com",
				"trusted_proxies":  []string{"10.0.0.0/8"},
			})
		case r.Method == "PUT" && r.URL.Path == "/api/system/policies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"git_source": map[string]bool{"allow_local": true, "allow_private_network": false},
				"domains":    map[string]bool{"require_dns_verification": true, "restrict_project_domains": true, "admin_bypass": true},
			})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		c := &cli{config: config{Server: srv.URL, Token: "tok"}, client: srv.Client(), out: &out}
		if err := c.run(args); err != nil {
			t.Fatalf("run %v: %v", args, err)
		}
		return out.String()
	}

	// 1. dashboard set --domain and --trusted-proxies
	out := run("dashboard", "set", "--domain", "panel.example.com", "--trusted-proxies", "10.0.0.0/8,127.0.0.1/32")
	if seenMethod != "PUT" || seenPath != "/api/system/dashboard" || seenBody["dashboard_domain"] != "panel.example.com" {
		t.Fatalf("unexpected dashboard request: %s %s %+v", seenMethod, seenPath, seenBody)
	}
	if !strings.Contains(out, "panel.example.com") {
		t.Fatalf("unexpected dashboard output: %s", out)
	}
	out = run("dashboard", "set", "--public-url", "203.0.113.10")
	if seenBody["public_url"] != "http://203.0.113.10" || !strings.Contains(out, "HTTP sends GitHub webhook payloads unencrypted") {
		t.Fatalf("unexpected public URL request or missing warning: %+v\n%s", seenBody, out)
	}

	// 2. system policies set
	out = run("system", "policies", "set", "--allow-local-git", "true", "--require-dns-verification", "true", "--admin-domain-bypass", "true")
	if seenMethod != "PUT" || seenPath != "/api/system/policies" {
		t.Fatalf("unexpected policies request: %s %s %+v", seenMethod, seenPath, seenBody)
	}
	if !strings.Contains(out, "require_dns_verification") {
		t.Fatalf("unexpected policies output: %s", out)
	}

	// 3. domains verify
	out = run("domains", "verify", "default", "example.com")
	if seenMethod != "POST" || seenPath != "/api/workspaces/ws1/domains/dom1/verify" {
		t.Fatalf("unexpected verify request: %s %s", seenMethod, seenPath)
	}
	if !strings.Contains(out, "true") {
		t.Fatalf("unexpected verify output: %s", out)
	}
}
