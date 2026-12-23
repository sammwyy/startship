package setup

import (
	"fmt"
	"net"
	"net/mail"
	"net/netip"
	"strings"

	"github.com/sammwyy/startship/internal/config"
)

type Mode string

const (
	ModeSolo Mode = "solo"
	ModeTeam Mode = "team"
)

func ParseMode(s string) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case ModeSolo, "personal", "self-hosted":
		return ModeSolo, nil
	case ModeTeam, "multi-tenant", "company":
		return ModeTeam, nil
	}
	return "", fmt.Errorf("unknown mode %q: use solo or team", s)
}

type Exposure string

const (
	// ExposureLoopback keeps the panel on this machine (SSH port forwarding).
	ExposureLoopback Exposure = "loopback"
	// ExposureTunnel keeps the panel on loopback for a local tunnel client such as cloudflared.
	ExposureTunnel Exposure = "tunnel"
	// ExposureVPN binds the panel to a VPN interface and loopback.
	ExposureVPN Exposure = "vpn"
	// ExposureProxy serves the panel behind a reverse proxy with trusted_proxies.
	ExposureProxy Exposure = "proxy"
	// ExposureDomain serves the panel through the router at an HTTPS admin domain.
	ExposureDomain Exposure = "domain"
)

var Exposures = []Exposure{ExposureLoopback, ExposureTunnel, ExposureVPN, ExposureProxy, ExposureDomain}

func ParseExposure(s string) (Exposure, error) {
	e := Exposure(strings.ToLower(strings.TrimSpace(s)))
	for _, known := range Exposures {
		if e == known {
			return e, nil
		}
	}
	switch e {
	case "private", "local":
		return ExposureLoopback, nil
	case "cloudflare", "cloudflared":
		return ExposureTunnel, nil
	case "tailscale", "wireguard":
		return ExposureVPN, nil
	case "reverse-proxy":
		return ExposureProxy, nil
	case "https", "public":
		return ExposureDomain, nil
	}
	return "", fmt.Errorf("unknown exposure %q: use loopback, tunnel, vpn, proxy or domain", s)
}

// Recommendation is a suggested exposure with the reason shown to the user.
type Recommendation struct {
	Exposure  Exposure `json:"exposure"`
	Interface string   `json:"interface"`
	Reason    string   `json:"reason"`
}

// RecommendExposure picks the safest exposure that still lets the expected
// users reach the panel without extra work.
func RecommendExposure(n Network, mode Mode) Recommendation {
	if vpn := n.VPNInterfaces(); len(vpn) > 0 {
		label := "a VPN"
		switch vpn[0].Kind {
		case KindTailscale:
			label = "Tailscale"
		case KindWireGuard:
			label = "WireGuard"
		}
		return Recommendation{Exposure: ExposureVPN, Interface: vpn[0].Name,
			Reason: label + " is up on " + vpn[0].Name + ": only devices on that private network can reach the panel."}
	}
	if n.Cloudflared() {
		return Recommendation{Exposure: ExposureTunnel,
			Reason: "cloudflared is installed: the panel stays on loopback and Cloudflare Tunnel publishes it with Access in front."}
	}
	if len(n.PublicInterfaces()) > 0 {
		reason := "This host has a public address: an HTTPS admin domain gives you a stable URL with an automatic certificate."
		if mode == ModeTeam {
			reason = "Your team needs a shared URL and this host has a public address: serve the panel over an HTTPS admin domain."
		}
		return Recommendation{Exposure: ExposureDomain, Reason: reason}
	}
	if mode == ModeTeam {
		return Recommendation{Exposure: ExposureProxy,
			Reason: "No VPN or public address was found: put the panel behind your existing reverse proxy so the team can reach it."}
	}
	return Recommendation{Exposure: ExposureLoopback,
		Reason: "No VPN, tunnel or public address was found: keep the panel on this machine and reach it with SSH port forwarding."}
}

type Policies struct {
	AllowLocalGit          bool `json:"allow_local_git"`
	AllowPrivateGit        bool `json:"allow_private_git"`
	RequireDNSVerification bool `json:"require_dns_verification"`
	RestrictProjectDomains bool `json:"restrict_project_domains"`
	AdminBypass            bool `json:"admin_bypass"`
}

// RecommendPolicies returns the mode's recommended platform policies. Git
// sources stay blocked in both modes; domain rules are strict for teams and
// convenient for a single admin.
func RecommendPolicies(mode Mode) Policies {
	if mode == ModeTeam {
		return Policies{RequireDNSVerification: true, RestrictProjectDomains: true, AdminBypass: false}
	}
	return Policies{RequireDNSVerification: false, RestrictProjectDomains: false, AdminBypass: true}
}

