package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const githubAppUsage = "use github app [set --app-id ID --slug SLUG --client-id ID --private-key-file FILE --webhook-secret-file FILE [--client-secret-file FILE] | test]"

// runGitHub manages the instance-wide GitHub App registration (Platform Admins only).
func (c *cli) runGitHub(args []string) error {
	if len(args) == 0 || args[0] != "app" {
		return errors.New(githubAppUsage)
	}
	switch {
	case len(args) == 1:
		return c.printRequest("GET", "system/github-app", nil)
	case len(args) == 2 && args[1] == "test":
		return c.printRequest("POST", "system/github-app/test", nil)
	case args[1] == "set":
		a, err := parseAccessArgs(args[2:], "app-id slug client-id private-key-file webhook-secret-file client-secret-file")
		if err != nil {
			return err
		}
		id, err := strconv.ParseInt(a.value("app-id"), 10, 64)
		if err != nil || len(a.positional) != 0 || a.value("slug") == "" || a.value("client-id") == "" {
			return errors.New(githubAppUsage)
		}
		body := map[string]any{"app_id": id, "slug": a.value("slug"), "client_id": a.value("client-id")}
		for flag, key := range map[string]string{"private-key-file": "private_key", "webhook-secret-file": "webhook_secret", "client-secret-file": "client_secret"} {
			if name := a.value(flag); name != "" {
				b, err := os.ReadFile(name)
				if err != nil {
					return err
				}
				body[key] = strings.TrimSpace(string(b))
			}
		}
		return c.printRequest("PUT", "system/github-app", body)
	}
	return errors.New(githubAppUsage)
}

const integrationsUsage = "use integrations list WORKSPACE | integrations github connect|list WORKSPACE | integrations github refresh|disconnect WORKSPACE INTEGRATION"

func (c *cli) runIntegrations(args []string) error {
	if len(args) == 2 && args[0] == "list" {
		args = []string{"github", "list", args[1]}
	}
	if len(args) < 3 || args[0] != "github" {
		return errors.New(integrationsUsage)
	}
	op := args[1]
	rest, flags := boolFlags(args[2:], "yes", "no-wait")
	a, err := parseAccessArgs(rest, "timeout")
	if err != nil {
		return err
	}
	if len(a.positional) == 0 {
		return errors.New(integrationsUsage)
	}
	ws, err := c.resolve("workspaces", a.positional[0])
	if err != nil {
		return err
	}
	base := "workspaces/" + url.PathEscape(ws) + "/integrations"
	switch {
	case op == "list" && len(a.positional) == 1:
		return c.printRequest("GET", base, nil)
	case op == "connect" && len(a.positional) == 1:
		return c.connectGitHub(base, a, flags["no-wait"])
	case (op == "refresh" || op == "disconnect") && len(a.positional) == 2:
		target := base + "/" + url.PathEscape(a.positional[1])
		if op == "refresh" {
			return c.printRequest("POST", target+"/refresh", nil)
		}
		if !flags["yes"] {
			answer, err := c.prompt("Disconnect this GitHub integration? Projects using it stop deploying until another integration is selected. [y/N]", false)
			if err != nil {
				return err
			}
			if s := strings.ToLower(strings.TrimSpace(answer)); s != "y" && s != "yes" {
				return errors.New("disconnect cancelled")
			}
		}
		return c.printRequest("DELETE", target, nil)
	}
	return errors.New(integrationsUsage)
}

func boolFlags(args []string, names ...string) ([]string, map[string]bool) {
	set := map[string]bool{}
	var rest []string
	for _, arg := range args {
		name := strings.TrimPrefix(arg, "--")
		if strings.HasPrefix(arg, "--") && slices.Contains(names, name) {
			set[name] = true
			continue
		}
		rest = append(rest, arg)
	}
	return rest, set
}

