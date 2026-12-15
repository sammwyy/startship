package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
)

func (c *cli) environmentPath(project, name string) (string, error) {
	id, err := c.resolve("projects", project)
	if err != nil {
		return "", err
	}
	path := "projects/" + url.PathEscape(id) + "/environments"
	v, err := c.request(http.MethodGet, path, nil)
	if err != nil {
		return "", err
	}
	rows, ok := v.([]any)
	if !ok {
		return "", errors.New("expected environment list")
	}
	id, err = environmentID(rows, name)
	if err != nil {
		return "", err
	}
	return path + "/" + url.PathEscape(id), nil
}

func (c *cli) runEnvironmentWrite(args []string) error {
	if len(args) < 2 {
		return errors.New("expected environment ACTION PROJECT [ENVIRONMENT]")
	}
	action, project := args[0], args[1]
	method, path := "GET", ""
	args = args[2:]
	var err error
	if action == "create" {
		id, err := c.resolve("projects", project)
		if err != nil {
			return err
		}
		path = "projects/" + url.PathEscape(id) + "/environments"
	} else {
		if len(args) == 0 {
			return errors.New("expected environment name or ID")
		}
		path, err = c.environmentPath(project, args[0])
		if err != nil {
			return err
		}
		args = args[1:]
	}
	var body any
	switch action {
	case "create":
		method = "POST"
	case "update":
		method = "PATCH"
	case "archive":
		method = "DELETE"
	case "inputs":
		path += "/inputs"
		if len(args) != 0 {
			method = "PUT"
		}
	case "access":
		path += "/access"
		if len(args) != 0 {
			method = "PUT"
		}
	case "secrets":
		path += "/secrets"
	case "set-secret", "revoke-secret":
		if len(args) != 1 || args[0] == "" {
			return errors.New("expected secret name")
		}
		path += "/secrets/" + url.PathEscape(args[0])
		args = nil
		method = "DELETE"
		if action == "set-secret" {
			method = "PUT"
			data, err := io.ReadAll(io.LimitReader(c.in, 1<<20))
			if err != nil {
				return err
			}
			body = map[string]string{"value": string(data)}
		}
	case "bindings", "bind", "unbind":
		path += "/service-bindings"
		if action == "bind" {
			method = "POST"
		}
		if action == "unbind" {
			if len(args) != 1 {
				return errors.New("expected binding ID")
			}
			path += "/" + url.PathEscape(args[0])
			args, method = nil, "DELETE"
		}
	default:
		return fmt.Errorf("unknown environment action %q", action)
	}
	if body == nil && (method == "POST" || method == "PATCH" || method == "PUT") {
		if len(args) != 1 {
			return errors.New("expected a JSON object, or - to read it from standard input")
		}
		body, err = c.environmentJSON(args[0])
		if err != nil {
			return err
		}
	} else if len(args) != 0 {
		return errors.New("unexpected environment arguments")
	}
	v, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	return c.print(v)
}

func (c *cli) environmentJSON(input string) (map[string]any, error) {
	if input == "-" {
		data, err := io.ReadAll(io.LimitReader(c.in, 1<<20))
		if err != nil {
			return nil, err
		}
		input = string(data)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(input), &body); err != nil {
		return nil, err
	}
	if body == nil {
		return nil, errors.New("expected JSON object")
	}
	return body, nil
}

