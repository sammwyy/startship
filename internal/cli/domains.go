package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

func (c *cli) runDomains(args []string) error {
	if len(args) > 0 && args[0] == "grants" {
		return c.runDomainGrants(args[1:])
	}
	var positional []string
	subdomains, hasSubdomains := false, false
	detach := false
	for _, arg := range args {
		switch arg {
		case "--subdomains", "--subdomains=true", "--subdomains=false":
			if hasSubdomains {
				return errors.New("--subdomains may only be supplied once")
			}
			hasSubdomains, subdomains = true, arg != "--subdomains=false"
		case "--detach":
			if detach {
				return errors.New("--detach may only be supplied once")
			}
			detach = true
		default:
			if strings.HasPrefix(arg, "--") {
				return fmt.Errorf("unknown domain option %s", arg)
			}
			positional = append(positional, arg)
		}
	}
	if len(positional) < 2 {
		return errors.New("use domains list WORKSPACE, add WORKSPACE DOMAIN [--subdomains], or rm WORKSPACE DOMAIN")
	}
	op := positional[0]
	expected := 3
	switch op {
	case "list":
		expected = 2
	case "policy":
		expected = 5
	case "add", "verify", "rm", "delete", "remove":
	default:
		return fmt.Errorf("unknown domains action %q; supported: list, add, verify, policy, grants, rm", op)
	}
	if len(positional) != expected {
		return errors.New("invalid domains arguments; run startship help")
	}
	if hasSubdomains && op != "add" {
		return errors.New("--subdomains is only valid with domains add")
	}
	if detach && (op == "list" || op == "verify") {
		return errors.New("--detach requires a mutation")
	}
	workspaceID, err := c.resolve("workspaces", positional[1])
	if err != nil {
		return err
	}
	path := "workspaces/" + url.PathEscape(workspaceID) + "/domains"
	method := "GET"
	var body any
	if op == "add" {
		method, body = "POST", map[string]any{"name": positional[2], "subdomains": subdomains}
	} else if op != "list" {
		path, err = c.domainPath(path, positional[2])
		if err != nil {
			return err
		}
		switch op {
		case "verify":
			path += "/verify"
			method = "POST"
		case "policy":
			coverage, policy := positional[3], positional[4]
			if coverage != "apex" && coverage != "descendants" || policy != "all" && policy != "selected" && policy != "restricted" && policy != "off" {
				return errors.New("use domains policy WORKSPACE DOMAIN apex|descendants all|selected|restricted|off")
			}
			if policy == "off" {
				policy = ""
			}
			method, body = "PATCH", map[string]any{"policies": map[string]string{coverage: policy}}
		default:
			method = "DELETE"
		}
	}
	if detach {
		path += "?detach=true"
	}
	v, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	if op != "list" || c.raw {
		return c.print(v)
	}
	rows, err := domainList(v)
	if err != nil {
		return err
	}
	m := v.(map[string]any)
	fmt.Fprintf(c.out, "Can manage: %v\n", m["can_manage"])
	return c.printAccess(rows, "id", "name", "verified", "apex", "subdomains", "policies", "routes")
}

func (c *cli) domainPath(path, target string) (string, error) {
	v, err := c.request("GET", path, nil)
	if err != nil {
		return "", err
	}
	rows, err := domainList(v)
	if err != nil {
		return "", err
	}
	name, _ := idna.Lookup.ToASCII(strings.TrimPrefix(strings.TrimSpace(target), "*."))
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	for _, row := range rows {
		domain, _ := row.(map[string]any)
		if id := field(domain, "id"); id == target || field(domain, "name") == name {
			return path + "/" + url.PathEscape(id), nil
		}
	}
	return "", fmt.Errorf("workspace domain %q not found", target)
}

func (c *cli) runDomainGrants(args []string) error {
	const usage = "use domains grants list WORKSPACE DOMAIN, add WORKSPACE DOMAIN COVERAGE PROJECT KIND [PATTERN] [--environment ID], or remove WORKSPACE DOMAIN GRANT [--detach]"
	var positional []string
	environment := ""
	detach := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--environment":
			if environment != "" || i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
				return errors.New(usage)
			}
			i++
			environment = args[i]
		case "--detach":
			if detach {
				return errors.New(usage)
			}
			detach = true
		default:
			if strings.HasPrefix(args[i], "--") {
				return errors.New(usage)
			}
			positional = append(positional, args[i])
		}
	}
	if len(positional) < 3 {
		return errors.New(usage)
	}
	op := positional[0]
	switch op {
	case "list":
		if len(positional) != 3 || environment != "" || detach {
			return errors.New(usage)
		}
	case "add":
		if len(positional) != 6 && len(positional) != 7 || detach {
			return errors.New(usage)
		}
		switch positional[5] {
		case "zone":
			if len(positional) != 6 {
				return errors.New(usage)
			}
		case "host", "wildcard", "namespace":
			if len(positional) != 7 {
				return errors.New(usage)
			}
		default:
			return errors.New(usage)
		}
	case "remove", "rm":
		if len(positional) != 4 || environment != "" {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}
	workspace, err := c.resolve("workspaces", positional[1])
	if err != nil {
		return err
	}
	base, err := c.domainPath("workspaces/"+url.PathEscape(workspace)+"/domains", positional[2])
	if err != nil {
		return err
	}
	path, method := base+"/grants", "GET"
	var body any
	if op == "add" {
		where, err := c.resolve("projects", positional[4])
		if err != nil {
			return err
		}
		grant := map[string]string{"coverage": positional[3], "project_id": where, "pattern_kind": positional[5], "pattern": ""}
		if len(positional) == 7 {
			grant["pattern"] = positional[6]
		}
		if environment != "" {
			grant["environment_id"] = environment
		}
		method, body = "POST", grant
	} else if op != "list" {
		path, method = path+"/"+url.PathEscape(positional[3]), "DELETE"
		if detach {
			path += "?detach=true"
		}
	}
	v, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	if op == "list" {
		return c.printAccess(v, "id", "coverage", "project_id", "environment_id", "pattern_kind", "pattern")
	}
	return c.print(v)
}

func domainList(v any) ([]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("expected workspace domains response")
	}
	rows, ok := m["domains"].([]any)
	if !ok {
		return nil, errors.New("expected workspace domains list")
	}
	return rows, nil
}
