package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/sammwyy/startship/internal/router"
)

func (c *cli) runRouting(args []string) error {
	if len(args) < 2 {
		return errors.New("expected routing list|add-redirect|add-rewrite|add-header|remove|test PROJECT [options]")
	}
	action, project := args[0], args[1]
	flags := flag.NewFlagSet("routing "+action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var env, path, method string
	var index int
	var rule router.RoutingRule
	flags.StringVar(&env, "environment", "", "environment name or ID (defaults to Production)")
	flags.StringVar(&env, "e", "", "environment name or ID")
	switch action {
	case "list":
	case "test":
		flags.StringVar(&path, "path", "", "request path")
		flags.StringVar(&method, "method", "GET", "request method")
	case "remove":
		flags.IntVar(&index, "index", 0, "one-based index in routing list")
	case "add-redirect", "add-rewrite", "add-header":
		rule.Kind = strings.TrimPrefix(action, "add-")
		flags.StringVar(&rule.Path, "path", "", "match path")
		flags.StringVar(&rule.Match, "match", "", "exact, prefix, or wildcard (inferred from *)")
		if rule.Kind == "header" {
			flags.StringVar(&rule.Name, "name", "", "header name")
			flags.StringVar(&rule.Action, "action", "set", "set, append, or remove")
			flags.StringVar(&rule.Value, "value", "", "header value")
		} else {
			flags.StringVar(&rule.Target, "target", "", "destination")
		}
		if rule.Kind == "redirect" {
			flags.IntVar(&rule.Status, "status", 302, "301, 302, 307, or 308")
			flags.BoolVar(&rule.PreserveQuery, "preserve-query", false, "preserve the request query")
		}
	default:
		return fmt.Errorf("unknown routing action %q", action)
	}
	if err := flags.Parse(args[2:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected routing arguments")
	}
	if rule.Kind != "" {
		if rule.Match == "" {
			rule.Match = "exact"
			if strings.Contains(rule.Path, "*") {
				rule.Match = "wildcard"
			}
		}
		if _, err := router.CompileRoutingRules([]router.RoutingRule{rule}); err != nil {
			return err
		}
	}
	if action == "test" && path == "" {
		return errors.New("routing test requires --path")
	}
	if action == "remove" && index <= 0 {
		return errors.New("routing remove requires a positive --index")
	}
	endpoint, err := c.environmentPath(project, env)
	if err != nil {
		return err
	}
	endpoint += "/routing-rules"
	if action == "test" {
		result, err := c.request(http.MethodPost, endpoint+"/test", map[string]string{"path": path, "method": method})
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(result)
		}
		var tested router.RoutingResult
		if err := decodeRoutingResult(result, &tested); err != nil {
			return err
		}
		if tested.Redirect != nil {
			fmt.Fprintf(c.out, "Redirect: %d %s\n", tested.Redirect.Status, tested.Redirect.Location)
			return nil
		}
		fmt.Fprintf(c.out, "Upstream path: %s\n", tested.UpstreamPath)
		if tested.Rewrite != nil {
			fmt.Fprintf(c.out, "Rewrite matched rule %d\n", tested.Rewrite.Index+1)
		}
		for _, header := range tested.Headers {
			fmt.Fprintf(c.out, "%s %s %q\n", header.Action, header.Name, header.Value)
		}
		return nil
	}
	result, err := c.request(http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	var view struct {
		Version string               `json:"version"`
		Rules   []router.RoutingRule `json:"rules"`
	}
	if err := decodeRoutingResult(result, &view); err != nil {
		return err
	}
	if action != "list" {
		if action == "remove" {
			if index > len(view.Rules) {
				return fmt.Errorf("routing rule %d does not exist", index)
			}
			view.Rules = slices.Delete(view.Rules, index-1, index)
		} else {
			view.Rules = append(view.Rules, rule)
		}
		result, err = c.request(http.MethodPut, endpoint, view)
		if err != nil {
			return err
		}
	}
	if c.raw {
		return c.print(result)
	}
	if len(view.Rules) == 0 {
		fmt.Fprintln(c.out, "No routing rules configured.")
		return nil
	}
	out := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(out, "INDEX\tKIND\tMATCH\tPATH\tACTION")
	for i, rule := range view.Rules {
		action := rule.Target
		switch rule.Kind {
		case "redirect":
			action = fmt.Sprintf("%d %s", rule.Status, rule.Target)
			if rule.PreserveQuery {
				action += " (preserve query)"
			}
		case "header":
			action = rule.Action + " " + rule.Name
			if rule.Action != "remove" {
				action += fmt.Sprintf(": %q", rule.Value)
			}
		}
		fmt.Fprintf(out, "%d\t%s\t%s\t%s\t%s\n", i+1, rule.Kind, rule.Match, rule.Path, action)
	}
	return out.Flush()
}

func decodeRoutingResult(result any, dest any) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dest)
}
