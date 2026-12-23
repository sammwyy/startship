package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

const DefaultPath = "/etc/startship/config/startship.toml"
const DefaultDashboardPort = "9000"
const DefaultDashboardListen = "127.0.0.1:" + DefaultDashboardPort
const DefaultDashboardURL = "http://localhost:" + DefaultDashboardPort

type Daemon struct {
	AgentEnabled             bool     `toml:"agent_enabled"`
	AgentAddr                string   `toml:"agent_addr"`
	AgentURL                 string   `toml:"agent_url"`
	AgentTailscaleOnly       bool     `toml:"agent_tailscale_only"`
	DashboardListen          []string `toml:"dashboard_listen"`
	HTTPListen               []string `toml:"http_listen"`
	HTTPSListen              []string `toml:"https_listen"`
	DataDir                  string   `toml:"data_dir"`
	DatabaseURL              string   `toml:"database_url"`
	DatabasePasswordFile     string   `toml:"database_password_file"`
	DashboardDomain          string   `toml:"dashboard_domain"`
	PublicURL                string   `toml:"public_url"`
	ACMEEmail                string   `toml:"acme_email"`
	ACMEDirectory            string   `toml:"acme_directory"`
	SocketPath               string   `toml:"socket_path"`
	TrustedProxies           []string `toml:"trusted_proxies"`
	GeoIPDatabase            string   `toml:"geoip_database"`
	NetworkFirewall          bool     `toml:"network_firewall"`
	RouterDisabled           bool     `toml:"router_disabled"`
	ConfigPath               string   `toml:"-"`
	DashboardListenExplicit  bool     `toml:"-"`
	RouterDisabledOverridden bool     `toml:"-"`
}

var environment = map[string]string{
	"agent_enabled": "STARTSHIP_AGENT_ENABLED", "agent_addr": "STARTSHIP_AGENT_ADDR",
	"agent_url": "STARTSHIP_AGENT_URL", "agent_tailscale_only": "STARTSHIP_AGENT_TAILSCALE_ONLY",
	"dashboard_listen": "STARTSHIP_DASHBOARD_ADDR", "http_listen": "STARTSHIP_HTTP_ADDR", "https_listen": "STARTSHIP_HTTPS_ADDR",
	"data_dir": "STARTSHIP_DATA", "database_url": "STARTSHIP_DATABASE_URL", "database_password_file": "STARTSHIP_DATABASE_PASSWORD_FILE",
	"dashboard_domain": "STARTSHIP_DASHBOARD_DOMAIN", "acme_email": "STARTSHIP_ACME_EMAIL", "public_url": "STARTSHIP_PUBLIC_URL",
	"acme_directory": "STARTSHIP_ACME_DIRECTORY", "socket_path": "STARTSHIP_SOCKET",
	"trusted_proxies": "STARTSHIP_TRUSTED_PROXIES", "geoip_database": "STARTSHIP_GEOIP_DB",
	"network_firewall": "STARTSHIP_NETWORK_FIREWALL", "router_disabled": "STARTSHIP_ROUTER_DISABLED",
}

func (d *Daemon) bools() map[string]*bool {
	return map[string]*bool{"network_firewall": &d.NetworkFirewall, "router_disabled": &d.RouterDisabled, "agent_enabled": &d.AgentEnabled, "agent_tailscale_only": &d.AgentTailscaleOnly}
}

func (d *Daemon) strings() map[string]*string {
	return map[string]*string{"data_dir": &d.DataDir, "database_url": &d.DatabaseURL, "database_password_file": &d.DatabasePasswordFile, "dashboard_domain": &d.DashboardDomain, "public_url": &d.PublicURL, "acme_email": &d.ACMEEmail, "acme_directory": &d.ACMEDirectory, "socket_path": &d.SocketPath, "geoip_database": &d.GeoIPDatabase, "agent_addr": &d.AgentAddr, "agent_url": &d.AgentURL}
}
func (d *Daemon) lists() map[string]*[]string {
	return map[string]*[]string{"dashboard_listen": &d.DashboardListen, "http_listen": &d.HTTPListen, "https_listen": &d.HTTPSListen, "trusted_proxies": &d.TrustedProxies}
}
func Defaults() Daemon {
	return Daemon{DashboardListen: []string{DefaultDashboardListen}, HTTPListen: []string{":80"}, HTTPSListen: []string{":443"}, DataDir: DataDirectory(), ACMEDirectory: "https://acme-v02.api.letsencrypt.org/directory"}
}
func Path(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if p := os.Getenv("STARTSHIP_CONFIG"); p != "" {
		return p
	}
	return DefaultPath
}
func Read(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}
func Parse(b []byte, d *Daemon) error {
	_, err := parse(b, d)
	return err
}

func parse(b []byte, d *Daemon) (toml.MetaData, error) {
	meta, err := toml.Decode(string(b), d)
	if err != nil {
		return meta, err
	}
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return meta, fmt.Errorf("unknown daemon setting: %s", unknown[0])
	}
	return meta, nil
}

type listenFlag []string