func (c *cli) runEnvironmentReads(cmd string, args []string) error {
	if len(args) == 0 || args[0] == "" || cmd == "environments" && len(args) != 1 {
		return fmt.Errorf("expected %s PROJECT", cmd)
	}
	var name, cursor string
	for i := 1; i < len(args); i += 2 {
		if i+1 >= len(args) || args[i+1] == "" {
			return fmt.Errorf("%s requires a value", args[i])
		}
		switch args[i] {
		case "--environment":
			name = args[i+1]
		case "--cursor":
			cursor = args[i+1]
		default:
			return fmt.Errorf("unknown deployment option %q", args[i])
		}
	}
	project, err := c.resolve("projects", args[0])
	if err != nil {
		return err
	}
	path := "projects/" + url.PathEscape(project) + "/environments"
	v, err := c.request(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	envs, ok := v.([]any)
	if !ok {
		return errors.New("expected environment list")
	}
	if cmd == "environments" {
		if c.raw {
			return c.print(v)
		}
		return c.printEnvironmentRows(envs, false)
	}
	id, err := environmentID(envs, name)
	if err != nil {
		return err
	}
	path += "/" + url.PathEscape(id) + "/deployments"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	v, err = c.request(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if c.raw {
		return c.print(v)
	}
	page, _ := v.(map[string]any)
	rows, ok := page["deployments"].([]any)
	if !ok {
		return errors.New("expected deployment history")
	}
	if err := c.printEnvironmentRows(rows, true); err != nil {
		return err
	}
	if next := field(page, "next_cursor"); next != "" {
		_, err = fmt.Fprintf(c.out, "Next cursor: %s\n", next)
	}
	return err
}

func (c *cli) runDeploymentSlowdown(id string) error {
	v, err := c.request(http.MethodGet, "releases/"+url.PathEscape(id)+"/slowdown", nil)
	if err != nil {
		return err
	}
	if c.raw {
		return c.print(v)
	}
	data, _ := v.(map[string]any)
	switch field(data, "status") {
	case "missing_timings":
		_, err = fmt.Fprintln(c.out, "Complete stage timings weren't recorded for this deploy.")
	case "insufficient_baseline":
		_, err = fmt.Fprintln(c.out, "Not enough comparable successful runs (need 3).")
	case "not_slower":
		_, err = fmt.Fprintln(c.out, "Timed stages were not slower overall.")
	case "no_slow_stage":
		_, err = fmt.Fprintln(c.out, "No single timed stage explains the slowdown.")
	case "slower":
		stage, _ := data["slowest"].(map[string]any)
		_, err = fmt.Fprintf(c.out, "%s: +%v ms vs. usual (%v ms vs. %v ms median; %v successful runs)\n",
			field(stage, "stage"), stage["extra_ms"], stage["actual_ms"], stage["median_ms"], data["sample_size"])
		if line, ok := stage["log_line"].(float64); err == nil && ok {
			_, err = fmt.Fprintf(c.out, "Stage logs: line %.0f in startship logs --deployment %s\n", line+1, id)
		}
	default:
		return errors.New("unexpected deployment timing comparison")
	}
	return err
}

func environmentID(rows []any, name string) (string, error) {
	var match string
	ambiguous := false
	for _, row := range rows {
		m, _ := row.(map[string]any)
		id := field(m, "id")
		if id == "" {
			continue
		}
		if id == name {
			return id, nil
		}
		if name == "" && m["production"] == true && field(m, "state") != "archived" ||
			name != "" && field(m, "name") == name && field(m, "state") != "archived" {
			ambiguous = match != ""
			match = id
		}
	}
	if name == "" {
		name = "Production"
	}
	if ambiguous {
		return "", fmt.Errorf("ambiguous environment %q; use an ID", name)
	}
	if match == "" {
		return "", fmt.Errorf("environment %q not found", name)
	}
	return match, nil
}

func (c *cli) printEnvironmentRows(rows []any, deployments bool) error {
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	if deployments {
		fmt.Fprintln(w, "ID\tSTATE\tACTIVE\tGENERATION\tARTIFACT\tERROR")
	} else {
		fmt.Fprintln(w, "ID\tNAME\tKIND\tSTATE")
	}
	for _, row := range rows {
		m, _ := row.(map[string]any)
		if deployments {
			fmt.Fprintf(w, "%s\t%s\t%v\t%v\t%s\t%s\n", field(m, "id"), field(m, "state"), m["active"], m["generation"], field(m, "artifact_id"), field(m, "error_code"))
		} else {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", field(m, "id"), field(m, "name"), field(m, "kind"), field(m, "state"))
		}
	}
	return w.Flush()
}
