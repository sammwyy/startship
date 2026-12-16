package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var publicDNSLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

const PublicWebhookHTTPWarning = "HTTP sends GitHub webhook payloads unencrypted. GitHub signs the payload, but the signature does not encrypt it. Use an HTTPS domain for encrypted delivery."

// NormalizePublicURL accepts an origin, a DNS hostname or an IP address.
// Bare DNS names default to HTTPS; bare IP addresses default to HTTP.
func NormalizePublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	invalid := fmt.Errorf("Public webhook URL must be an HTTP(S) origin with a domain or IP address and optional port")
	if !strings.Contains(raw, "://") {
		if ip, err := netip.ParseAddr(raw); err == nil && ip.Is6() {
			raw = "[" + raw + "]"
		}
		u, err := url.Parse("//" + raw)
		if err != nil {
			return "", invalid
		}
		scheme := "https"
		if _, err := netip.ParseAddr(u.Hostname()); err == nil {
			scheme = "http"
		}
		raw = scheme + "://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || u.ForceQuery || u.RawQuery != "" ||
		strings.Contains(raw, "#") || strings.HasSuffix(u.Host, ":") {
		return "", invalid
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
		host = ip.Unmap().String()
		if u.Scheme == "https" {
			return "", fmt.Errorf("Public webhook URL requires a domain name for HTTPS; use HTTP for a direct IP address")
		}
	} else {
		if len(host) > 253 || !strings.Contains(host, ".") || strings.HasPrefix(u.Host, "[") {
			return "", invalid
		}
		for _, label := range strings.Split(host, ".") {
			if !publicDNSLabel.MatchString(label) {
				return "", invalid
			}
		}
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", invalid
		}
		port = strconv.Itoa(n)
	}
	if port == "" || u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443" {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	} else {
		host = net.JoinHostPort(host, port)
	}
	return u.Scheme + "://" + host, nil
}