// Answers are the wizard's choices, from prompts or flags.
type Answers struct {
	Mode           Mode
	Exposure       Exposure
	Port           string
	VPNInterface   string
	TrustedProxies []string
	// Listen overrides the dashboard listeners derived from the exposure.
	Listen    []string
	Domain    string
	ACMEEmail string
	PublicURL *string
	Policies  Policies
}

var LoopbackProxies = []string{"127.0.0.1/32", "::1/128"}

// Plan is the resulting configuration.
type Plan struct {
	DashboardListen []string
	DashboardDomain string
	TrustedProxies  []string
	ACMEEmail       string
	PublicURL       *string
	EnableRouter    bool
	Policies        Policies
}

func normalizeDomain(s string) (string, error) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if h == "" {
		return "", fmt.Errorf("an admin domain is required for HTTPS exposure")
	}
	if strings.HasPrefix(h, "*.") || net.ParseIP(h) != nil || !strings.Contains(h, ".") || len(h) > 253 {
		return "", fmt.Errorf("admin domain %q must be a hostname such as deploy.example.com", s)
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("admin domain %q must be a hostname such as deploy.example.com", s)
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return "", fmt.Errorf("admin domain %q must be a hostname such as deploy.example.com", s)
			}
		}
	}
	return h, nil
}

func ValidateDomain(s string) error { _, err := normalizeDomain(s); return err }

func ValidateEmail(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return fmt.Errorf("an email is required for Let's Encrypt certificates")
	}
	if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
		return fmt.Errorf("invalid email %q", s)
	}
	return nil
}

func ValidateCIDRs(list []string) error {
	if len(list) == 0 {
		return fmt.Errorf("at least one proxy address or CIDR is required")
	}
	for _, s := range list {
		if _, err := parseCIDR(s); err != nil {
			return err
		}
	}
	return nil
}

func parseCIDR(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	if ip, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	return netip.Prefix{}, fmt.Errorf("invalid proxy CIDR %q", s)
}

// SplitList splits a comma-separated flag or prompt value.
func SplitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// RemoteProxies reports whether any trusted proxy is outside loopback, which
// means the panel must listen on a network interface the proxy can reach.
func RemoteProxies(list []string) bool {
	for _, s := range list {
		if p, err := parseCIDR(s); err == nil && !p.Addr().IsLoopback() {
			return true
		}
	}
	return false
}

func (a Answers) Plan() (Plan, error) {
	port := strings.TrimSpace(a.Port)
	if port == "" {
		port = config.DefaultDashboardPort
	}
	loopback := net.JoinHostPort("127.0.0.1", port)
	p := Plan{TrustedProxies: []string{}, Policies: a.Policies}
	switch a.Exposure {
	case ExposureLoopback:
		p.DashboardListen = []string{loopback}
	case ExposureTunnel:
		p.DashboardListen = []string{loopback}
		p.TrustedProxies = append([]string{}, LoopbackProxies...)
	case ExposureVPN:
		iface := strings.TrimSpace(a.VPNInterface)
		if iface == "" && len(a.Listen) == 0 {
			return Plan{}, fmt.Errorf("VPN exposure needs a VPN interface (for example tailscale0 or wg0)")
		}
		p.DashboardListen = []string{net.JoinHostPort(iface, port), loopback}
	case ExposureProxy:
		proxies := a.TrustedProxies
		if len(proxies) == 0 {
			proxies = LoopbackProxies
		}
		if err := ValidateCIDRs(proxies); err != nil {
			return Plan{}, err
		}
		for _, s := range proxies {
			pr, _ := parseCIDR(s)
			p.TrustedProxies = append(p.TrustedProxies, pr.String())
		}
		if RemoteProxies(p.TrustedProxies) && len(a.Listen) == 0 {
			return Plan{}, fmt.Errorf("a reverse proxy on another machine needs a dashboard listener it can reach (--listen ADDR:PORT)")
		}
		p.DashboardListen = []string{loopback}
	case ExposureDomain:
		domain, err := normalizeDomain(a.Domain)
		if err != nil {
			return Plan{}, err
		}
		if err := ValidateEmail(a.ACMEEmail); err != nil {
			return Plan{}, err
		}
		p.DashboardListen = []string{loopback}
		p.DashboardDomain = domain
		p.ACMEEmail = strings.TrimSpace(a.ACMEEmail)
		p.EnableRouter = true
	default:
		return Plan{}, fmt.Errorf("choose an exposure: loopback, tunnel, vpn, proxy or domain")
	}
	if len(a.Listen) > 0 {
		p.DashboardListen = append([]string{}, a.Listen...)
	}
	check := config.Defaults()
	check.DashboardListen = append([]string{}, p.DashboardListen...)
	check.TrustedProxies = append([]string{}, p.TrustedProxies...)
	check.DashboardDomain = p.DashboardDomain
	check.ACMEEmail = p.ACMEEmail
	if a.PublicURL != nil {
		check.PublicURL = *a.PublicURL
	}
	if err := check.Validate(); err != nil {
		return Plan{}, err
	}
	if a.PublicURL != nil {
		p.PublicURL = &check.PublicURL
		p.EnableRouter = p.EnableRouter || check.PublicURL != ""
	}
	return p, nil
}

