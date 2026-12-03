package cli

import (
	"errors"
	"fmt"
)

func (c *cli) runGitHub(args []string) error {
	if len(args) == 0 {
		return errors.New("use github connect|list|install|repos|disconnect")
	}
	const endpoint = "me/github"
	switch args[0] {
	case "connect":
		a, err := parseAccessArgs(args[1:], "org")
		if err != nil {
			return err
		}
		if len(a.positional) != 0 {
			return errors.New("use github connect [--org ORG]")
		}
		return c.githubLink("POST", endpoint+"/connect", "url", map[string]string{"organization": a.value("org")})
	case "list", "install", "repos", "disconnect":
		if len(args) != 1 {
			break
		}
		switch args[0] {
		case "list":
			return c.printRequest("GET", endpoint, nil)
		case "install":
			return c.githubLink("GET", endpoint, "install_url", nil)
		case "repos":
			return c.firewallTable(endpoint+"/repos", "", "account", "full_name", "private", "default_branch", "installation_id", "id")
		case "disconnect":
			return c.printRequest("DELETE", endpoint, nil)
		}
	}
	return errors.New("use github connect|list|install|repos|disconnect")
}

func (c *cli) githubLink(method, path, key string, body any) error {
	result, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	info, _ := result.(map[string]any)
	link, _ := info[key].(string)
	if link == "" {
		return errors.New("no GitHub App link is available; run startship github connect")
	}
	if c.raw {
		return c.print(result)
	}
	_, err = fmt.Fprintln(c.out, link)
	return err
}