func (c *cli) connectGitHub(base string, a accessArgs, noWait bool) error {
	v, err := c.request("POST", base+"/github/connect", map[string]any{})
	if err != nil {
		return err
	}
	attempt, _ := v.(map[string]any)
	link, id := field(attempt, "url"), field(attempt, "id")
	if link == "" || id == "" {
		return errors.New("the server did not return a GitHub installation link")
	}
	if c.raw && noWait {
		return c.print(v)
	}
	fmt.Fprintln(c.out, "Open this link to install or select the GitHub App, then return here:")
	fmt.Fprintln(c.out, link)
	if noWait {
		return nil
	}
	limit := 10 * time.Minute
	if t := a.value("timeout"); t != "" {
		if limit, err = time.ParseDuration(t); err != nil {
			return fmt.Errorf("invalid --timeout: %w", err)
		}
	}
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(c.pollInterval()) {
		v, err = c.request("GET", base+"/github/connect/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		state, _ := v.(map[string]any)
		switch field(state, "phase") {
		case "pending":
			continue
		case "connected":
			return c.print(v)
		default:
			if msg := field(state, "error"); msg != "" {
				return errors.New(msg)
			}
			return fmt.Errorf("GitHub connection %s", field(state, "phase"))
		}
	}
	return errors.New("timed out waiting for the GitHub installation")
}

func (c *cli) pollInterval() time.Duration {
	if c.poll > 0 {
		return c.poll
	}
	return 2 * time.Second
}

const projectSourceUsage = "use projects source PROJECT | projects source external-config PROJECT | projects source repos PROJECT --integration ID | projects source PROJECT --github INTEGRATION --repo OWNER/NAME|ID [--branch BRANCH]"

// projectSourceCommand reports whether `projects source` args use the GitHub-aware forms.
func projectSourceCommand(args []string) bool {
	return len(args) == 1 || len(args) > 1 && (args[0] == "repos" || args[0] == "external-config" || slices.Contains(args, "--github"))
}

func (c *cli) runProjectSource(args []string) (bool, error) {
	repos := args[0] == "repos"
	external := args[0] == "external-config"
	if repos || external {
		args = args[1:]
	}
	a, err := parseAccessArgs(args, "integration github repo branch")
	if err != nil {
		return true, err
	}
	if len(a.positional) != 1 {
		return true, errors.New(projectSourceUsage)
	}
	project, err := c.resolve("projects", a.positional[0])
	if err != nil {
		return true, err
	}
	base := "projects/" + url.PathEscape(project) + "/source"
	switch {
	case external:
		preview, err := c.request("GET", base+"/external-config", nil)
		if err != nil {
			return true, err
		}
		out := json.NewEncoder(c.out)
		out.SetIndent("", "  ")
		return true, out.Encode(preview)
	case repos:
		if a.value("integration") == "" {
			return true, errors.New(projectSourceUsage)
		}
		return true, c.firewallTable(base+"/repositories?integration_id="+url.QueryEscape(a.value("integration")), "repositories", "id", "full_name", "default_branch", "private", "available")
	case a.value("github") == "":
		return true, c.printRequest("GET", base, nil)
	}
	repo := a.value("repo")
	id, err := strconv.ParseInt(repo, 10, 64)
	if err != nil {
		v, err := c.request("GET", base+"/repositories?integration_id="+url.QueryEscape(a.value("github")), nil)
		if err != nil {
			return true, err
		}
		list, _ := v.(map[string]any)
		rows, _ := list["repositories"].([]any)
		for _, row := range rows {
			m, _ := row.(map[string]any)
			if strings.EqualFold(field(m, "full_name"), repo) {
				n, _ := m["id"].(float64)
				id = int64(n)
			}
		}
		if id == 0 {
			return true, fmt.Errorf("repository %q is not available through that integration", repo)
		}
	}
	return true, c.printRequest("PUT", base, map[string]any{"integration_id": a.value("github"), "repository_id": id, "branch": a.value("branch")})
}
