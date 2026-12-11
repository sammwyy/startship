package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	daemonconfig "github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/setup"
	"golang.org/x/term"
)

const setupUsage = `usage: startship setup|init [options]
  Interactive onboarding: panel access, Git source and domain policies.
  Prompts on a terminal; answers every unanswered question with its
  recommended value under --non-interactive.

  --non-interactive         never prompt (unattended installs)
  --interactive             prompt even when stdin is not a terminal
  --yes                     apply without the final confirmation
  --dry-run                 show the summary and change nothing
  --target auto|daemon|config
                            auto: apply to the running daemon when it answers,
                            else write the config for its first start
  --config PATH             daemon TOML (STARTSHIP_CONFIG, else /etc/startship/config/startship.toml)
  --mode solo|team
  --exposure loopback|tunnel|vpn|proxy|domain
  --interface IFACE         VPN interface for --exposure vpn (e.g. tailscale0)
  --port PORT               dashboard port (default 9000)
  --listen ADDR[,ADDR]      dashboard listeners, overriding the exposure's default
  --trusted-proxies CIDR[,CIDR]
  --domain HOST --acme-email EMAIL
                            HTTPS admin domain for --exposure domain
  --allow-local-git BOOL --allow-private-git BOOL
  --require-dns-verification BOOL --restrict-project-domains BOOL
  --admin-domain-bypass BOOL`

type setupOptions struct {
	preset         setup.Preset
	nonInteractive bool
	interactive    bool
	yes            bool
	dryRun         bool
	target         string
	configPath     string
}

func parseSetupArgs(args []string) (setupOptions, error) {
	o := setupOptions{target: "auto"}
	switches := map[string]*bool{"non-interactive": &o.nonInteractive, "interactive": &o.interactive, "yes": &o.yes, "dry-run": &o.dryRun}
	bools := map[string]**bool{
		"allow-local-git": &o.preset.AllowLocalGit, "allow-private-git": &o.preset.AllowPrivateGit,
		"require-dns-verification": &o.preset.RequireDNSVerification, "restrict-project-domains": &o.preset.RestrictProjectDomains,
		"admin-domain-bypass": &o.preset.AdminBypass,
	}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		s := args[i]
		if s == "-h" || s == "--help" {
			return o, errors.New(setupUsage)
		}
		if !strings.HasPrefix(s, "--") {
			return o, fmt.Errorf("unexpected argument %q\n%s", s, setupUsage)
		}
		key, value, hasValue := strings.Cut(strings.TrimPrefix(s, "--"), "=")
		if seen[key] {
			return o, fmt.Errorf("--%s may only be supplied once", key)
		}
		seen[key] = true
		if p, ok := switches[key]; ok {
			if hasValue {
				return o, fmt.Errorf("--%s does not take a value", key)
			}
			*p = true
			continue
		}
		if !hasValue {
			if p, ok := bools[key]; ok && (i+1 == len(args) || strings.HasPrefix(args[i+1], "--")) {
				t := true
				*p = &t
				continue
			}
			i++
			if i == len(args) {
				return o, fmt.Errorf("--%s requires a value", key)
			}
			value = args[i]
		}
		value = strings.TrimSpace(value)
		if p, ok := bools[key]; ok {
			b, err := strconv.ParseBool(value)
			if err != nil {
				return o, fmt.Errorf("--%s must be true or false", key)
			}
			*p = &b
			continue
		}
		str := func() *string { v := value; return &v }
		switch key {
		case "target":
			if value != "auto" && value != "daemon" && value != "config" {
				return o, fmt.Errorf("--target must be auto, daemon or config")
			}
			o.target = value
		case "config":
			o.configPath = value
		case "mode":
			m, err := setup.ParseMode(value)
			if err != nil {
				return o, err
			}
			o.preset.Mode = &m
		case "exposure":
			e, err := setup.ParseExposure(value)
			if err != nil {
				return o, err
			}
			o.preset.Exposure = &e
		case "interface":
			o.preset.Interface = str()
		case "port":
			p, err := validatePort(value)
			if err == nil && p == "0" {
				err = fmt.Errorf("port must be between 1 and 65535")
			}
			if err != nil {
				return o, fmt.Errorf("--port: %w", err)
			}
			o.preset.Port = &p
		case "listen":
			o.preset.Listen = setup.SplitList(value)
			for _, l := range o.preset.Listen {
				if err := daemonconfig.ValidateListen(l); err != nil {
					return o, fmt.Errorf("--listen: %w", err)
				}
			}
		case "trusted-proxies":
			o.preset.TrustedProxies = setup.SplitList(value)
			if err := setup.ValidateCIDRs(o.preset.TrustedProxies); err != nil {
				return o, fmt.Errorf("--trusted-proxies: %w", err)
			}
		case "domain":
			if err := setup.ValidateDomain(value); err != nil {
				return o, fmt.Errorf("--domain: %w", err)
			}
			o.preset.Domain = str()
		case "acme-email":
			if err := setup.ValidateEmail(value); err != nil {
				return o, fmt.Errorf("--acme-email: %w", err)
			}
			o.preset.ACMEEmail = str()
		default:
			return o, fmt.Errorf("unknown option --%s\n%s", key, setupUsage)
		}
	}
	if o.interactive && o.nonInteractive {
		return o, errors.New("cannot combine --interactive with --non-interactive")
	}
	if o.preset.Exposure == nil && (o.preset.Domain != nil || o.preset.ACMEEmail != nil) {
		e := setup.ExposureDomain
		o.preset.Exposure = &e
	}
	return o, nil
}

