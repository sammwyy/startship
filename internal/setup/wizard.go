package setup

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/sammwyy/startship/internal/config"
)

// Preset holds values given as flags; each one skips its question.
type Preset struct {
	Mode           *Mode
	Exposure       *Exposure
	Interface      *string
	Port           *string
	Listen         []string
	TrustedProxies []string
	Domain         *string
	ACMEEmail      *string
	PublicURL      *string

	AllowLocalGit          *bool
	AllowPrivateGit        *bool
	RequireDNSVerification *bool
	RestrictProjectDomains *bool
	AdminBypass            *bool
}

// Wizard asks the onboarding questions. Without Interactive it answers each
// question with its preset or recommended value.
type Wizard struct {
	In          *bufio.Reader
	Out         io.Writer
	Color       bool
	Interactive bool
	// Confirm asks for a final yes before applying.
	Confirm bool
	Network Network
	Preset  Preset
	// RemotePublicURL is the daemon's suggestion when configuring another host.
	RemotePublicURL *string
}

var ErrCancelled = errors.New("setup cancelled; nothing was changed")

const totalSteps = 6

type option struct {
	label, help string
	recommended bool
}

func (w *Wizard) style(code, s string) string {
	if !w.Color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (w *Wizard) printf(format string, args ...any) { fmt.Fprintf(w.Out, format, args...) }

func (w *Wizard) step(n int, title, intro string) {
	w.printf("\n%s %s\n", w.style("2", fmt.Sprintf("Step %d of %d", n, totalSteps)), w.style("1", title))
	if intro != "" {
		w.printf("%s\n", w.style("2", intro))
	}
}

func (w *Wizard) readLine() (string, error) {
	line, err := w.In.ReadString('\n')
	if err != nil && (err != io.EOF || line == "") {
		if err == io.EOF {
			return "", ErrCancelled
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// choose prints a numbered list and returns the selected index; Enter keeps def.
func (w *Wizard) choose(question string, options []option, def int) (int, error) {
	w.printf("\n  %s\n", question)
	for i, o := range options {
		marker := "  "
		if i == def {
			marker = w.style("32", "› ")
		}
		label := o.label
		if o.recommended {
			label += " " + w.style("32", "[recommended]")
		}
		w.printf("  %s%d) %s\n", marker, i+1, label)
		if o.help != "" {
			w.printf("       %s\n", w.style("2", o.help))
		}
	}
	for {
		w.printf("  Choose [%d]: ", def+1)
		line, err := w.readLine()
		if err != nil {
			return 0, err
		}
		if line == "" {
			return def, nil
		}
		if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(options) {
			return n - 1, nil
		}
		w.printf("  %s\n", w.style("33", fmt.Sprintf("Enter a number from 1 to %d.", len(options))))
	}
}

// ask reads free text; Enter keeps def. validate may reject the answer.
func (w *Wizard) ask(question, help, def string, validate func(string) error) (string, error) {
	w.printf("\n  %s\n", question)
	if help != "" {
		w.printf("       %s\n", w.style("2", help))
	}
	for {
		if def != "" {
			w.printf("  [%s]: ", def)
		} else {
			w.printf("  > ")
		}
		line, err := w.readLine()
		if err != nil {
			return "", err
		}
		if line == "" {
			line = def
		}
		if validate != nil {
			if err := validate(line); err != nil {
				w.printf("  %s\n", w.style("33", err.Error()))
				continue
			}
		}
		return line, nil
	}
}

// toggle asks an on/off policy question; the recommended side is marked.
func (w *Wizard) toggle(preset *bool, recommended bool, question, onLabel, onHelp, offLabel, offHelp string) (bool, error) {
	if preset != nil {
		return *preset, nil
	}
	if !w.Interactive {
		return recommended, nil
	}
	options := []option{{offLabel, offHelp, !recommended}, {onLabel, onHelp, recommended}}
	def := 0
	if recommended {
		def = 1
	}
	i, err := w.choose(question, options, def)
	return i == 1, err
}

func vpnLabel(iface Interface) string {
	kind := map[InterfaceKind]string{KindTailscale: "Tailscale", KindWireGuard: "WireGuard", KindVPN: "VPN"}[iface.Kind]
	if len(iface.Addresses) == 0 {
		return iface.Name + " (" + kind + ")"
	}
	return iface.Name + " (" + kind + ", " + strings.Join(iface.Addresses, ", ") + ")"
}

func (w *Wizard) chooseMode() (Mode, error) {
	if w.Preset.Mode != nil {
		return *w.Preset.Mode, nil
	}
	if !w.Interactive {
		return ModeSolo, nil
	}
	w.step(1, "How will you use Startship?", "This only changes which options are marked [recommended] in the next steps.")
	i, err := w.choose("Who will use this server?", []option{
		{"Solo self-hoster", "Just you, or a few people you trust with every project.", false},
		{"Team or company", "Several workspaces and members; stricter domain and source rules.", false},
	}, 0)
	if err != nil {
		return "", err
	}
	return []Mode{ModeSolo, ModeTeam}[i], nil
}

func exposureOptions(n Network, rec Recommendation) ([]Exposure, []option) {
	help := map[Exposure]string{
		ExposureLoopback: "Listens on 127.0.0.1 only. Reach it with SSH port forwarding.",
		ExposureTunnel:   "Listens on 127.0.0.1 for a tunnel client such as cloudflared on this machine.",
		ExposureVPN:      "Listens on a VPN interface (Tailscale, WireGuard) and on 127.0.0.1.",
		ExposureProxy:    "Your Nginx, Caddy or Traefik forwards to it; client IPs come from trusted proxies.",
		ExposureDomain:   "Startship serves the panel at https://your-domain with a Let's Encrypt certificate.",
	}
	labels := map[Exposure]string{
		ExposureLoopback: "Private: this machine only",
		ExposureTunnel:   "Private: Cloudflare Tunnel or another local tunnel",
		ExposureVPN:      "Private: VPN interface",
		ExposureProxy:    "Behind a reverse proxy",
		ExposureDomain:   "Public: HTTPS admin domain",
	}
	var list []Exposure
	var opts []option
	for _, e := range Exposures {
		if e == ExposureVPN && len(n.VPNInterfaces()) == 0 && rec.Exposure != ExposureVPN {
			// Still offered: the operator may bring the VPN up later.
			labels[e] = "Private: VPN interface (none detected)"
		}
		list = append(list, e)
		opts = append(opts, option{labels[e], help[e], e == rec.Exposure})
	}
	return list, opts
}

func (w *Wizard) chooseExposure(a *Answers) error {
	rec := RecommendExposure(w.Network, a.Mode)
	p := w.Preset
	if p.Port != nil {
		a.Port = *p.Port
	}
	a.Listen = append([]string{}, p.Listen...)
	a.TrustedProxies = append([]string{}, p.TrustedProxies...)
	if p.Domain != nil {
		a.Domain = *p.Domain
	}
	if p.ACMEEmail != nil {
		a.ACMEEmail = *p.ACMEEmail
	}
	if p.Interface != nil {
		a.VPNInterface = *p.Interface
	}
	switch {
	case p.Exposure != nil:
		a.Exposure = *p.Exposure
	case !w.Interactive:
		a.Exposure = rec.Exposure
		a.VPNInterface = firstNonEmpty(a.VPNInterface, rec.Interface)
		if rec.Exposure == ExposureDomain && (a.Domain == "" || a.ACMEEmail == "") {
			// An unattended install cannot invent a domain: stay private.
			a.Exposure = ExposureLoopback
		}
	default:
		w.step(2, "Panel access", "Where should the Startship dashboard be reachable? Apps you deploy are not affected.")
		w.printf("\n  Detected on this host:\n")
		for _, f := range w.Network.Findings() {
			w.printf("    - %s\n", f)
		}
		w.printf("  %s %s\n", w.style("32", "Suggestion:"), rec.Reason)
		list, opts := exposureOptions(w.Network, rec)
		def := 0
		for i, e := range list {
			if e == rec.Exposure {
				def = i
			}
		}
		i, err := w.choose("How should people reach the panel?", opts, def)
		if err != nil {
			return err
		}
		a.Exposure = list[i]
	}
	if !w.Interactive {
		return nil
	}
	switch a.Exposure {
	case ExposureVPN:
		if a.VPNInterface != "" || len(a.Listen) > 0 {
			return nil
		}
		vpn := w.Network.VPNInterfaces()
		if len(vpn) == 1 {
			a.VPNInterface = vpn[0].Name
			return nil
		}
		if len(vpn) > 1 {
			opts := make([]option, len(vpn))
			for i, iface := range vpn {
				opts[i] = option{vpnLabel(iface), "", i == 0}
			}
			i, err := w.choose("Which VPN interface?", opts, 0)
			if err != nil {
				return err
			}
			a.VPNInterface = vpn[i].Name
			return nil
		}
		name, err := w.ask("VPN interface name", "For example tailscale0 or wg0. The panel also stays on 127.0.0.1.", "tailscale0", func(s string) error {
			if strings.ContainsAny(s, " :/") || s == "" {
				return fmt.Errorf("enter an interface name such as tailscale0")
			}
			return nil
		})
		a.VPNInterface = name
		return err
	case ExposureProxy:
		if len(a.TrustedProxies) == 0 {
			value, err := w.ask("Reverse proxy addresses (trusted_proxies)",
				"Comma-separated IPs or CIDRs. Only these may set X-Forwarded-For; keep the default if the proxy runs on this machine.",
				strings.Join(LoopbackProxies, ", "), func(s string) error { return ValidateCIDRs(SplitList(s)) })
			if err != nil {
				return err
			}
			a.TrustedProxies = SplitList(value)
		}
		if RemoteProxies(a.TrustedProxies) && len(a.Listen) == 0 {
			def := ""
			if lan := w.Network.LANInterfaces(); len(lan) > 0 {
				def = lan[0].Name + ":" + firstNonEmpty(a.Port, config.DefaultDashboardPort)
			}
			value, err := w.ask("Address the proxy connects to",
				"The proxy runs on another machine, so the panel must listen on an interface it can reach (ADDR:PORT or IFACE:PORT).",
				def, func(s string) error {
					for _, l := range SplitList(s) {
						if err := config.ValidateListen(l); err != nil {
							return err
						}
					}
					if len(SplitList(s)) == 0 {
						return fmt.Errorf("enter an address such as 10.0.0.5:9000")
					}
					return nil
				})
			if err != nil {
				return err
			}
			a.Listen = append(SplitList(value), net.JoinHostPort("127.0.0.1", firstNonEmpty(a.Port, config.DefaultDashboardPort)))
		}
	case ExposureDomain:
		var err error
		if a.Domain == "" {
			a.Domain, err = w.ask("Admin domain", "Point its DNS A/AAAA record at this server and keep ports 80 and 443 open for the certificate.", "", ValidateDomain)
			if err != nil {
				return err
			}
		}
		if a.ACMEEmail == "" {
			a.ACMEEmail, err = w.ask("Email for Let's Encrypt", "Used only for certificate expiry notices.", "", ValidateEmail)
		}
		return err
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (w *Wizard) choosePolicies(a *Answers) error {
	rec := RecommendPolicies(a.Mode)
	p := w.Preset
	var err error
	if w.Interactive && (p.AllowLocalGit == nil || p.AllowPrivateGit == nil) {
		w.step(3, "Git sources", "Which repositories may projects clone? Blocking local and private sources stops a project from reading files on this host or probing your internal network.")
	}
	if a.Policies.AllowLocalGit, err = w.toggle(p.AllowLocalGit, rec.AllowLocalGit,
		"Repositories on this machine (file://, localhost)",
		"Allow", "For self-hosters who keep bare repos on this server.",
		"Block", "Only remote repositories can be deployed."); err != nil {
		return err
	}
	if a.Policies.AllowPrivateGit, err = w.toggle(p.AllowPrivateGit, rec.AllowPrivateGit,
		"Repositories on private networks (10.x, 192.168.x, VPN hosts)",
		"Allow", "For a Git server on your LAN or tailnet, such as Gitea or GitLab.",
		"Block", "Only public Git hosts such as GitHub or GitLab.com."); err != nil {
		return err
	}
	if w.Interactive && (p.RequireDNSVerification == nil || p.RestrictProjectDomains == nil || p.AdminBypass == nil) {
		w.step(4, "Domains", "Rules for attaching custom domains to projects.")
	}
	if a.Policies.RequireDNSVerification, err = w.toggle(p.RequireDNSVerification, rec.RequireDNSVerification,
		"Prove domain ownership with a DNS TXT record?",
		"Require verification", "A workspace must publish a TXT record before it can route the domain.",
		"Skip verification", "Fine when everyone on this server is trusted."); err != nil {
		return err
	}
	if a.Policies.RestrictProjectDomains, err = w.toggle(p.RestrictProjectDomains, rec.RestrictProjectDomains,
		"Which domains may a project use?",
		"Workspace domains only", "Projects use domains added to their workspace and granted to them.",
		"Any unused domain", "Any hostname not taken by another project."); err != nil {
		return err
	}
	if a.Policies.AdminBypass, err = w.toggle(p.AdminBypass, rec.AdminBypass,
		"Let Platform Admins skip these rules?",
		"Allow admin bypass", "Platform Admins may attach any unused domain to any project without DNS verification.",
		"No bypass", "Admins follow the same domain rules as everyone else."); err != nil {
		return err
	}
	return nil
}

func (w *Wizard) choosePublicURL(a *Answers) error {
	a.PublicURL = w.Preset.PublicURL
	if a.PublicURL != nil || !w.Interactive {
		return nil
	}
	w.step(5, "Public webhooks", "GitHub can send webhooks to a separate router host without exposing the dashboard.")
	suggestion := w.Network.PublicURLSuggestion()
	if w.RemotePublicURL != nil {
		suggestion = *w.RemotePublicURL
	}
	if suggestion != "" {
		w.printf("  Detected address: %s — Startship has not checked whether it is reachable from the internet.\n", suggestion)
	}
	value, err := w.ask("Public webhook URL (optional)",
		"Enter a domain or IP, or type skip to leave this unchanged.",
		suggestion, func(value string) error {
			if strings.EqualFold(value, "skip") || value == "" {
				return nil
			}
			check := *a
			check.PublicURL = &value
			_, err := check.Plan()
			return err
		})
	if err == nil && value != "" && !strings.EqualFold(value, "skip") {
		a.PublicURL = &value
	}
	return err
}

// Run walks the steps and returns the answers and the plan to apply.
func (w *Wizard) Run() (Answers, Plan, error) {
	var a Answers
	var err error
	if w.Interactive {
		w.printf("%s\n%s\n", w.style("1", "Startship setup"), w.style("2", "Press Enter to keep the highlighted choice. Nothing is changed until you confirm the summary."))
	}
	if a.Mode, err = w.chooseMode(); err != nil {
		return a, Plan{}, err
	}
	for {
		if err = w.chooseExposure(&a); err != nil {
			return a, Plan{}, err
		}
		_, perr := a.Plan()
		if perr == nil {
			if err = w.choosePolicies(&a); err != nil {
				return a, Plan{}, err
			}
			if err = w.choosePublicURL(&a); err != nil {
				return a, Plan{}, err
			}
			plan, err := a.Plan()
			if err != nil {
				return a, Plan{}, err
			}
			if !w.Interactive {
				return a, plan, nil
			}
			return w.review(a, plan)
		}
		if !w.Interactive || w.Preset.Exposure != nil {
			return a, Plan{}, perr
		}
		w.printf("  %s\n", w.style("33", perr.Error()))
		w.Preset.Domain, w.Preset.ACMEEmail, w.Preset.Interface, w.Preset.Listen, w.Preset.TrustedProxies = nil, nil, nil, nil, nil
	}
}

func (w *Wizard) review(a Answers, plan Plan) (Answers, Plan, error) {
	w.step(6, "Review", "")
	rows := a.Summary(plan)
	width := 0
	for _, r := range rows {
		width = max(width, len(r.Label))
	}
	w.printf("\n")
	for _, r := range rows {
		w.printf("  %-*s  %s\n", width, r.Label, r.Value)
	}
	if plan.PublicURL != nil && strings.HasPrefix(*plan.PublicURL, "http://") {
		w.printf("\n  %s\n", w.style("33", "Warning: "+config.PublicWebhookHTTPWarning))
	}
	if !w.Confirm {
		return a, plan, nil
	}
	i, err := w.choose("Apply these settings?", []option{{"Apply", "", false}, {"Cancel", "Exit without changing anything.", false}}, 0)
	if err != nil {
		return a, plan, err
	}
	if i != 0 {
		return a, plan, ErrCancelled
	}
	return a, plan, nil
}
