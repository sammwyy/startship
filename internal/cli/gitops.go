package cli

import (
	"errors"
	"flag"
	"net/http"
	"net/url"
)

func (c *cli) runGitOps(args []string) error {
	usage := errors.New("use gitops status|set|enable|disable|sync --workspace WORKSPACE")
	if len(args) == 0 {
		return usage
	}
	action := args[0]
	flags := flag.NewFlagSet("gitops "+action, flag.ContinueOnError)
	flags.SetOutput(c.out)
	workspace := flags.String("workspace", "", "workspace name or ID")
	var body any
	method := http.MethodGet
	var repo, integration, branch, path, mode *string
	var repository *int64
	var interval *int
	var enabled *bool
	switch action {
	case "status":
	case "set":
		method = http.MethodPut
		repo = flags.String("repo", "", "Git URL without embedded credentials")
		integration = flags.String("integration", "", "workspace GitHub integration ID")
		repository = flags.Int64("repository", 0, "GitHub repository ID")
		branch = flags.String("branch", "main", "branch name")
		path = flags.String("path", "startship.yaml", "repository-relative manifest path")
		mode = flags.String("mode", "detect", "detect or apply")
		interval = flags.Int("interval", 300, "reconciliation interval in seconds")
		enabled = flags.Bool("enabled", false, "enable reconciliation")
	case "enable", "disable":
		method, body = http.MethodPatch, map[string]bool{"enabled": action == "enable"}
	case "sync":
		method, body = http.MethodPost, struct{}{}
	default:
		return usage
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil || flags.NArg() != 0 || *workspace == "" {
		return usage
	}
	if action == "set" {
		if *repo != "" && (*integration != "" || *repository != 0) || *repo == "" && (*integration == "" || *repository <= 0) {
			return errors.New("provide --repo URL or both --integration ID and --repository ID")
		}
		body = map[string]any{"repository_url": *repo, "integration_id": *integration, "repository_id": *repository,
			"branch": *branch, "path": *path, "mode": *mode, "interval_seconds": *interval, "enabled": *enabled}
	}
	id, err := c.resolve("workspaces", *workspace)
	if err != nil {
		return err
	}
	endpoint := "workspaces/" + url.PathEscape(id) + "/gitops"
	if action == "sync" {
		endpoint += "/sync"
	}
	result, err := c.request(method, endpoint, body)
	if err != nil {
		return err
	}
	return c.print(result)
}
