package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

func (c *cli) runProtection(args []string) error {
	usage := errors.New("expected protection status PROJECT or protection set PROJECT JSON|- [--environment NAME|ID | --previews]")
	if len(args) < 2 || args[0] != "status" && args[0] != "set" {
		return usage
	}
	action, project := args[0], args[1]
	args = args[2:]
	method := http.MethodGet
	var body map[string]any
	if action == "set" {
		if len(args) == 0 {
			return usage
		}
		method = http.MethodPut
		decoder := json.NewDecoder(strings.NewReader(args[0]))
		if args[0] == "-" {
			decoder = json.NewDecoder(c.in)
		}
		if err := decoder.Decode(&body); err != nil || body == nil || len(body) == 0 {
			return errors.New("protection settings must be a nonempty JSON object")
		}
		args = args[1:]
	}
	var endpoint string
	var err error
	switch {
	case len(args) == 1 && args[0] == "--previews":
		var id string
		id, err = c.resolve("projects", project)
		endpoint = "projects/" + url.PathEscape(id) + "/previews"
	case len(args) == 0:
		endpoint, err = c.environmentPath(project, "")
	case len(args) == 2 && (args[0] == "--environment" || args[0] == "-e"):
		endpoint, err = c.environmentPath(project, args[1])
	default:
		return usage
	}
	if err != nil {
		return err
	}
	out, err := c.request(method, endpoint+"/protection", body)
	if err != nil {
		return err
	}
	return c.print(out)
}
