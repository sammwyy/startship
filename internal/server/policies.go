package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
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
		if input.GitSource == nil && input.Domains == nil {
			fail(w, http.StatusBadRequest, "git_source or domains policy is required")
			return
		}
		a.certMu.Lock()
		defer a.certMu.Unlock()
		next := a.platformPolicies()
		previousDomains := next.Domains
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
		})
		a.live.publish(liveEvent{id: "system_policies", changeKey: "system_policies"})
		reply(w, http.StatusOK, next)
	default:
		w.Header().Set("Allow", "GET, PUT")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

var (
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	benchPrefix = netip.MustParsePrefix("198.18.0.0/15")
)

func isBlockedGitIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || !ip.IsGlobalUnicast() {
		return true
	}
	if cgnatPrefix.Contains(ip) || benchPrefix.Contains(ip) {
		return true
	}
	return false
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
	if err := detect.ValidateGit(raw); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid git URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "file":
		if !policy.AllowLocal {
			return fmt.Errorf("host-local Git repositories (file:// and local paths) are disabled by platform policy")
		}
		return nil
	case "https", "http", "ssh":
		host := strings.TrimSpace(u.Hostname())
		if host == "" {
			return fmt.Errorf("git URL must include a hostname")
		}
		if policy.AllowPrivateNetwork {
			return nil
		}
		if isLocalHostname(host) {
			return fmt.Errorf("private and local Git repository hosts are disabled by platform policy")
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			if isBlockedGitIP(ip) {
				return fmt.Errorf("private and link-local Git repository addresses are disabled by platform policy")
			}
			return nil
		}
		if resolveDNS {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ips, err := a.lookupGitHostIPs(ctx, host)
			if err != nil {
				return fmt.Errorf("cannot resolve git host %q: %w", host, err)
			}
			for _, ip := range ips {
				if isBlockedGitIP(ip) {
					return fmt.Errorf("git host %q resolves to a private or link-local address blocked by platform policy", host)
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported git URL scheme")
	}
}
