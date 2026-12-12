package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
)

func (c *cli) runEnvGroups(args []string) error {
	if len(args) < 2 {
		return errors.New("expected env-groups ACTION WORKSPACE [GROUP] (see startship help)")
	}
	action := args[0]
	counts := map[string]int{"list": 2, "create": 3, "delete": 3, "set": 5, "unset": 4, "import": 4, "link": 5, "unlink": 5, "get": 3, "rename": 4}
	if counts[action] != len(args) {
		return fmt.Errorf("invalid arguments for env-groups %s (see startship help)", action)
	}
	workspace, err := c.resolve("workspaces", args[1])
	if err != nil {
		return err
	}
	base := "workspaces/" + url.PathEscape(workspace) + "/env-groups"
	var group string
	if action != "list" && action != "create" {
		v, err := c.request(http.MethodGet, base, nil)
		if err != nil {
			return err
		}
		rows, _ := v.([]any)
		for _, row := range rows {
			m, _ := row.(map[string]any)
			if field(m, "id") == args[2] || strings.EqualFold(field(m, "name"), args[2]) {
				group = field(m, "id")
				break
			}
		}
		if group == "" {
			return fmt.Errorf("env group %q not found", args[2])
		}
		base += "/" + url.PathEscape(group)
	}
	method, message := http.MethodGet, ""
	var body any
	switch action {
	case "create", "rename":
		method = http.MethodPost
		if action == "rename" {
			method = http.MethodPatch
		}
		body = map[string]string{"name": args[len(args)-1]}
	case "set", "unset":
		base += "/variables/" + url.PathEscape(args[3])
		method, message = http.MethodDelete, "Variable removed"
		if action == "set" {
			method, message = http.MethodPut, "Variable saved"
			body = map[string]string{"value": args[4]}
		}
	case "import":
		var data []byte
		if args[3] == "-" {
			data, err = io.ReadAll(io.LimitReader(c.in, 2<<20))
		} else {
			data, err = os.ReadFile(args[3])
		}
		if err != nil {
			return err
		}
		base += "/import"
		method, message = http.MethodPost, "Variables imported"
		body = map[string]string{"content": string(data)}
	case "delete":
		method, message = http.MethodDelete, "Env group deleted"
	case "link", "unlink":
		path, err := c.environmentPath(args[3], args[4])
		if err != nil {
			return err
		}
		base = path + "/env-groups/" + url.PathEscape(group)
		method, message = http.MethodPut, "Env group attached"
		if action == "unlink" {
			method, message = http.MethodDelete, "Env group detached"
		}
	}
	result, err := c.request(method, base, body)
	if err != nil {
		return err
	}
	if c.raw {
		return c.print(result)
	}
	switch {
	case action == "list":
		rows, _ := result.([]any)
		if len(rows) == 0 {
			fmt.Fprintln(c.out, "No env groups.")
			return nil
		}
		w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME")
		for _, row := range rows {
			m, _ := row.(map[string]any)
			fmt.Fprintf(w, "%s\t%s\n", field(m, "id"), field(m, "name"))
		}
		return w.Flush()
	case message != "":
		fmt.Fprintln(c.out, message)
	default:
		m, _ := result.(map[string]any)
		fmt.Fprintf(c.out, "%s (%s)\n", field(m, "name"), field(m, "id"))
		if action == "get" {
			keys, _ := m["keys"].([]any)
			for _, key := range keys {
				fmt.Fprintf(c.out, "  %s: [masked]\n", key)
			}
			affected, _ := m["affected"].([]any)
			fmt.Fprintf(c.out, "%d linked environment(s)\n", len(affected))
			for _, row := range affected {
				use, _ := row.(map[string]any)
				fmt.Fprintf(c.out, "  %s / %s\n", field(use, "project"), field(use, "environment"))
			}
		}
	}
	return nil
}

func (c *cli) runEnvDiff(args []string) error {
	if (len(args) != 4 && len(args) != 5) || args[0] != "diff" || len(args) == 5 && args[4] != "--sync-missing" {
		return errors.New("expected env diff PROJECT SOURCE TARGET [--sync-missing]")
	}
	left, err := c.environmentPath(args[1], args[2])
	if err != nil {
		return err
	}
	right, err := c.environmentPath(args[1], args[3])
	if err != nil {
		return err
	}
	method, suffix := http.MethodGet, "/diff"
	if len(args) == 5 {
		method, suffix = http.MethodPost, "/diff/sync"
	}
	result, err := c.request(method, left+suffix+"?target="+url.QueryEscape(environmentPathID(right)), nil)
	if err != nil {
		return err
	}
	if c.raw {
		return c.print(result)
	}
	rows, _ := result.([]any)
	if len(rows) == 0 {
		fmt.Fprintln(c.out, "No differences.")
		return nil
	}
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "SCOPE\tKEY\t%s\t%s\n", args[2], args[3])
	side := func(raw any) string {
		v, ok := raw.(map[string]any)
		if !ok {
			return "[missing]"
		}
		if v["secret"] == true {
			return "[masked]"
		}
		return strconv.Quote(field(v, "value"))
	}
	for _, row := range rows {
		m, _ := row.(map[string]any)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", field(m, "scope"), field(m, "name"), side(m["left"]), side(m["right"]))
	}
	return w.Flush()
}