func (c *cli) setupProbes() setup.Probes {
	if c.probes != nil {
		return *c.probes
	}
	return setup.SystemProbes()
}

func (c *cli) runSetup(args []string) error {
	o, err := parseSetupArgs(args)
	if err != nil {
		return err
	}
	interactive := o.interactive || !o.nonInteractive && c.stdinTerminal()
	w := &setup.Wizard{
		In: c.in, Out: c.out, Interactive: interactive, Confirm: interactive && !o.yes && !o.dryRun,
		Color:   interactive && c.stdoutTerminal() && os.Getenv("NO_COLOR") == "",
		Network: setup.Detect(c.setupProbes()), Preset: o.preset,
	}
	answers, plan, err := w.Run()
	if err != nil {
		return err
	}
	if !interactive {
		fmt.Fprintln(c.out, "Startship setup")
		for _, r := range answers.Summary(plan) {
			fmt.Fprintf(c.out, "  %-20s %s\n", r.Label, r.Value)
		}
	}
	if o.dryRun {
		fmt.Fprintln(c.out, "Dry run: nothing was changed.")
		return nil
	}
	live := o.target == "daemon"
	if o.target == "auto" {
		_, err := c.request("GET", "system/dashboard", nil)
		var urlErr *url.Error
		switch {
		case err == nil:
			live = true
		case errors.As(err, &urlErr) && !c.socketPermissionDenied:
			live = false
		default:
			return fmt.Errorf("the daemon is running but setup cannot change it: %w", err)
		}
	}
	if live {
		err = c.applySetupLive(plan)
	} else {
		err = applySetupConfig(o.configPath, plan)
	}
	if err != nil {
		return err
	}
	if live {
		fmt.Fprintln(c.out, "\nApplied to the running daemon and saved to its configuration.")
	} else {
		fmt.Fprintf(c.out, "\nSaved to %s; platform policies apply when startshipd starts.\n", daemonconfig.Path(o.configPath))
	}
	for _, line := range setupNextSteps(answers, plan) {
		fmt.Fprintln(c.out, line)
	}
	return nil
}

func (c *cli) stdinTerminal() bool {
	if c.terminal != nil {
		return c.terminal()
	}
	return term.IsTerminal(int(os.Stdin.Fd()))
}

func (c *cli) stdoutTerminal() bool {
	f, ok := c.out.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func applySetupConfig(path string, plan setup.Plan) error {
	path = daemonconfig.Path(path)
	if err := daemonconfig.EditSettings(path, plan.ConfigChanges()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	b, err := json.MarshalIndent(plan.PoliciesPayload(), "", "  ")
	if err != nil {
		return err
	}
	return daemonconfig.WriteSetupPolicies(path, append(b, '\n'))
}

func (c *cli) applySetupLive(plan setup.Plan) error {
	if _, err := c.request("PUT", "system/policies", plan.PoliciesPayload()); err != nil {
		return fmt.Errorf("platform policies: %w", err)
	}
	if plan.ACMEEmail != "" {
		current, err := c.request("GET", "system/acme", nil)
		if err != nil {
			return fmt.Errorf("ACME settings: %w", err)
		}
		directory, _ := current.(map[string]any)["directory_url"].(string)
		if directory == "" {
			directory = "https://acme-v02.api.letsencrypt.org/directory"
		}
		if _, err := c.request("PUT", "system/acme", map[string]string{"email": plan.ACMEEmail, "directory_url": directory}); err != nil {
			return fmt.Errorf("ACME settings: %w", err)
		}
	}
	if plan.EnableRouter {
		current, err := c.request("GET", "system/router", nil)
		if err != nil {
			return fmt.Errorf("router: %w", err)
		}
		m, _ := current.(map[string]any)
		if enabled, _ := m["enabled"].(bool); !enabled {
			if _, err := c.request("PUT", "system/router", map[string]any{"enabled": true, "http_listen": m["http_listen"], "https_listen": m["https_listen"]}); err != nil {
				return fmt.Errorf("enable the router for the admin domain: %w", err)
			}
		}
	}
	if _, err := c.request("PUT", "system/dashboard", map[string]any{
		"dashboard_listen": plan.DashboardListen, "dashboard_domain": plan.DashboardDomain, "trusted_proxies": plan.TrustedProxies,
	}); err != nil {
		return fmt.Errorf("dashboard: %w", err)
	}
	return nil
}

func setupNextSteps(a setup.Answers, plan setup.Plan) []string {
	port := daemonconfig.DefaultDashboardPort
	if a.Port != "" {
		port = a.Port
	}
	switch a.Exposure {
	case setup.ExposureLoopback:
		return []string{"Open the panel from your computer:", "  ssh -L " + port + ":127.0.0.1:" + port + " USER@THIS_SERVER, then http://localhost:" + port}
	case setup.ExposureTunnel:
		return []string{"Point your tunnel at http://127.0.0.1:" + port + ", for example:", "  cloudflared tunnel --url http://127.0.0.1:" + port, "Protect the public hostname with Cloudflare Access."}
	case setup.ExposureVPN:
		return []string{"Open the panel from a device on the VPN: http://<this server's VPN address>:" + port}
	case setup.ExposureProxy:
		return []string{"Point your reverse proxy at http://" + plan.DashboardListen[0] + " and keep X-Forwarded-For set."}
	case setup.ExposureDomain:
		return []string{"Point " + plan.DashboardDomain + " at this server and keep ports 80 and 443 open.", "The certificate is issued automatically; then open https://" + plan.DashboardDomain}
	}
	return nil
}
