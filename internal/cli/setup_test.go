package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	daemonconfig "github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/setup"
)

func fakeProbes(ifaces ...daemonconfig.NetworkInterface) *setup.Probes {
	return &setup.Probes{
		Interfaces: func() ([]daemonconfig.NetworkInterface, error) { return ifaces, nil },
		LookPath:   func(string) (string, error) { return "", os.ErrNotExist },
		Processes:  func() ([]string, error) { return nil, nil },
	}
}

func TestSetupTokenUsesUnixSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARTSHIP_SOCKET", path)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("setup sent saved remote credentials to the socket")
		}
		var token string
		switch r.Method + " " + r.URL.Path {
		case "GET /api/setup/token":
			token = "AAAA-BBBB-CCCC-DDDD"
		case "POST /api/setup/token/regenerate":
			token = "EEEE-FFFF-GGGG-HHHH"
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": token, "port": "9011", "urls": []string{"http://localhost:9011", "http://192.168.0.2:9011"},
		})
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	for _, tc := range []struct {
		arg, token string
	}{{"", "AAAA-BBBB-CCCC-DDDD"}, {"--regenerate", "EEEE-FFFF-GGGG-HHHH"}, {"regenerate", "EEEE-FFFF-GGGG-HHHH"}} {
		var out bytes.Buffer
		c := &cli{config: config{Server: "https://remote.invalid", Token: "sst_remote"}, out: &out, client: http.DefaultClient}
		args := []string{"setup", "token"}
		if tc.arg != "" {
			args = append(args, tc.arg)
		}
		if err := c.run(args); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{tc.token, "Dashboard port: 9011", "http://localhost:9011", "http://192.168.0.2:9011"} {
			if !strings.Contains(out.String(), want) {
				t.Fatal(out.String())
			}
		}
		if strings.Contains(out.String(), "\033") {
			t.Fatal("non-terminal output contains ANSI escapes")
		}
	}
	var out bytes.Buffer
	c := &cli{out: &out, client: http.DefaultClient}
	if err := c.run([]string{"setup", "token", "--wrong"}); err == nil || out.Len() != 0 {
		t.Fatal("invalid setup token arguments were accepted")
	}
	t.Setenv("STARTSHIP_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	if err := c.run([]string{"setup", "token"}); err == nil || !strings.Contains(err.Error(), "local setup code") || out.Len() != 0 {
		t.Fatal("unavailable setup socket was not reported", err)
	}
}

