package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	daemonconfig "github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/setup"
	"golang.org/x/term"
)

const setupUsage = `usage: startship setup|init [options]
       startship setup token [--regenerate]
  Show or regenerate the dashboard setup code through the local Unix socket.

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
  --public-url ORIGIN       separate public webhook domain or IP (empty to disable)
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
		case "public-url":
			if _, err := daemonconfig.NormalizePublicURL(value); err != nil {
				return o, fmt.Errorf("--public-url: %w", err)
			}
			o.preset.PublicURL = str()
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
	if len(args) > 0 && args[0] == "token" {
		return c.runSetupToken(args[1:])
	}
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
	if interactive && o.preset.PublicURL == nil && o.target != "config" && c.Server != "" {
		var suggestion string
		if result, err := c.request("GET", "system/dashboard", nil); err == nil {
			if dashboard, ok := result.(map[string]any); ok {
				suggestion, _ = dashboard["suggested_public_url"].(string)
			}
		}
		w.RemotePublicURL = &suggestion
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
		if plan.PublicURL != nil && strings.HasPrefix(*plan.PublicURL, "http://") {
			fmt.Fprintln(c.out, "Warning:", daemonconfig.PublicWebhookHTTPWarning)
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
	if plan.PublicURL != nil && *plan.PublicURL != "" {
		fmt.Fprintln(c.out, "Make sure GitHub can reach "+*plan.PublicURL+" on the router. Startship uses it automatically when you create a GitHub App.")
		if strings.HasPrefix(*plan.PublicURL, "https://") && plan.ACMEEmail == "" {
			fmt.Fprintln(c.out, "For automatic HTTPS, configure the Node ACME account in a workspace’s Certificates and allow HTTP-01 on port 80.")
		}
	}
	return nil
}

func (c *cli) runSetupToken(args []string) error {
	method, endpoint := "GET", "setup/token"
	if len(args) == 1 && (args[0] == "--regenerate" || args[0] == "regenerate") {
		method, endpoint = "POST", "setup/token/regenerate"
	} else if len(args) != 0 {
		return errors.New("usage: startship setup token [--regenerate]")
	}
	local := *c
	local.Token, local.Refresh = "", ""
	local.socketPermissionDenied = false
	if socket := os.Getenv("STARTSHIP_SOCKET"); socket != "" {
		if !filepath.IsAbs(socket) {
			return errors.New("STARTSHIP_SOCKET must be an absolute path")
		}
		local.Server = (&url.URL{Scheme: "unix", Path: socket}).String()
	} else if !strings.HasPrefix(local.Server, "unix:///") {
		local.Server = "unix:///run/startship/startship.sock"
	}
	res, err := local.request(method, endpoint, nil)
	if err != nil {
		return fmt.Errorf("local setup code: %w", err)
	}
	payload, _ := res.(map[string]any)
	token, _ := payload["token"].(string)
	if token == "" {
		return errors.New("the daemon did not return a setup code")
	}
	heading, reset := "", ""
	if c.stdoutTerminal() && os.Getenv("NO_COLOR") == "" {
		heading, reset = "\033[1;36m", "\033[0m"
	}
	fmt.Fprintf(c.out, "%sStartship dashboard setup%s\n\n", heading, reset)
	if port, _ := payload["port"].(string); port != "" {
		fmt.Fprintf(c.out, "  Dashboard port: %s\n", port)
	}
	if urls, _ := payload["urls"].([]any); len(urls) > 0 {
		fmt.Fprintln(c.out, "  Open a dashboard URL:")
		for _, value := range urls {
			if origin, ok := value.(string); ok {
				fmt.Fprintf(c.out, "    %s\n", origin)
			}
		}
	}
	fmt.Fprintf(c.out, "\n  Paste this setup code into the dashboard: %s%s%s\n", heading, token, reset)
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
	b, err := json.MarshalIndent(plan.PoliciesPayload(), "", "  ")
	if err != nil {
		return err
	}
	if err := daemonconfig.WriteSetupSettings(path, plan.ConfigChanges(), append(b, '\n')); err != nil {
		return fmt.Errorf("write setup files for %s: %w", path, err)
	}
	return nil
}

type setupStep struct {
	name, path     string
	next, previous any
	resetMethod    string
}

func (c *cli) applySetupLive(plan setup.Plan) error {
	steps, err := c.preflightSetupLive(plan)
	if err != nil {
		return fmt.Errorf("setup preflight: %w", err)
	}
	for i, step := range steps {
		if _, err := c.request("PUT", step.path, step.next); err != nil {
			// A failed transport or response decode does not establish whether the write committed.
			var status apiStatusError
			if !errors.As(err, &status) || status.code >= 500 {
				i++
			}
			return c.rollbackSetupLive(fmt.Errorf("%s: %w", step.name, err), steps[:i])
		}
	}
	return nil
}

func (c *cli) preflightSetupLive(plan setup.Plan) ([]setupStep, error) {
	policies, err := c.setupSnapshot("system/policies", "git_source", "domains")
	if err != nil {
		return nil, err
	}
	steps := []setupStep{{name: "platform policies", path: "system/policies", next: plan.PoliciesPayload(), previous: policies}}
	if plan.ACMEEmail != "" {
		acme, err := c.setupSnapshot("system/acme", "email", "directory_url", "stored")
		if err != nil {
			return nil, err
		}
		email, emailOK := acme["email"].(string)
		directory, directoryOK := acme["directory_url"].(string)
		stored, storedOK := acme["stored"].(bool)
		if !emailOK || !directoryOK || !storedOK {
			return nil, errors.New("invalid ACME settings snapshot")
		}
		if stored && (!strings.Contains(email, "@") || !strings.HasPrefix(directory, "https://")) {
			return nil, errors.New("the existing ACME settings cannot be restored through the daemon API")
		}
		if directory == "" {
			directory = daemonconfig.Defaults().ACMEDirectory
		}
		check := daemonconfig.Defaults()
		check.ACMEEmail, check.ACMEDirectory = plan.ACMEEmail, directory
		if err := check.Validate(); err != nil {
			return nil, fmt.Errorf("ACME settings: %w", err)
		}
		if plan.ACMEEmail != email {
			step := setupStep{name: "ACME settings", path: "system/acme", next: map[string]string{"email": plan.ACMEEmail, "directory_url": directory}, previous: acme}
			if !stored {
				step.resetMethod = "DELETE"
				step.previous = nil
			}
			steps = append(steps, step)
		}
	}
	if plan.EnableRouter {
		router, err := c.setupSnapshot("system/router", "enabled", "http_listen", "https_listen")
		if err != nil {
			return nil, err
		}
		enabled, ok := router["enabled"].(bool)
		if !ok {
			return nil, errors.New("invalid router settings snapshot")
		}
		if !enabled {
			next := map[string]any{"enabled": true, "http_listen": router["http_listen"], "https_listen": router["https_listen"]}
			if err := c.checkSetupLiveStep("system/router", next); err != nil {
				return nil, fmt.Errorf("router: %w", err)
			}
			steps = append(steps, setupStep{name: "router", path: "system/router", next: next, previous: router})
		}
	}
	fields := []string{"dashboard_listen", "dashboard_domain", "trusted_proxies"}
	if plan.PublicURL != nil {
		fields = append(fields, "public_url")
	}
	dashboard, err := c.setupSnapshot("system/dashboard", fields...)
	if err != nil {
		return nil, err
	}
	next := map[string]any{
		"dashboard_listen": plan.DashboardListen, "dashboard_domain": plan.DashboardDomain,
		"trusted_proxies": plan.TrustedProxies,
	}
	preflight := map[string]any{
		"dashboard_listen": next["dashboard_listen"], "dashboard_domain": next["dashboard_domain"],
		"trusted_proxies": next["trusted_proxies"], "enable_router": plan.EnableRouter,
	}
	if plan.PublicURL != nil {
		next["public_url"], preflight["public_url"] = *plan.PublicURL, *plan.PublicURL
	}
	if err := c.checkSetupLiveStep("system/dashboard", preflight); err != nil {
		return nil, fmt.Errorf("dashboard: %w", err)
	}
	return append(steps, setupStep{name: "dashboard", path: "system/dashboard", next: next, previous: dashboard}), nil
}

func (c *cli) checkSetupLiveStep(path string, body any) error {
	_, err := c.request("POST", path, body)
	var status apiStatusError
	if errors.As(err, &status) && status.code == 405 {
		return fmt.Errorf("the daemon does not support setup preflight; upgrade startshipd: %w", err)
	}
	return err
}

func (c *cli) setupSnapshot(path string, fields ...string) (map[string]any, error) {
	result, err := c.request("GET", path, nil)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	m, _ := result.(map[string]any)
	snapshot := make(map[string]any, len(fields))
	for _, field := range fields {
		if m[field] == nil {
			return nil, fmt.Errorf("invalid %s snapshot: missing %s", path, field)
		}
		snapshot[field] = m[field]
	}
	return snapshot, nil
}

func (c *cli) rollbackSetupLive(cause error, steps []setupStep) error {
	var failures []error
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		method := step.resetMethod
		if method == "" {
			method = "PUT"
		}
		if _, err := c.request(method, step.path, step.previous); err != nil {
			failures = append(failures, fmt.Errorf("%s was not confirmed restored: %w", step.name, err))
		}
	}
	if len(failures) != 0 {
		return errors.Join(cause, fmt.Errorf("partial setup; inspect daemon settings: %w", errors.Join(failures...)))
	}
	if len(steps) != 0 {
		return fmt.Errorf("%w (earlier setup writes rolled back)", cause)
	}
	return cause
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
