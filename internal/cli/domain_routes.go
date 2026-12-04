package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
)

func (c *cli) runScopedRoutes(args []string) error {
	const usage = "use routes list|eligible PROJECT [--environment ID], add PROJECT CONTAINER HOST [PATH] --environment ID, or get|rm|update PROJECT ROUTE [JSON] --environment ID"
	var positional []string
	environment := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--environment" {
			if environment != "" || i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
				return errors.New(usage)
			}
			i++
			environment = args[i]
		} else {
			positional = append(positional, args[i])
		}
	}
	if len(positional) < 2 || environment == "" && positional[0] != "eligible" {
		return errors.New(usage)
	}
	project, err := c.resolve("projects", positional[1])
	if err != nil {
		return err
	}
	op, fields := positional[0], positional[2:]
	path := "projects/" + url.PathEscape(project)
	if environment != "" {
		path += "/environments/" + url.PathEscape(environment)
	}
	method := "GET"
	var body any
	switch op {
	case "eligible", "list":
		if len(fields) != 0 {
			return errors.New(usage)
		}
		if op == "eligible" {
			path += "/eligible-domains"
		} else {
			path += "/routes"
		}
	case "add":
		if len(fields) < 2 || len(fields) > 3 {
			return errors.New(usage)
		}
		container, err := c.resolve("containers", fields[0])
		if err != nil {
			return err
		}
		prefix := "/"
		if len(fields) == 3 {
			prefix = fields[2]
		}
		path, method = path+"/routes", "POST"
		body = map[string]string{"container_id": container, "host": fields[1], "path_prefix": prefix}
	case "get", "rm", "delete", "update":
		if op == "update" && len(fields) != 2 || op != "update" && len(fields) != 1 {
			return errors.New(usage)
		}
		path += "/routes/" + url.PathEscape(fields[0])
		if op == "update" {
			method = "PATCH"
			body, err = c.jsonObject(fields[1])
			if err != nil {
				return err
			}
		} else if op != "get" {
			method = "DELETE"
		}
	default:
		return errors.New(usage)
	}
	v, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	return c.print(v)
}

func (c *cli) jsonObject(s string) (map[string]any, error) {
	if s == "-" {
		b, err := io.ReadAll(c.in)
		if err != nil {
			return nil, err
		}
		s = string(b)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("expected JSON object")
	}
	return m, nil
}
