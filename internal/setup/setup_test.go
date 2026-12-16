package setup

import (
	"bufio"
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/config"
)

func probes(ifaces []config.NetworkInterface, bins []string, procs []string) Probes {
	return Probes{
		Interfaces: func() ([]config.NetworkInterface, error) { return ifaces, nil },
		LookPath: func(name string) (string, error) {
			for _, b := range bins {
				if b == name {
					return "/usr/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		},
		Processes: func() ([]string, error) { return procs, nil },
	}
}

var (
	lo        = config.NetworkInterface{Name: "lo", Addresses: []string{"127.0.0.1", "::1"}, Up: true, Loopback: true}
	lan       = config.NetworkInterface{Name: "eth0", Addresses: []string{"192.168.1.20", "fe80::1"}, Up: true}
	public    = config.NetworkInterface{Name: "ens3", Addresses: []string{"203.0.113.7"}, Up: true}
	tailscale = config.NetworkInterface{Name: "tailscale0", Addresses: []string{"100.101.102.103", "fd7a:115c:a1e0::1"}, Up: true}
	docker    = config.NetworkInterface{Name: "docker0", Addresses: []string{"172.17.0.1"}, Up: true}
	wg        = config.NetworkInterface{Name: "wg0", Addresses: []string{"10.8.0.1"}, Up: true}
	tun       = config.NetworkInterface{Name: "tun0", Addresses: []string{"10.9.0.2"}, Up: true}
)

func kinds(n Network) map[string]InterfaceKind {
	out := map[string]InterfaceKind{}
	for _, i := range n.Interfaces {
		out[i.Name] = i.Kind
	}
	return out
}

func TestDetectClassifiesInterfaces(t *testing.T) {
	down := config.NetworkInterface{Name: "wg9", Addresses: []string{"10.10.0.1"}}
	cgnat := config.NetworkInterface{Name: "ts-custom", Addresses: []string{"100.64.0.9"}, Up: true}
	n := Detect(probes([]config.NetworkInterface{lo, lan, public, docker, wg, tun, down, cgnat, tailscale}, []string{"tailscale"}, nil))
	want := map[string]InterfaceKind{"lo": KindLoopback, "eth0": KindLAN, "ens3": KindPublic, "wg0": KindWireGuard, "tun0": KindVPN, "ts-custom": KindTailscale, "tailscale0": KindTailscale}
	if got := kinds(n); !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	if !n.TailscaleCLI || n.Cloudflared() {
		t.Fatalf("binaries = %+v", n)
	}
	if n.Interfaces[0].Kind != KindTailscale || n.Interfaces[len(n.Interfaces)-1].Kind != KindLoopback {
		t.Fatalf("VPN interfaces must come first and loopback last: %+v", n.Interfaces)
	}
	// A 100.64/10 address without the Tailscale CLI is plain CGNAT, not a tailnet.
	n = Detect(probes([]config.NetworkInterface{cgnat}, nil, nil))
	if kinds(n)["ts-custom"] != KindLAN {
		t.Fatalf("CGNAT without tailscale = %v", kinds(n))
	}
}

func TestDetectCloudflaredAndProbeFailures(t *testing.T) {
	n := Detect(probes([]config.NetworkInterface{lo}, nil, []string{"sshd", "cloudflared"}))
	if !n.CloudflaredRunning || n.CloudflaredCLI || !n.Cloudflared() {
		t.Fatalf("cloudflared process = %+v", n)
	}
	if !strings.Contains(strings.Join(n.Findings(), "\n"), "Cloudflare Tunnel (cloudflared is running)") {
		t.Fatalf("findings = %v", n.Findings())
	}
	failing := Probes{
		Interfaces: func() ([]config.NetworkInterface, error) { return nil, errors.New("boom") },
		LookPath:   func(string) (string, error) { return "", errors.New("missing") },
		Processes:  func() ([]string, error) { return nil, errors.New("no /proc") },
	}
	if n := Detect(failing); len(n.Interfaces) != 0 || n.TailscaleCLI || n.Cloudflared() {
		t.Fatalf("failing probes = %+v", n)
	}
	if n := Detect(Probes{}); len(n.Findings()) != 1 || n.Findings()[0] != "Only loopback networking was found" {
		t.Fatalf("empty probes findings = %v", n.Findings())
	}
}

func TestRecommendExposure(t *testing.T) {
	cases := []struct {
		name   string
		ifaces []config.NetworkInterface
		bins   []string
		mode   Mode
		want   Exposure
		iface  string
	}{
		{"tailscale beats public", []config.NetworkInterface{lo, public, tailscale}, []string{"tailscale"}, ModeTeam, ExposureVPN, "tailscale0"},
		{"wireguard", []config.NetworkInterface{lo, lan, wg}, nil, ModeSolo, ExposureVPN, "wg0"},
		{"cloudflared", []config.NetworkInterface{lo, public}, []string{"cloudflared"}, ModeSolo, ExposureTunnel, ""},
		{"public solo", []config.NetworkInterface{lo, public}, nil, ModeSolo, ExposureDomain, ""},
		{"public team", []config.NetworkInterface{lo, public}, nil, ModeTeam, ExposureDomain, ""},
		{"lan solo", []config.NetworkInterface{lo, lan}, nil, ModeSolo, ExposureLoopback, ""},
		{"lan team", []config.NetworkInterface{lo, lan}, nil, ModeTeam, ExposureProxy, ""},
	}
	for _, tc := range cases {
		rec := RecommendExposure(Detect(probes(tc.ifaces, tc.bins, nil)), tc.mode)
		if rec.Exposure != tc.want || rec.Interface != tc.iface || rec.Reason == "" {
			t.Errorf("%s: got %+v, want %s %q", tc.name, rec, tc.want, tc.iface)
		}
	}
}

func TestRecommendPolicies(t *testing.T) {
	solo, team := RecommendPolicies(ModeSolo), RecommendPolicies(ModeTeam)
	if solo.AllowLocalGit || solo.AllowPrivateGit || team.AllowLocalGit || team.AllowPrivateGit {
		t.Fatal("Git sources must stay blocked by default in every mode")
	}
	if solo.RequireDNSVerification || solo.RestrictProjectDomains || !solo.AdminBypass {
		t.Fatalf("solo = %+v", solo)
	}
	if !team.RequireDNSVerification || !team.RestrictProjectDomains || team.AdminBypass {
		t.Fatalf("team = %+v", team)
	}
}

func TestPlanPerExposure(t *testing.T) {
	cases := []struct {
		a       Answers
		listen  []string
		proxies []string
		domain  string
		router  bool
	}{
		{Answers{Exposure: ExposureLoopback}, []string{"127.0.0.1:9000"}, []string{}, "", false},
		{Answers{Exposure: ExposureTunnel, Port: "9100"}, []string{"127.0.0.1:9100"}, LoopbackProxies, "", false},
		{Answers{Exposure: ExposureVPN, VPNInterface: "tailscale0"}, []string{"tailscale0:9000", "127.0.0.1:9000"}, []string{}, "", false},
		{Answers{Exposure: ExposureProxy}, []string{"127.0.0.1:9000"}, LoopbackProxies, "", false},
		{Answers{Exposure: ExposureProxy, TrustedProxies: []string{"10.0.0.5", "10.1.0.0/16"}, Listen: []string{"eth0:9000"}}, []string{"eth0:9000"}, []string{"10.0.0.5/32", "10.1.0.0/16"}, "", false},
		{Answers{Exposure: ExposureDomain, Domain: "Deploy.Example.com.", ACMEEmail: "ops@example.com"}, []string{"127.0.0.1:9000"}, []string{}, "deploy.example.com", true},
	}
	for _, tc := range cases {
		p, err := tc.a.Plan()
		if err != nil {
			t.Fatalf("%s: %v", tc.a.Exposure, err)
		}
		if !reflect.DeepEqual(p.DashboardListen, tc.listen) || !reflect.DeepEqual(p.TrustedProxies, tc.proxies) || p.DashboardDomain != tc.domain || p.EnableRouter != tc.router {
			t.Errorf("%s: plan = %+v", tc.a.Exposure, p)
		}
	}
	p, _ := Answers{Exposure: ExposureDomain, Domain: "deploy.example.com", ACMEEmail: "ops@example.com"}.Plan()
	changes := p.ConfigChanges()
	if changes["dashboard_domain"][0] != "deploy.example.com" || changes["acme_email"][0] != "ops@example.com" || changes["router_disabled"][0] != "false" {
		t.Fatalf("changes = %v", changes)
	}
	p, _ = Answers{Exposure: ExposureLoopback}.Plan()
	if changes := p.ConfigChanges(); changes["dashboard_domain"] != nil || len(changes["trusted_proxies"]) != 0 || changes["router_disabled"] != nil {
		t.Fatalf("loopback must clear the domain and proxies: %v", changes)
	}
}

func TestPlanRejectsInvalidAnswers(t *testing.T) {
	for _, a := range []Answers{
		{},
		{Exposure: ExposureVPN},
		{Exposure: ExposureProxy, TrustedProxies: []string{"nope"}},
		{Exposure: ExposureProxy, TrustedProxies: []string{"10.0.0.5"}},
		{Exposure: ExposureDomain, ACMEEmail: "ops@example.com"},
		{Exposure: ExposureDomain, Domain: "*.example.com", ACMEEmail: "ops@example.com"},
		{Exposure: ExposureDomain, Domain: "deploy.example.com", ACMEEmail: "nope"},
		{Exposure: ExposureLoopback, Port: "99999"},
	} {
		if _, err := a.Plan(); err == nil {
			t.Errorf("%+v: expected an error", a)
		}
	}
}

func wizard(input string, n Network, preset Preset) (*Wizard, *bytes.Buffer) {
	var out bytes.Buffer
	return &Wizard{In: bufio.NewReader(strings.NewReader(input)), Out: &out, Interactive: true, Confirm: true, Network: n, Preset: preset}, &out
}

func TestWizardSoloTailscaleAcceptsRecommendations(t *testing.T) {
	n := Detect(probes([]config.NetworkInterface{lo, lan, tailscale}, []string{"tailscale"}, nil))
	// Mode, exposure, two Git questions, three domain questions, webhooks, confirm: all defaults.
	w, out := wizard(strings.Repeat("\n", 9), n, Preset{})
	a, p, err := w.Run()
	if err != nil {
		t.Fatal(err)
	}
	if a.Mode != ModeSolo || a.Exposure != ExposureVPN || !reflect.DeepEqual(p.DashboardListen, []string{"tailscale0:9000", "127.0.0.1:9000"}) {
		t.Fatalf("answers = %+v plan = %+v", a, p)
	}
	if p.Policies != RecommendPolicies(ModeSolo) {
		t.Fatalf("policies = %+v", p.Policies)
	}
	text := out.String()
	for _, want := range []string{"Step 1 of 6", "Tailscale on tailscale0", "Private: VPN interface [recommended]", "Block [recommended]", "Allow admin bypass [recommended]", "Review", "tailscale0:9000, 127.0.0.1:9000", "Apply these settings?"} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
}

func TestWizardWarnsBeforeConfirmingDetectedHTTP(t *testing.T) {
	n := Detect(probes([]config.NetworkInterface{lo, public}, nil, nil))
	loopback := ExposureLoopback
	w, out := wizard(strings.Repeat("\n", 8), n, Preset{Exposure: &loopback})
	_, plan, err := w.Run()
	if err != nil || plan.PublicURL == nil || *plan.PublicURL != n.PublicURLSuggestion() {
		t.Fatalf("plan = %+v, err = %v, output:\n%s", plan, err, out)
	}
	output := out.String()
	if !strings.Contains(output, "Detected address: "+*plan.PublicURL+" — Startship has not checked whether it is reachable from the internet.") {
		t.Fatalf("missing reachability disclaimer:\n%s", out)
	}
	warning := strings.Index(output, config.PublicWebhookHTTPWarning)
	if warning < 0 || warning >= strings.Index(output, "Apply these settings?") {
		t.Fatalf("missing HTTP warning before confirmation:\n%s", out)
	}
}

func TestWizardTeamDomainWithOptIns(t *testing.T) {
	n := Detect(probes([]config.NetworkInterface{lo, public}, nil, nil))
	input := strings.Join([]string{
		"2",                  // team
		"",                   // exposure: HTTPS domain [recommended]
		"not a domain",       // rejected
		"deploy.example.com", // domain
		"ops@example.com",    // email
		"2",                  // allow local Git
		"",                   // private Git: block
		"", "", "",           // domain policies: team defaults
		"hooks.example.com", // edit the public IP suggestion
		"1",                 // apply
	}, "\n") + "\n"
	w, out := wizard(input, n, Preset{})
	a, p, err := w.Run()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if a.Mode != ModeTeam || p.DashboardDomain != "deploy.example.com" || p.ACMEEmail != "ops@example.com" || !p.EnableRouter {
		t.Fatalf("plan = %+v", p)
	}
	if p.PublicURL == nil || *p.PublicURL != "https://hooks.example.com" || !strings.Contains(out.String(), n.PublicURLSuggestion()) {
		t.Fatalf("missing editable public address suggestion or confirmed URL: %+v\n%s", p, out)
	}
	want := Policies{AllowLocalGit: true, RequireDNSVerification: true, RestrictProjectDomains: true}
	if p.Policies != want {
		t.Fatalf("policies = %+v", p.Policies)
	}
	if !strings.Contains(out.String(), "must be a hostname") || !strings.Contains(out.String(), "Require verification [recommended]") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestWizardProxyRemoteAsksForListener(t *testing.T) {
	n := Detect(probes([]config.NetworkInterface{lo, lan}, nil, nil))
	input := "2\n\n10.0.0.0/8\n\n" + strings.Repeat("\n", 7)
	w, out := wizard(input, n, Preset{})
	_, p, err := w.Run()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !reflect.DeepEqual(p.DashboardListen, []string{"eth0:9000", "127.0.0.1:9000"}) || !reflect.DeepEqual(p.TrustedProxies, []string{"10.0.0.0/8"}) {
		t.Fatalf("plan = %+v", p)
	}
}

func TestWizardRepromptsAndCancels(t *testing.T) {
	n := Detect(probes([]config.NetworkInterface{lo}, nil, nil))
	w, out := wizard("9\nx\n1\n"+strings.Repeat("\n", 7)+"2\n", n, Preset{})
	if _, _, err := w.Run(); !errors.Is(err, ErrCancelled) {
		t.Fatalf("err = %v", err)
	}
	if strings.Count(out.String(), "Enter a number from 1 to 2.") != 2 {
		t.Fatalf("output:\n%s", out)
	}
	w, _ = wizard("1\n", n, Preset{})
	if _, _, err := w.Run(); !errors.Is(err, ErrCancelled) {
		t.Fatalf("EOF err = %v", err)
	}
}

func TestWizardPresetsSkipQuestions(t *testing.T) {
	team, proxy, yes := ModeTeam, ExposureProxy, true
	w, out := wizard("\n\n", Network{}, Preset{
		Mode: &team, Exposure: &proxy, TrustedProxies: []string{"127.0.0.1/32"},
		AllowLocalGit: &yes, AllowPrivateGit: &yes, RequireDNSVerification: &yes, RestrictProjectDomains: &yes, AdminBypass: &yes,
	})
	_, p, err := w.Run()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Step 1") || strings.Contains(out.String(), "Step 3") || !p.Policies.AdminBypass {
		t.Fatalf("plan = %+v output:\n%s", p, out)
	}
}

func TestWizardNonInteractive(t *testing.T) {
	n := Detect(probes([]config.NetworkInterface{lo, public}, nil, nil))
	w := &Wizard{Out: &bytes.Buffer{}, Network: n}
	a, p, err := w.Run()
	if p.PublicURL != nil {
		t.Fatalf("unattended setup applied unconfirmed public URL: %+v", p)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Public host but no domain given: stay private instead of failing.
	if a.Exposure != ExposureLoopback || p.Policies != RecommendPolicies(ModeSolo) {
		t.Fatalf("answers = %+v", a)
	}
	team, domain, email := ModeTeam, "deploy.example.com", "ops@example.com"
	w = &Wizard{Out: &bytes.Buffer{}, Network: n, Preset: Preset{Mode: &team, Domain: &domain, ACMEEmail: &email}}
	if a, p, err = w.Run(); err != nil || a.Exposure != ExposureDomain || p.DashboardDomain != domain || p.Policies != RecommendPolicies(ModeTeam) {
		t.Fatalf("answers = %+v plan = %+v err = %v", a, p, err)
	}
	vpn := ExposureVPN
	w = &Wizard{Out: &bytes.Buffer{}, Preset: Preset{Exposure: &vpn}}
	if _, _, err = w.Run(); err == nil {
		t.Fatal("VPN exposure without an interface must fail")
	}
}
