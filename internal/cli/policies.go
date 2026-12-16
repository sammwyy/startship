package cli

import (
	"fmt"
	"strconv"
	"strings"
)

func parseBoolFlag(name, raw string) (bool, error) {
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("--%s: expected true or false", name)
	}
	return v, nil
}

func (c *cli) runSystemPolicies(args []string) error {
	const path = "system/policies"
	const usage = "usage: system policies [show | set [--require-totp BOOL] [--allow-local-git BOOL] [--allow-private-git BOOL] [--require-dns-verification BOOL] [--restrict-project-domains BOOL] [--admin-domain-bypass BOOL]]"
	op := "show"
	if len(args) > 0 {
		op, args = args[0], args[1:]
	}
	switch op {
	case "show":
		if len(args) != 0 {
			return fmt.Errorf("%s", usage)
		}
		v, err := c.request("GET", path, nil)
		if err != nil {
			return err
		}
		return c.print(v)
	case "set":
		opts, err := parseAccessArgs(args, "allow-local-git allow-private-git require-dns-verification restrict-project-domains admin-domain-bypass require-totp")
		if err != nil {
			return err
		}
		if len(opts.positional) != 0 || len(opts.flags) == 0 {
			return fmt.Errorf("%s", usage)
		}
		gitSource := map[string]bool{}
		domains := map[string]bool{}
		if opts.has("allow-local-git") {
			v, err := parseBoolFlag("allow-local-git", opts.value("allow-local-git"))
			if err != nil {
				return err
			}
			gitSource["allow_local"] = v
		}
		if opts.has("allow-private-git") {
			v, err := parseBoolFlag("allow-private-git", opts.value("allow-private-git"))
			if err != nil {
				return err
			}
			gitSource["allow_private_network"] = v
		}
		if opts.has("require-dns-verification") {
			v, err := parseBoolFlag("require-dns-verification", opts.value("require-dns-verification"))
			if err != nil {
				return err
			}
			domains["require_dns_verification"] = v
		}
		if opts.has("restrict-project-domains") {
			v, err := parseBoolFlag("restrict-project-domains", opts.value("restrict-project-domains"))
			if err != nil {
				return err
			}
			domains["restrict_project_domains"] = v
		}
		if opts.has("admin-domain-bypass") {
			v, err := parseBoolFlag("admin-domain-bypass", opts.value("admin-domain-bypass"))
			if err != nil {
				return err
			}
			domains["admin_bypass"] = v
		}
		payload := map[string]any{}
		if opts.has("require-totp") {
			v, err := parseBoolFlag("require-totp", opts.value("require-totp"))
			if err != nil {
				return err
			}
			payload["security"] = map[string]bool{"require_totp": v}
		}
		if len(gitSource) > 0 {
			payload["git_source"] = gitSource
		}
		if len(domains) > 0 {
			payload["domains"] = domains
		}
		v, err := c.request("PUT", path, payload)
		if err != nil {
			return err
		}
		return c.print(v)
	default:
		return fmt.Errorf("unknown policies command %q; %s", op, usage)
	}
}