// ConfigChanges are the startship.toml edits for config.EditSettings.
func (p Plan) ConfigChanges() map[string][]string {
	changes := map[string][]string{
		"dashboard_listen": append([]string{}, p.DashboardListen...),
		"trusted_proxies":  append([]string{}, p.TrustedProxies...),
		"dashboard_domain": nil,
	}
	if p.DashboardDomain != "" {
		changes["dashboard_domain"] = []string{p.DashboardDomain}
	}
	if p.PublicURL != nil {
		changes["public_url"] = []string{*p.PublicURL}
	}
	if p.ACMEEmail != "" {
		changes["acme_email"] = []string{p.ACMEEmail}
	}
	if p.EnableRouter {
		changes["router_disabled"] = []string{"false"}
	}
	return changes
}

// PoliciesPayload is the body for PUT /api/system/policies and the pending
// policies file the daemon applies on start.
func (p Plan) PoliciesPayload() map[string]any {
	return map[string]any{
		"git_source": map[string]bool{
			"allow_local":           p.Policies.AllowLocalGit,
			"allow_private_network": p.Policies.AllowPrivateGit,
		},
		"domains": map[string]bool{
			"require_dns_verification": p.Policies.RequireDNSVerification,
			"restrict_project_domains": p.Policies.RestrictProjectDomains,
			"admin_bypass":             p.Policies.AdminBypass,
		},
	}
}

// SummaryRow is one line of the review step.
type SummaryRow struct{ Label, Value string }

func onOff(v bool, on, off string) string {
	if v {
		return on
	}
	return off
}

func (a Answers) Summary(p Plan) []SummaryRow {
	exposure := map[Exposure]string{
		ExposureLoopback: "This machine only (SSH port forwarding)",
		ExposureTunnel:   "Tunnel to loopback (Cloudflare Tunnel or similar)",
		ExposureVPN:      "Private VPN interface",
		ExposureProxy:    "Behind a reverse proxy",
		ExposureDomain:   "HTTPS admin domain with automatic certificate",
	}[a.Exposure]
	mode := map[Mode]string{ModeSolo: "Solo self-hoster", ModeTeam: "Team or company (multi-tenant)"}[a.Mode]
	rows := []SummaryRow{
		{"Mode", mode},
		{"Panel access", exposure},
		{"Listeners", strings.Join(p.DashboardListen, ", ")},
	}
	if p.DashboardDomain != "" {
		rows = append(rows, SummaryRow{"Admin domain", "https://" + p.DashboardDomain + " (Let's Encrypt, " + p.ACMEEmail + ")"})
	}
	if p.PublicURL != nil {
		rows = append(rows, SummaryRow{"Public webhook URL", firstNonEmpty(*p.PublicURL, "Disabled")})
	}
	if len(p.TrustedProxies) > 0 {
		rows = append(rows, SummaryRow{"Trusted proxies", strings.Join(p.TrustedProxies, ", ")})
	}
	git := "Public hosts only"
	switch {
	case p.Policies.AllowLocalGit && p.Policies.AllowPrivateGit:
		git = "Public, private-network and host-local repositories"
	case p.Policies.AllowLocalGit:
		git = "Public and host-local repositories"
	case p.Policies.AllowPrivateGit:
		git = "Public and private-network repositories"
	}
	rows = append(rows,
		SummaryRow{"Git sources", git},
		SummaryRow{"DNS verification", onOff(p.Policies.RequireDNSVerification, "Required (TXT record)", "Not required")},
		SummaryRow{"Project domains", onOff(p.Policies.RestrictProjectDomains, "Workspace domains only", "Any unused domain")},
		SummaryRow{"Admin domain bypass", onOff(p.Policies.AdminBypass, "Platform Admins may attach any unused domain", "Off")},
	)
	return rows
}