func (v *listenFlag) String() string     { return strings.Join(*v, ",") }
func (v *listenFlag) Set(s string) error { *v = append(*v, strings.Split(s, ",")...); return nil }

func Load(args []string, out io.Writer) (Daemon, error) {
	var values Daemon
	var file string
	f := flag.NewFlagSet("startshipd", flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&file, "config", "", "daemon TOML file (STARTSHIP_CONFIG, else "+DefaultPath+" if present)")
	for key, p := range values.bools() {
		f.BoolVar(p, strings.ReplaceAll(key, "_", "-"), false, "override "+key+" ("+environment[key]+")")
	}
	for key, p := range values.strings() {
		f.StringVar(p, strings.ReplaceAll(key, "_", "-"), "", "override "+key+" ("+environment[key]+")")
	}
	for key, p := range values.lists() {
		f.Var((*listenFlag)(p), strings.ReplaceAll(key, "_", "-"), "listen host:port or interface:port; comma-separated/repeatable ("+environment[key]+")")
	}
	f.Usage = func() {
		fmt.Fprintln(out, "Usage: startshipd [flags]\nListener precedence: TOML file > flags > environment > defaults.\nOther settings: flags > environment > TOML file > defaults.\nDefaults: dashboard "+DefaultDashboardListen+"; HTTP :80; HTTPS :443; data ./_data.\n--version prints the build version.")
		f.PrintDefaults()
	}
	if err := f.Parse(args); err != nil {
		return Daemon{}, err
	}
	if f.NArg() != 0 {
		return Daemon{}, fmt.Errorf("unexpected arguments: %s", strings.Join(f.Args(), " "))
	}
	d := Defaults()
	path := Path(file)
	d.ConfigPath = path
	b, err := os.ReadFile(path)
	if err != nil && !(errors.Is(err, os.ErrNotExist) && file == "" && os.Getenv("STARTSHIP_CONFIG") == "") {
		return d, fmt.Errorf("config %s: %w", path, err)
	}
	meta, err := parse(b, &d)
	if err != nil {
		return d, fmt.Errorf("config %s: %w", path, err)
	}
	savedListener := func(key string) bool {
		switch key {
		case "dashboard_listen", "http_listen", "https_listen", "public_url", "agent_enabled", "agent_addr", "agent_url", "agent_tailscale_only":
			return meta.IsDefined(key)
		default:
			return false
		}
	}
	d.DashboardListenExplicit = savedListener("dashboard_listen") || os.Getenv(environment["dashboard_listen"]) != ""
	for key, p := range d.strings() {
		if savedListener(key) {
			continue
		}
		if s := os.Getenv(environment[key]); s != "" {
			*p = s
		}
	}
	for key, p := range d.lists() {
		if savedListener(key) {
			continue
		}
		if s := os.Getenv(environment[key]); s != "" {
			*p = strings.Split(s, ",")
		}
	}
	for key, p := range d.bools() {
		if savedListener(key) {
			continue
		}
		if s := os.Getenv(environment[key]); s != "" {
			value, err := strconv.ParseBool(s)
			if err != nil {
				return d, fmt.Errorf("%s: %w", environment[key], err)
			}
			*p = value
			if key == "router_disabled" {
				d.RouterDisabledOverridden = true
			}
		}
	}
	f.Visit(func(v *flag.Flag) {
		key := strings.ReplaceAll(v.Name, "-", "_")
		if key == "dashboard_listen" {
			d.DashboardListenExplicit = true
		}
		if key == "router_disabled" {
			d.RouterDisabledOverridden = true
		}
		if p, ok := d.bools()[key]; ok && !savedListener(key) {
			*p = *values.bools()[key]
		}
		if p, ok := d.strings()[key]; ok && !savedListener(key) {
			*p = *values.strings()[key]
		}
		if p, ok := d.lists()[key]; ok && !savedListener(key) {
			*p = *values.lists()[key]
		}
	})
	explicitEnabled := false
	f.Visit(func(v *flag.Flag) { explicitEnabled = explicitEnabled || v.Name == "agent-enabled" })
	if !savedListener("agent_enabled") && !explicitEnabled && os.Getenv(environment["agent_enabled"]) == "" {
		d.AgentEnabled = d.AgentAddr != "" || d.AgentURL != ""
	}
	return d, d.Validate()
}