func TestParseSetupArgs(t *testing.T) {
	o, err := parseSetupArgs([]string{"--non-interactive", "--mode=team", "--exposure", "tailscale", "--interface", "tailscale0",
		"--allow-local-git", "--allow-private-git=false", "--admin-domain-bypass", "true", "--target", "config", "--port", "9100"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.nonInteractive || *o.preset.Mode != setup.ModeTeam || *o.preset.Exposure != setup.ExposureVPN || *o.preset.Interface != "tailscale0" ||
		!*o.preset.AllowLocalGit || *o.preset.AllowPrivateGit || !*o.preset.AdminBypass || o.target != "config" || *o.preset.Port != "9100" {
		t.Fatalf("options = %+v", o)
	}
	o, err = parseSetupArgs([]string{"--domain", "deploy.example.com", "--acme-email", "ops@example.com"})
	if err != nil || *o.preset.Exposure != setup.ExposureDomain {
		t.Fatalf("a domain implies domain exposure: %+v %v", o, err)
	}
	for _, bad := range [][]string{
		{"--mode", "enterprise"}, {"--exposure", "ftp"}, {"--target", "remote"}, {"--port", "0"}, {"--port", "70000"},
		{"--listen", "nope"}, {"--trusted-proxies", "nope"}, {"--domain", "*.example.com"}, {"--acme-email", "x"},
		{"--allow-local-git=maybe"}, {"--yes=1"}, {"--mode"}, {"--mode", "solo", "--mode", "team"},
		{"--interactive", "--non-interactive"}, {"--bogus", "1"}, {"positional"},
	} {
		if _, err := parseSetupArgs(bad); err == nil {
			t.Errorf("%v: expected an error", bad)
		}
	}
}

func TestSetupWritesConfigBeforeFirstStart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "startship.toml")
	if err := os.WriteFile(path, []byte("# kept\nhttp_listen = [\":8080\"]\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := &cli{out: &out, in: bufio.NewReader(strings.NewReader("")), probes: fakeProbes(), terminal: func() bool { return false }}
	err := c.run([]string{"setup", "--non-interactive", "--target", "config", "--config", path, "--mode", "team",
		"--domain", "deploy.example.com", "--acme-email", "ops@example.com", "--allow-private-git"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	var d daemonconfig.Daemon
	if err := daemonconfig.Parse(b, &d); err != nil {
		t.Fatal(err)
	}
	if d.DashboardDomain != "deploy.example.com" || d.ACMEEmail != "ops@example.com" || d.HTTPListen[0] != ":8080" || !strings.Contains(string(b), "# kept") {
		t.Fatalf("config:\n%s", b)
	}
	var policies map[string]map[string]bool
	raw, err := os.ReadFile(daemonconfig.SetupPoliciesPath(path))
	if err != nil || json.Unmarshal(raw, &policies) != nil {
		t.Fatalf("policies file: %v %s", err, raw)
	}
	if !policies["git_source"]["allow_private_network"] || policies["git_source"]["allow_local"] || !policies["domains"]["require_dns_verification"] || policies["domains"]["admin_bypass"] {
		t.Fatalf("policies = %v", policies)
	}
	for _, want := range []string{"Team or company", "https://deploy.example.com", "platform policies apply when startshipd starts"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestSetupDryRunChangesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "startship.toml")
	var out bytes.Buffer
	c := &cli{out: &out, in: bufio.NewReader(strings.NewReader("")), probes: fakeProbes(), terminal: func() bool { return false }}
	if err := c.run([]string{"init", "--dry-run", "--config", path}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || !strings.Contains(out.String(), "Dry run") {
		t.Fatalf("dry run wrote %s: %v\n%s", path, err, out.String())
	}
}

func TestSetupInteractiveAppliesToRunningDaemon(t *testing.T) {
	calls := map[string]map[string]any{}
	var order []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		order = append(order, key)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls[key] = body
		switch key {
		case "GET /api/system/router":
			_ = json.NewEncoder(w).Encode(map[string]any{"enabled": false, "http_listen": []string{":80"}, "https_listen": []string{":443"}})
		case "GET /api/system/acme":
			_ = json.NewEncoder(w).Encode(map[string]any{"email": "", "directory_url": "https://acme.test/directory", "stored": false})
		case "GET /api/system/policies":
			_ = json.NewEncoder(w).Encode(setup.Plan{}.PoliciesPayload())
		case "GET /api/system/dashboard":
			_ = json.NewEncoder(w).Encode(map[string]any{"dashboard_listen": []string{"127.0.0.1:9000"}, "dashboard_domain": "", "trusted_proxies": []string{}, "public_url": "", "suggested_public_url": "http://203.0.113.9"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()
	public := daemonconfig.NetworkInterface{Name: "ens3", Addresses: []string{"203.0.113.7"}, Up: true}
	// Solo, HTTPS domain, domain, email, Git defaults, keep any-domain, keep DNS off, no bypass, edit webhook URL, apply.
	input := "\n\ndeploy.example.com\nops@example.com\n\n\n\n\n1\nhooks.example.com\n\n"
	var out bytes.Buffer
	c := &cli{config: config{Server: srv.URL, Token: "tok"}, client: srv.Client(), out: &out,
		in: bufio.NewReader(strings.NewReader(input)), probes: fakeProbes(public), terminal: func() bool { return true }}
	if err := c.run([]string{"setup"}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if acme := calls["PUT /api/system/acme"]; acme["email"] != "ops@example.com" || acme["directory_url"] != "https://acme.test/directory" {
		t.Fatalf("acme = %v", acme)
	}
	if router := calls["PUT /api/system/router"]; router["enabled"] != true {
		t.Fatalf("router = %v", router)
	}
	if dash := calls["PUT /api/system/dashboard"]; dash["dashboard_domain"] != "deploy.example.com" || dash["public_url"] != "https://hooks.example.com" {
		t.Fatalf("dashboard = %v", dash)
	}
	pol := calls["PUT /api/system/policies"]
	if d := pol["domains"].(map[string]any); d["admin_bypass"] != false || d["restrict_project_domains"] != false {
		t.Fatalf("policies = %v", pol)
	}
	if order[len(order)-1] != "PUT /api/system/dashboard" {
		t.Fatalf("dashboard must be applied last: %v", order)
	}
	if !strings.Contains(out.String(), "Applied to the running daemon") || !strings.Contains(out.String(), "[http://203.0.113.9]") {
		t.Fatalf("output:\n%s", out.String())
	}
}

func TestSetupAutoFallsBackToConfigWhenDaemonIsDown(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	path := filepath.Join(t.TempDir(), "startship.toml")
	var out bytes.Buffer
	c := &cli{config: config{Server: url}, client: http.DefaultClient, out: &out, in: bufio.NewReader(strings.NewReader("")), probes: fakeProbes(), terminal: func() bool { return false }}
	if err := c.run([]string{"setup", "--config", path}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(daemonconfig.SetupPoliciesPath(path)); err != nil {
		t.Fatalf("policies file: %v\n%s", err, out.String())
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	c = &cli{config: config{Server: srv.URL}, client: srv.Client(), out: &out, in: bufio.NewReader(strings.NewReader("")), probes: fakeProbes(), terminal: func() bool { return false }}
	if err := c.run([]string{"setup", "--config", path}); err == nil || !strings.Contains(err.Error(), "the daemon is running") {
		t.Fatalf("an unauthorized daemon must not fall back to the config file: %v", err)
	}
}

func TestSetupLiveCompensation(t *testing.T) {
	for _, tc := range []struct {
		name, rejectMethod, rollbackFailure string
	}{
		{name: "preflight rejects before writes", rejectMethod: "POST"},
		{name: "late rejection restores earlier writes", rejectMethod: "PUT"},
		{name: "reports failed restore and continues rollback", rejectMethod: "PUT", rollbackFailure: "acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const prefix = "/api/system/"
			initial := map[string]string{
				"policies":  `{"git_source":{"allow_local":false,"allow_private_network":false},"domains":{"require_dns_verification":false,"restrict_project_domains":true,"admin_bypass":false}}`,
				"acme":      `{"email":"","directory_url":"https://acme.example.com/directory","stored":false}`,
				"router":    `{"enabled":false,"http_listen":[":80"],"https_listen":[":443"]}`,
				"dashboard": `{"dashboard_listen":["127.0.0.1:9000"],"dashboard_domain":"","trusted_proxies":[]}`,
			}
			state := make(map[string]any)
			for path, raw := range initial {
				var snapshot any
				if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
					t.Fatal(err)
				}
				state[path] = snapshot
			}
			var writes []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, prefix)
				if r.Method == "PUT" || r.Method == "DELETE" {
					writes = append(writes, r.Method+" "+path)
				}
				if path == "dashboard" && r.Method == tc.rejectMethod || r.Method == "DELETE" && path == tc.rollbackFailure {
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"error":"settings rejected"}`))
					return
				}
				switch r.Method {
				case "PUT":
					var body any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						return
					}
					state[path] = body
				case "DELETE":
					var snapshot any
					_ = json.Unmarshal([]byte(initial[path]), &snapshot)
					state[path] = snapshot
				}
				_ = json.NewEncoder(w).Encode(state[path])
			}))
			defer srv.Close()
			c := &cli{config: config{Server: srv.URL}, client: srv.Client()}
			plan, err := (setup.Answers{Exposure: setup.ExposureDomain, Domain: "panel.example.com", ACMEEmail: "ops@example.com",
				Policies: setup.Policies{AllowLocalGit: true}}).Plan()
			if err != nil {
				t.Fatal(err)
			}
			err = c.applySetupLive(plan)
			if err == nil || !strings.Contains(err.Error(), "dashboard: 409 Conflict: settings rejected") {
				t.Fatalf("expected dashboard failure, got %v", err)
			}
			if tc.rejectMethod == "POST" {
				if len(writes) != 0 {
					t.Fatalf("preflight mutated settings: %v", writes)
				}
			} else if want := []string{"PUT policies", "PUT acme", "PUT router", "PUT dashboard", "PUT router", "DELETE acme", "PUT policies"}; !slices.Equal(writes, want) {
				t.Fatalf("writes = %v, want %v", writes, want)
			}
			if tc.rollbackFailure != "" && (!strings.Contains(err.Error(), "partial setup") || !strings.Contains(err.Error(), "ACME settings was not confirmed restored")) {
				t.Fatalf("missing partial-state report: %v", err)
			}
			for path, raw := range initial {
				var want any
				_ = json.Unmarshal([]byte(raw), &want)
				same := reflect.DeepEqual(state[path], want)
				if same != (path != tc.rollbackFailure) {
					t.Errorf("state for %s: %v, initial %v", path, state[path], want)
				}
			}
		})
	}
}
