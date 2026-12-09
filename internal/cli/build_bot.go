package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

func (c *cli) runBuildBot(args []string) error {
	usage := errors.New("usage: build-bot list|create|update|show|delete|trigger|runs|logs|artifacts|download WORKSPACE ...")
	if len(args) < 2 {
		return usage
	}
	command := args[0]
	required, known := map[string]int{"list": 2, "create": 3, "update": 4, "show": 3, "delete": 3,
		"trigger": 3, "runs": 3, "logs": 4, "artifacts": 3, "download": 6}[command]
	if !known || len(args) < required || command != "trigger" && len(args) != required {
		return usage
	}
	workspace, err := c.resolve("workspaces", args[1])
	if err != nil {
		return err
	}
	path := "workspaces/" + url.PathEscape(workspace) + "/build-bots"
	if command != "list" && command != "create" {
		path += "/" + url.PathEscape(args[2])
	}
	switch command {
	case "list", "show":
		return c.printRequest("GET", path, nil)
	case "create", "update":
		f, err := os.Open(args[len(args)-1])
		if err != nil {
			return err
		}
		defer f.Close()
		var config map[string]any
		if err := json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&config); err != nil {
			return fmt.Errorf("read Build Bot project configuration: %w", err)
		}
		method := "POST"
		if command == "update" {
			method = "PUT"
		}
		return c.printRequest(method, path, config)
	case "delete":
		return c.printRequest("DELETE", path, nil)
	case "trigger":
		input := map[string]string{}
		for i := 3; i < len(args); i += 2 {
			key := strings.TrimPrefix(args[i], "--")
			if i+1 == len(args) || args[i] == key || key != "branch" && key != "tag" && key != "version" {
				return usage
			}
			input[key] = args[i+1]
		}
		return c.printRequest("POST", path+"/runs", input)
	case "runs", "artifacts":
		return c.printRequest("GET", path+"/"+command, nil)
	case "logs":
		item, err := c.request("GET", path+"/runs/"+url.PathEscape(args[3]), nil)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(item)
		}
		run, ok := item.(map[string]any)
		if !ok {
			return errors.New("expected Build Bot run")
		}
		_, err = fmt.Fprint(c.out, field(run, "log"))
		return err
	case "download":
		parts := strings.Split(args[4], "/")
		for i, part := range parts {
			parts[i] = url.PathEscape(part)
		}
		target := path + "/artifacts/" + url.PathEscape(args[3]) + "/" + strings.Join(parts, "/")
		if args[5] == "-" {
			return c.download(target, c.out)
		}
		file, err := os.OpenFile(args[5], os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		err = c.download(target, file)
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			_ = os.Remove(args[5])
			return errors.Join(err, closeErr)
		}
		return nil
	}
	return usage
}
