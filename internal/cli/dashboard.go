package cli

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	daemonconfig "github.com/sammwyy/startship/internal/config"
)

func listenPort(entries []any, fallback string) string {
	for _, entry := range entries {
		if s, ok := entry.(string); ok {
			if _, port, err := net.SplitHostPort(strings.TrimSpace(s)); err == nil && port != "" {
				return port
			}
		}
	}
	return fallback
}

func validatePort(port string) (string, error) {
	port = strings.TrimSpace(port)
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return "", fmt.Errorf("invalid port %q", port)
	}
	return strconv.Itoa(n), nil
}

func buildInterfaceListens(raw, port string) ([]string, error) {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	anyFound := false
	for _, part := range parts {
		iface := strings.TrimSpace(part)
		if iface == "" {
			return nil, fmt.Errorf("empty interface entry")
		}
		switch strings.ToLower(iface) {
		case "any", "all", "*":
			anyFound = true
			out = append(out, ":"+port)
		default:
			addr := net.JoinHostPort(iface, port)
			if err := daemonconfig.ValidateListen(addr); err != nil {
				return nil, err
			}
			out = append(out, addr)
		}
	}
	if anyFound && len(out) > 1 {
		return nil, fmt.Errorf("cannot combine %q with specific interfaces", "any")
	}
	return out, nil
}

func replaceListenPort(entries []any, port string) ([]string, error) {
	if len(entries) == 0 {
		return []string{":" + port}, nil
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		s, ok := entry.(string)
		if !ok {
			return nil, fmt.Errorf("invalid listen address entry")
		}
		host, _, err := net.SplitHostPort(strings.TrimSpace(s))
		if err != nil {
			return nil, err
		}
		if host == "" {
			out = append(out, ":"+port)
		} else {
			out = append(out, net.JoinHostPort(host, port))
		}
	}
	return out, nil
}

func (c *cli) runInterfaces(args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("usage: interfaces")
	}
	v, err := c.request("GET", "system/interfaces", nil)
	if err != nil {
		return err
	}
	if c.raw {
		return c.print(v)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return c.print(v)
	}
	list, ok := m["interfaces"].([]any)
	if !ok {
		return c.print(v)
	}
	if len(list) == 0 {
		fmt.Fprintln(c.out, "none")
		return nil
	}
	for _, item := range list {
		iface, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := iface["name"].(string)
		up, _ := iface["up"].(bool)
		loopback, _ := iface["loopback"].(bool)
		var addrs []string
		if rawAddrs, ok := iface["addresses"].([]any); ok {
			for _, a := range rawAddrs {
				if s, ok := a.(string); ok {
					addrs = append(addrs, s)
				}
			}
		}
		state := "down"
		if up {
			state = "up"
		}
		if loopback {
			state += ",loopback"
		}
		fmt.Fprintf(c.out, "%s\t%s\t%s\n", name, state, strings.Join(addrs, ","))
	}
	return nil
}

func (c *cli) runDashboard(args []string) error {
	const path = "system/dashboard"
	const usage = "usage: dashboard [show | set [--listen ADDR[,ADDR]] [--interface IFACE[,IFACE]|any] [--port PORT] [--domain HOST] [--trusted-proxies CIDR[,CIDR]] [--public-url ORIGIN]]"
	op := "show"
	if len(args) > 0 {
		op, args = args[0], args[1:]
	}
	var listenEntries []string
	var ifaceValue string
	var portValue string
	var hasDomain bool
	var domainValue string
	var publicURL *string
	var hasTrustedProxies bool
	var trustedProxiesValue []string
	switch op {
	case "show":
		if len(args) != 0 {
			return fmt.Errorf("%s", usage)
		}
	case "set":
		opts, err := parseAccessArgs(args, "listen interface port domain trusted-proxies public-url")
		if err != nil {
			return err
		}
		if len(opts.positional) != 0 || len(opts.flags) == 0 {
			return fmt.Errorf("%s", usage)
		}
		if opts.has("listen") && (opts.has("interface") || opts.has("port")) {
			return fmt.Errorf("cannot combine --listen with --interface or --port")
		}
		if opts.has("listen") {
			entries := strings.Split(opts.value("listen"), ",")
			for i := range entries {
				entries[i] = strings.TrimSpace(entries[i])
				if err := daemonconfig.ValidateListen(entries[i]); err != nil {
					return fmt.Errorf("--listen: %w", err)
				}
			}
			listenEntries = entries
		}
		if opts.has("port") {
			p, err := validatePort(opts.value("port"))
			if err != nil {
				return fmt.Errorf("--port: %w", err)
			}
			portValue = p
		}
		if opts.has("interface") {
			ifaceValue = opts.value("interface")
			if _, err := buildInterfaceListens(ifaceValue, "9000"); err != nil {
				return fmt.Errorf("--interface: %w", err)
			}
		}
		if opts.has("domain") {
			hasDomain = true
			domainValue = strings.TrimSpace(opts.value("domain"))
		}
		if opts.has("public-url") {
			value, err := daemonconfig.NormalizePublicURL(opts.value("public-url"))
			if err != nil {
				return err
			}
			publicURL = &value
		}
		if opts.has("trusted-proxies") {
			hasTrustedProxies = true
			raw := strings.TrimSpace(opts.value("trusted-proxies"))
			if raw == "" {
				trustedProxiesValue = []string{}
			} else {
				for _, entry := range strings.Split(raw, ",") {
					if trimmed := strings.TrimSpace(entry); trimmed != "" {
						trustedProxiesValue = append(trustedProxiesValue, trimmed)
					}
				}
			}
		}
	default:
		return fmt.Errorf("unknown dashboard command %q; %s", op, usage)
	}

	if op == "show" {
		current, err := c.request("GET", path, nil)
		if err != nil {
			return err
		}
		return c.print(current)
	}

	payload := map[string]any{}
	if len(listenEntries) > 0 || ifaceValue != "" || portValue != "" {
		current, err := c.request("GET", path, nil)
		if err != nil {
			return err
		}
		m, ok := current.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid dashboard settings response")
		}
		currentListen, isList := m["dashboard_listen"].([]any)
		if !isList {
			return fmt.Errorf("invalid dashboard settings response")
		}
		nextListen := listenEntries
		if len(nextListen) == 0 {
			port := portValue
			if port == "" {
				port = listenPort(currentListen, "9000")
			}
			if ifaceValue != "" {
				nextListen, err = buildInterfaceListens(ifaceValue, port)
			} else {
				nextListen, err = replaceListenPort(currentListen, port)
			}
			if err != nil {
				return err
			}
		}
		payload["dashboard_listen"] = nextListen
	}
	if hasDomain {
		payload["dashboard_domain"] = domainValue
	}
	if publicURL != nil {
		payload["public_url"] = *publicURL
		if strings.HasPrefix(*publicURL, "http://") {
			out := c.out
			if c.raw {
				out = os.Stderr
			}
			fmt.Fprintln(out, "Warning:", daemonconfig.PublicWebhookHTTPWarning)
		}
	}
	if hasTrustedProxies {
		payload["trusted_proxies"] = trustedProxiesValue
	}
	result, err := c.request("PUT", path, payload)
	if err != nil {
		return err
	}
	return c.print(result)
}