func (d *Daemon) Validate() error {
	for key, p := range d.lists() {
		if key == "trusted_proxies" {
			for i, s := range *p {
				s = strings.TrimSpace(s)
				(*p)[i] = s
				if _, err := netip.ParsePrefix(s); err != nil {
					return fmt.Errorf("trusted_proxies[%d]: invalid CIDR %q", i, s)
				}
			}
			continue
		}
		if len(*p) == 0 && !(d.RouterDisabled && (key == "http_listen" || key == "https_listen")) {
			return fmt.Errorf("%s needs at least one listen address", key)
		}
		for i, s := range *p {
			s = strings.TrimSpace(s)
			(*p)[i] = s
			if err := ValidateListen(s); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	if strings.TrimSpace(d.DataDir) == "" {
		return fmt.Errorf("data_dir cannot be empty")
	}
	if d.DatabasePasswordFile != "" && !filepath.IsAbs(d.DatabasePasswordFile) {
		return fmt.Errorf("database_password_file must be an absolute path")
	}
	if d.ACMEEmail != "" {
		if _, err := mail.ParseAddress(d.ACMEEmail); err != nil {
			return fmt.Errorf("invalid acme_email: %w", err)
		}
	}
	if d.ACMEDirectory != "" {
		u, err := url.Parse(d.ACMEDirectory)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("acme_directory must be an HTTPS URL")
		}
	}
	if strings.ContainsAny(d.DashboardDomain, "/ \t\n") {
		return fmt.Errorf("dashboard_domain must be a hostname")
	}
	publicURL, err := NormalizePublicURL(d.PublicURL)
	if err != nil {
		return err
	}
	if publicURL != "" {
		u, _ := url.Parse(publicURL)
		if strings.EqualFold(u.Hostname(), strings.TrimSuffix(strings.TrimSpace(d.DashboardDomain), ".")) {
			return fmt.Errorf("Public webhook URL must use a different host from the HTTPS admin domain")
		}
		if d.RouterDisabled {
			return fmt.Errorf("Public webhook URL requires the public router")
		}
		port := u.Port()
		if port == "" {
			port = "80"
			if u.Scheme == "https" {
				port = "443"
			}
		}
		for _, address := range d.DashboardListen {
			_, dashboardPort, _ := net.SplitHostPort(address)
			n, _ := strconv.Atoi(dashboardPort)
			if strconv.Itoa(n) == port {
				return fmt.Errorf("Public webhook URL must use a router port, not a dashboard listen port")
			}
		}
	}
	d.PublicURL = publicURL
	return nil
}
func ValidateListen(s string) error {
	_, port, err := net.SplitHostPort(s)
	if err != nil {
		return fmt.Errorf("invalid listen entry %q: use host:port, :port or interface:port: %w", s, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("invalid listen port in %q", s)
	}
	return nil
}

func Resolve(entries []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, entry := range entries {
		if err := ValidateListen(entry); err != nil {
			return nil, err
		}
		host, port, _ := net.SplitHostPort(entry)
		ipHost := strings.Split(host, "%")[0]
		if host == "" || net.ParseIP(ipHost) != nil {
			add(entry)
			continue
		}
		iface, err := net.InterfaceByName(host)
		if err == nil {
			addresses, err := iface.Addrs()
			if err != nil {
				return nil, fmt.Errorf("interface %s: %w", host, err)
			}
			if len(addresses) == 0 {
				return nil, fmt.Errorf("interface %s has no addresses", host)
			}
			for _, address := range addresses {
				ip, _, err := net.ParseCIDR(address.String())
				if err != nil {
					return nil, err
				}
				h := ip.String()
				if ip.IsLinkLocalUnicast() && ip.To4() == nil {
					h += "%" + iface.Name
				}
				add(net.JoinHostPort(h, port))
			}
			continue
		}
		addresses, lookupErr := net.LookupHost(host)
		if lookupErr != nil {
			return nil, fmt.Errorf("listen %q: interface %q does not exist and hostname cannot be resolved: %w", entry, host, lookupErr)
		}
		for _, address := range addresses {
			add(net.JoinHostPort(address, port))
		}
	}
	return out, nil
}

// Export keeps URL generation, socket defaults and legacy integrations in sync.
func (d *Daemon) Export() error {
	return d.export()
}

func (d *Daemon) ExportRouter() error {
	return d.export("http_listen", "https_listen", "router_disabled")
}

func (d *Daemon) ExportDashboard() error {
	return d.export("dashboard_listen", "dashboard_domain", "trusted_proxies")
}

func (d *Daemon) export(keys ...string) error {
	included := func(key string) bool {
		for _, k := range keys {
			if k == key {
				return true
			}
		}
		return len(keys) == 0
	}
	for key, p := range d.bools() {
		if !included(key) {
			continue
		}
		if err := os.Setenv(environment[key], strconv.FormatBool(*p)); err != nil {
			return err
		}
	}
	for key, p := range d.strings() {
		if !included(key) || key == "database_url" || key == "database_password_file" {
			continue
		}
		if err := os.Setenv(environment[key], *p); err != nil {
			return err
		}
	}
	for key, p := range d.lists() {
		if !included(key) {
			continue
		}
		value := ""
		if key == "trusted_proxies" {
			value = strings.Join(*p, ",")
		} else if len(*p) > 0 {
			value = (*p)[0]
		}
		if err := os.Setenv(environment[key], value); err != nil {
			return err
		}
	}
	return nil
}

// SetupPoliciesPath is where `startship setup` leaves platform policies for
// a daemon that is not running yet; the daemon applies them on start.
func SetupPoliciesPath(configPath string) string {
	return filepath.Join(filepath.Dir(Path(configPath)), "setup-policies.json")
}
