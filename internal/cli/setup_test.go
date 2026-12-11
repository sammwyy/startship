package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
			_ = json.NewEncoder(w).Encode(map[string]any{"email": "", "directory_url": "https://acme.test/directory"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()
	public := daemonconfig.NetworkInterface{Name: "ens3", Addresses: []string{"203.0.113.7"}, Up: true}
	// Solo, HTTPS domain [recommended], domain, email, Git defaults, keep any-domain, keep DNS off, no bypass, apply.
	input := "\n\ndeploy.example.com\nops@example.com\n\n\n\n\n1\n\n"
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
	if dash := calls["PUT /api/system/dashboard"]; dash["dashboard_domain"] != "deploy.example.com" {
		t.Fatalf("dashboard = %v", dash)
	}
	pol := calls["PUT /api/system/policies"]
	if d := pol["domains"].(map[string]any); d["admin_bypass"] != false || d["restrict_project_domains"] != false {
		t.Fatalf("policies = %v", pol)
	}
	if order[len(order)-1] != "PUT /api/system/dashboard" {
		t.Fatalf("dashboard must be applied last: %v", order)
	}
	if !strings.Contains(out.String(), "Applied to the running daemon") {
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
