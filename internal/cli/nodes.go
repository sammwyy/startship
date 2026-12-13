package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/sammwyy/startship/internal/agent"
)

func (c *cli) runNodes(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	method, path := http.MethodGet, "system/nodes"
	var body any
	switch args[0] {
	case "list":
		if len(args) == 2 {
			path += "?after=" + url.QueryEscape(args[1])
		} else if len(args) != 1 {
			return errors.New("expected nodes list [CURSOR]")
		}
	case "show":
		if len(args) != 2 {
			return errors.New("expected nodes show NODE")
		}
		path += "/" + url.PathEscape(args[1])
	case "listener":
		switch {
		case len(args) == 1 || (len(args) == 2 && args[1] == "show"):
			path += "/listener"
		case len(args) == 5 && (args[1] == "tailscale" || args[1] == "public") && args[4] == "--yes":
			method, path, body = http.MethodPut, path+"/listener", map[string]any{
				"enabled": true, "tailscale_only": args[1] == "tailscale", "addr": args[2], "url": args[3],
			}
		case len(args) == 3 && args[1] == "disable" && args[2] == "--yes":
			method, path, body = http.MethodPut, path+"/listener", map[string]any{"enabled": false}
		default:
			return errors.New("expected nodes listener show|disable --yes|tailscale BIND HTTPS_URL --yes|public BIND HTTPS_URL --yes")
		}
	case "enroll", "add":
		if len(args) < 2 {
			return errors.New("expected nodes add|enroll NAME [WORKSPACE ...]")
		}
		workspaces := make([]string, 0, len(args)-2)
		for _, name := range args[2:] {
			id, err := c.resolve("workspaces", name)
			if err != nil {
				return err
			}
			workspaces = append(workspaces, id)
		}
		operation := "/enrollments"
		if args[0] == "add" {
			operation = "/invitations"
		}
		result, err := c.request(http.MethodPost, path+operation, map[string]any{"name": args[1], "workspaces": workspaces})
		if err != nil {
			return err
		}
		if args[0] == "add" {
			return c.print(result)
		}
		return json.NewEncoder(c.out).Encode(result)
	case "update":
		if len(args) != 3 {
			return errors.New("expected nodes update NODE JSON")
		}
		value, err := c.jsonObject(args[2])
		if err != nil {
			return err
		}
		method, path, body = http.MethodPatch, path+"/"+url.PathEscape(args[1]), value
	case "upgrade":
		if len(args) != 4 || args[3] != "--yes" {
			return errors.New("expected nodes upgrade NODE SIGNED_MANIFEST_FILE --yes")
		}
		file, err := os.Open(args[2])
		if err != nil {
			return err
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, 32<<10))
		if err != nil {
			return err
		}
		var envelope agent.UpgradeEnvelope
		if len(raw) == 32<<10 || json.Unmarshal(raw, &envelope) != nil {
			return errors.New("invalid signed upgrade manifest file")
		}
		method, path, body = http.MethodPost, path+"/"+url.PathEscape(args[1])+"/upgrade", envelope
	case "drain", "revoke", "delete":
		if len(args) != 3 || args[2] != "--yes" {
			return errors.New("expected nodes drain|revoke|delete NODE --yes")
		}
		path += "/" + url.PathEscape(args[1])
		if args[0] == "delete" {
			method = http.MethodDelete
		} else {
			method, path = http.MethodPost, path+"/"+args[0]
		}
	default:
		return errors.New("expected nodes list|show|add|enroll|listener|update|drain|revoke|delete|upgrade")
	}
	result, err := c.request(method, path, body)
	if err != nil || result == nil {
		return err
	}
	return c.print(result)
}

func (c *cli) runPlacement(args []string) error {
	if len(args) == 0 {
		return errors.New("expected placement options|environment|service")
	}
	var path string
	switch args[0] {
	case "options":
		if len(args) != 2 {
			return errors.New("expected placement options WORKSPACE")
		}
		id, err := c.resolve("workspaces", args[1])
		if err != nil {
			return err
		}
		path = "workspaces/" + url.PathEscape(id) + "/placement-options"
		args = nil
	case "environment":
		if len(args) < 3 {
			return errors.New("expected placement environment PROJECT ENVIRONMENT [NODE REVISION]")
		}
		base, err := c.environmentPath(args[1], args[2])
		if err != nil {
			return err
		}
		path, args = base+"/placement", args[3:]
	case "service":
		if len(args) < 2 {
			return errors.New("expected placement service SERVICE_ID [NODE REVISION]")
		}
		path, args = "services/"+url.PathEscape(args[1])+"/placement", args[2:]
	default:
		return errors.New("expected placement options|environment|service")
	}
	method := http.MethodGet
	var input any
	if len(args) == 2 {
		revision, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || revision < 0 {
			return errors.New("expected a non-negative placement revision")
		}
		node := args[0]
		if node == "default" {
			node = ""
		}
		method, input = http.MethodPut, map[string]any{"preferred_node_id": node, "revision": revision}
	} else if len(args) != 0 {
		return errors.New("provide both a node ID and a placement revision")
	}
	result, err := c.request(method, path, input)
	if err != nil {
		return err
	}
	return c.print(result)
}
