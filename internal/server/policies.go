package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/detect"
)

type GitSourcePolicy struct {
	AllowLocal          bool `json:"allow_local"`
	AllowPrivateNetwork bool `json:"allow_private_network"`
}

type DomainPlatformPolicy struct {
	RequireDNSVerification bool `json:"require_dns_verification"`
	RestrictProjectDomains bool `json:"restrict_project_domains"`
	AdminBypass            bool `json:"admin_bypass"`
}

type PlatformPolicies struct {
	GitSource GitSourcePolicy      `json:"git_source"`
	Domains   DomainPlatformPolicy `json:"domains"`
	Security  SecurityPolicy       `json:"security"`
}

type SecurityPolicy struct {
	RequireTOTP bool `json:"require_totp"`
}

type totpImpact struct {
	UsersNeedingEnrollment int64 `json:"users_needing_enrollment"`
	TokensNewlyBlocked     int64 `json:"tokens_newly_blocked"`
	TokensUsedRecently     int64 `json:"tokens_used_recently"`
}

const totpImpactRecentWindow = 7 * 24 * time.Hour

func (a *Server) totpImpactAPI(w http.ResponseWriter, r *http.Request, x *access) {
	if !x.admin {
		fail(w, http.StatusForbidden, "only Platform Admins can preview two-factor enforcement")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	now := time.Now()
	var impact totpImpact
	err := a.store.DB.QueryRowContext(r.Context(), `
		SELECT (SELECT COUNT(*) FROM users WHERE totp_secret_id IS NULL),
		       COUNT(*), COUNT(*) FILTER (WHERE t.last_used_at >= ?)
		FROM access_tokens t JOIN users u ON u.id=t.user_id
		WHERE (t.expires=0 OR t.expires>?) AND (t.api<>0 OR t.mcp<>0)
		  AND u.totp_secret_id IS NULL AND NOT `+totpRequiredSQL,
		now.Add(-totpImpactRecentWindow).Unix(), now.Unix()).
		Scan(&impact.UsersNeedingEnrollment, &impact.TokensNewlyBlocked, &impact.TokensUsedRecently)
	if err != nil {
		fail(w, http.StatusInternalServerError, "two-factor impact unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusOK, impact)
}

const platformPoliciesSettingKey = "platform_policies"

func defaultPlatformPolicies() PlatformPolicies {
	return PlatformPolicies{
		GitSource: GitSourcePolicy{
			AllowLocal:          false,
			AllowPrivateNetwork: false,
		},
		Domains: DomainPlatformPolicy{
			RequireDNSVerification: false,
			RestrictProjectDomains: true,
			AdminBypass:            false,
		},
	}
}

func platformPoliciesFrom(q domainQuery) PlatformPolicies {
	p := defaultPlatformPolicies()
	if q == nil {
		return p
	}
	var raw string
	if err := q.QueryRow("SELECT value FROM settings WHERE key=?", platformPoliciesSettingKey).Scan(&raw); err != nil {
		return p
	}
	_ = json.Unmarshal([]byte(raw), &p)
	return p
}

func (a *Server) platformPolicies() PlatformPolicies {
	if a.store == nil || a.store.DB == nil {
		return defaultPlatformPolicies()
	}
	return platformPoliciesFrom(a.store.DB)
}

func (a *Server) savePlatformPolicies(p PlatformPolicies) error {
	if a.store == nil || a.store.DB == nil {
		return fmt.Errorf("store unavailable")
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = a.store.DB.Exec(
		"INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",
		platformPoliciesSettingKey, string(b),
	)
	return err
}

func (a *Server) policiesAPI(w http.ResponseWriter, r *http.Request, uid string, x *access) {
	switch r.Method {
	case http.MethodGet:
		reply(w, http.StatusOK, a.platformPolicies())
	case http.MethodPut:
		if !x.admin {
			fail(w, http.StatusForbidden, "only Platform Admins can update platform policies")
			return
		}
		var input struct {
			Security *struct {
				RequireTOTP *bool `json:"require_totp"`
			} `json:"security"`
			GitSource *struct {
				AllowLocal          *bool `json:"allow_local"`
				AllowPrivateNetwork *bool `json:"allow_private_network"`
			} `json:"git_source"`
			Domains *struct {
				RequireDNSVerification *bool `json:"require_dns_verification"`
				RestrictProjectDomains *bool `json:"restrict_project_domains"`
				AdminBypass            *bool `json:"admin_bypass"`
			} `json:"domains"`
		}
		if err := decode(w, r, &input); err != nil {
			fail(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if input.GitSource == nil && input.Domains == nil && input.Security == nil {
			fail(w, http.StatusBadRequest, "git_source, domains or security policy is required")
			return
		}
		a.certMu.Lock()
		defer a.certMu.Unlock()
		next := a.platformPolicies()
		previousDomains := next.Domains
		if input.Security != nil && input.Security.RequireTOTP != nil {
			next.Security.RequireTOTP = *input.Security.RequireTOTP
		}
		if input.GitSource != nil {
			if input.GitSource.AllowLocal != nil {
				next.GitSource.AllowLocal = *input.GitSource.AllowLocal
			}
			if input.GitSource.AllowPrivateNetwork != nil {
				next.GitSource.AllowPrivateNetwork = *input.GitSource.AllowPrivateNetwork
			}
		}
		if input.Domains != nil {
			if input.Domains.RequireDNSVerification != nil {
				next.Domains.RequireDNSVerification = *input.Domains.RequireDNSVerification
			}
			if input.Domains.RestrictProjectDomains != nil {
				next.Domains.RestrictProjectDomains = *input.Domains.RestrictProjectDomains
			}
			if input.Domains.AdminBypass != nil {
				next.Domains.AdminBypass = *input.Domains.AdminBypass
			}
		}
		if err := a.savePlatformPolicies(next); err != nil {
			fail(w, http.StatusInternalServerError, "cannot save platform policies")
			return
		}
		if next.Domains != previousDomains {
			a.refresh()
		}
		a.audit(r.Context(), uid, "system.policies", "platform policies", scopePlatform, "", map[string]string{
			"git_allow_local":          strconv.FormatBool(next.GitSource.AllowLocal),
			"git_allow_private":        strconv.FormatBool(next.GitSource.AllowPrivateNetwork),
			"require_dns_verification": strconv.FormatBool(next.Domains.RequireDNSVerification),
			"restrict_project_domains": strconv.FormatBool(next.Domains.RestrictProjectDomains),
			"admin_bypass":             strconv.FormatBool(next.Domains.AdminBypass),
			"require_totp":             strconv.FormatBool(next.Security.RequireTOTP),
		})
		a.live.publish(liveEvent{id: "system_policies", changeKey: "system_policies"})
		reply(w, http.StatusOK, next)
	default:
		w.Header().Set("Allow", "GET, PUT")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func isLocalHostname(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal")
}

func (a *Server) lookupGitHostIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if a.lookupNetIP != nil {
		return a.lookupNetIP(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (a *Server) validateGitSource(raw string, resolveDNS bool) error {
	return a.validateGitSourceWithPolicy(raw, a.platformPolicies().GitSource, resolveDNS)
}

func (a *Server) validateGitSourceWithPolicy(raw string, policy GitSourcePolicy, resolveDNS bool) error {
	_, err := a.checkGitSource(raw, policy, resolveDNS)
	return err
}

// checkGitSource validates raw against policy. When it resolves the host, it
// returns the addresses it approved so the caller can pin the connection to them.
func (a *Server) checkGitSource(raw string, policy GitSourcePolicy, resolveDNS bool) ([]netip.Addr, error) {
	if err := detect.ValidateGit(raw); err != nil {
		return nil, err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid git URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "file":
		if !policy.AllowLocal {
			return nil, fmt.Errorf("host-local Git repositories (file:// and local paths) are disabled by platform policy")
		}
		return nil, nil
	case "https", "http", "ssh":
		host := strings.TrimSpace(u.Hostname())
		if host == "" {
			return nil, fmt.Errorf("git URL must include a hostname")
		}
		if policy.AllowPrivateNetwork {
			return nil, nil
		}
		if isLocalHostname(host) {
			return nil, fmt.Errorf("private and local Git repository hosts are disabled by platform policy")
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			if !isPublicDestinationIP(ip) {
				return nil, fmt.Errorf("private and link-local Git repository addresses are disabled by platform policy")
			}
			return nil, nil
		}
		if !resolveDNS {
			return nil, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ips, err := a.lookupGitHostIPs(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("cannot resolve git host %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("cannot resolve git host %q", host)
		}
		addrs := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			if !isPublicDestinationIP(ip) {
				return nil, fmt.Errorf("git host %q resolves to a private or link-local address blocked by platform policy", host)
			}
			addrs = append(addrs, ip.Unmap())
		}
		return addrs, nil
	default:
		return nil, fmt.Errorf("unsupported git URL scheme")
	}
}

type gitConfigEntry struct{ key, value string }

// gitConnection holds git settings that confine a clone or fetch to the
// destination checkGitSource approved: git must not resolve the host again
// (DNS rebinding) or follow an HTTP redirect to an unchecked destination.
type gitConnection struct {
	config []gitConfigEntry
	env    []string
}

func (c gitConnection) args() []string {
	args := make([]string, 0, 2*len(c.config))
	for _, e := range c.config {
		args = append(args, "-c", e.key+"="+e.value)
	}
	return args
}

func gitConfigEnv(entries []gitConfigEntry) []string {
	env := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(len(entries))}
	for i, e := range entries {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, e.key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, e.value))
	}
	return env
}

// gitSourceConnection validates raw against the platform Git source policy and
// returns the settings that make git connect only to the validated addresses.
func (a *Server) gitSourceConnection(raw string) (gitConnection, error) {
	policy := a.platformPolicies().GitSource
	addrs, err := a.checkGitSource(raw, policy, true)
	if err != nil || policy.AllowPrivateNetwork {
		return gitConnection{}, err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return gitConnection{}, fmt.Errorf("invalid git URL")
	}
	return pinnedGitConnection(u, addrs), nil
}

func pinnedGitConnection(u *url.URL, addrs []netip.Addr) gitConnection {
	var c gitConnection
	scheme := strings.ToLower(u.Scheme)
	if scheme == "http" || scheme == "https" {
		c.config = append(c.config, gitConfigEntry{"http.followRedirects", "false"})
	}
	if len(addrs) == 0 {
		return c
	}
	host, port := u.Hostname(), u.Port()
	switch scheme {
	case "http", "https":
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[scheme]
		}
		list := make([]string, len(addrs))
		for i, ip := range addrs {
			list[i] = ip.String()
			if ip.Is6() {
				list[i] = "[" + list[i] + "]"
			}
		}
		c.config = append(c.config, gitConfigEntry{"http.curloptResolve", host + ":" + port + ":" + strings.Join(list, ",")})
	case "ssh":
		alias := host
		if port != "" && port != "22" {
			alias = "[" + host + "]:" + port
		}
		ssh := strings.TrimSpace(os.Getenv("GIT_SSH_COMMAND"))
		if ssh == "" {
			ssh = "ssh"
		}
		c.env = append(c.env, "GIT_SSH_COMMAND="+ssh+" -o HostName="+addrs[0].String()+" -o HostKeyAlias="+shellQuote(alias))
	}
	return c
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
