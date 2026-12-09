package cli

import (
	"errors"
	"net/url"
)

func (c *cli) runProjectIcon(args []string) error {
	usage := errors.New("expected projects icon PROJECT [default|symbol TEXT|favicon [CONTAINER_ID]|refresh]")
	if len(args) < 1 || len(args) > 3 {
		return usage
	}
	method, suffix := "GET", ""
	var body any
	if len(args) > 1 {
		method, suffix = "PUT", "/icon"
		settings := map[string]string{"type": args[1]}
		body = settings
		switch args[1] {
		case "default", "refresh":
			if len(args) != 2 {
				return usage
			}
			if args[1] == "refresh" {
				method, body = "POST", nil
			}
		case "symbol":
			if len(args) != 3 {
				return usage
			}
			settings["symbol"] = args[2]
		case "favicon":
			if len(args) == 3 {
				settings["source"] = args[2]
			}
		default:
			return usage
		}
	}
	id, err := c.resolve("projects", args[0])
	if err != nil {
		return err
	}
	result, err := c.request(method, "projects/"+url.PathEscape(id)+suffix, body)
	if err != nil {
		return err
	}
	project, _ := result.(map[string]any)
	if icon := project["project_icon"]; icon != nil {
		return c.print(icon)
	}
	return c.print(map[string]any{"type": "default"})
}
