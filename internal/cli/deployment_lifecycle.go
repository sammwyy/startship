package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (c *cli) waitDeployment(v any) error {
	id := lifecycleField(v, "id")
	if id == "" {
		return errors.New("deployment response missing ID")
	}
	for {
		next, err := c.request(http.MethodGet, "releases/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		switch state := lifecycleField(next, "status"); state {
		case "running", "superseded":
			return c.print(next)
		case "failed", "cancelled", "unknown":
			_ = c.print(next)
			return fmt.Errorf("deployment %s", state)
		}
		time.Sleep(time.Second)
	}
}

func (c *cli) runPromote(args []string, wait bool) error {
	rebuild := len(args) == 9 && args[8] == "--rebuild-if-incompatible"
	if len(args) != 8 && !rebuild || args[1] != "--from" || args[3] != "--to" || args[5] != "--release" || args[7] != "--confirm" {
		return errors.New("expected promote PROJECT --from ENVIRONMENT --to ENVIRONMENT --release RELEASE --confirm")
	}
	from, err := c.environmentPath(args[0], args[2])
	if err != nil {
		return err
	}
	to, err := c.environmentPath(args[0], args[4])
	if err != nil {
		return err
	}
	v, err := c.request(http.MethodPost, to+"/promotions",
		map[string]any{"source_environment_id": environmentPathID(from), "source_deployment_id": args[6], "rebuild_if_incompatible": rebuild})
	if err != nil {
		return err
	}
	if wait {
		return c.waitDeployment(v)
	}
	return c.print(v)
}

func environmentPathID(path string) string {
	id, _ := url.PathUnescape(path[strings.LastIndexByte(path, '/')+1:])
	return id
}

func (c *cli) runConfigSync(args []string) error {
	if (len(args) != 5 && len(args) != 8) || args[1] != "--from" || args[3] != "--to" || len(args) == 8 && args[5] != "--apply" {
		return errors.New("expected config sync PROJECT --from ENVIRONMENT --to ENVIRONMENT [--apply SOURCE_VERSION TARGET_VERSION]")
	}
	from, err := c.environmentPath(args[0], args[2])
	if err != nil {
		return err
	}
	to, err := c.environmentPath(args[0], args[4])
	if err != nil {
		return err
	}
	path := to + "/config-sync"
	body := map[string]any{"source_environment_id": environmentPathID(from)}
	if len(args) == 5 {
		path += "/preview"
	} else {
		for i, key := range []string{"source_version", "target_version"} {
			version, err := strconv.ParseInt(args[6+i], 10, 64)
			if err != nil || version < 1 {
				return fmt.Errorf("invalid %s", key)
			}
			body[key] = version
		}
	}
	return c.requestPrint(http.MethodPost, path, body)
}

func (c *cli) runHooks(args []string, wait bool) error {
	if len(args) < 3 {
		return errors.New("expected hooks ACTION PROJECT ENVIRONMENT")
	}
	path, err := c.environmentPath(args[1], args[2])
	if err != nil {
		return err
	}
	switch args[0] {
	case "get":
		if len(args) == 3 {
			return c.requestPrint(http.MethodGet, path+"/hooks", nil)
		}
	case "set":
		if len(args) == 4 {
			body, err := c.environmentJSON(args[3])
			if err != nil {
				return err
			}
			return c.requestPrint(http.MethodPut, path+"/hooks", body)
		}
	case "runs", "tail", "retry", "resolve":
		if len(args) < 4 {
			break
		}
		path += "/deployments/" + url.PathEscape(args[3]) + "/hook-runs"
		if args[0] == "runs" && len(args) == 4 {
			return c.requestPrint(http.MethodGet, path, nil)
		}
		if len(args) < 5 {
			break
		}
		run := path + "/" + url.PathEscape(args[4])
		if args[0] == "tail" && len(args) == 5 {
			return c.tailHook(path, run, args[4], wait)
		}
		if args[0] == "retry" && len(args) == 6 && args[5] == "--confirm" {
			return c.requestPrint(http.MethodPost, run+"/retry", map[string]bool{"confirm": true})
		}
		if args[0] == "resolve" && len(args) == 7 && args[6] == "--confirm" {
			return c.requestPrint(http.MethodPost, run+"/resolve", map[string]any{"confirm": true, "decision": args[5]})
		}
	}
	return errors.New("invalid hooks arguments; run startship help")
}

func (c *cli) tailHook(path, run, id string, wait bool) error {
	state := ""
	for wait {
		v, err := c.request(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		rows, _ := v.([]any)
		for _, row := range rows {
			if lifecycleField(row, "id") == id {
				state = lifecycleField(row, "state")
				break
			}
		}
		if state == "" {
			return errors.New("hook run not found")
		}
		if state != "queued" && state != "running" {
			break
		}
		time.Sleep(time.Second)
	}
	v, err := c.request(http.MethodGet, run+"/logs", nil)
	if err != nil {
		return err
	}
	if c.raw {
		err = c.print(v)
	} else {
		_, err = fmt.Fprint(c.out, lifecycleField(v, "log"))
	}
	if err == nil && state != "" && state != "succeeded" {
		err = fmt.Errorf("hook %s", state)
	}
	return err
}

func lifecycleField(v any, name string) string {
	row, _ := v.(map[string]any)
	return field(row, name)
}

func (c *cli) requestPrint(method, path string, body any) error {
	v, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	return c.print(v)
}
