package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"text/tabwriter"
)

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
