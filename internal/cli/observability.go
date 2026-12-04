package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func readFlags(args []string, allowed map[string]bool) (map[string]string, []string, error) {
	flags := map[string]string{}
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		name := strings.TrimPrefix(arg, "--")
		needsValue, ok := allowed[name]
		if !ok {
			return nil, nil, fmt.Errorf("unknown option %s", arg)
		}
		if _, duplicate := flags[name]; duplicate {
			return nil, nil, fmt.Errorf("duplicate option %s", arg)
		}
		flags[name] = "true"
		if needsValue {
			i++
			if i >= len(args) || args[i] == "" || strings.HasPrefix(args[i], "--") {
				return nil, nil, fmt.Errorf("%s requires a value", arg)
			}
			flags[name] = args[i]
		}
	}
	return flags, positional, nil
}

func (c *cli) runMetrics(args []string) error {
	if len(args) == 0 || args[0] != "query" && args[0] != "export" {
		return errors.New("usage: metrics query|export PROJECT --environment ENV [--from UNIX --to UNIX --step 60|3600 --series METRIC --format json|csv]")
	}
	export := args[0] == "export"
	flags, positional, err := readFlags(args[1:], map[string]bool{
		"environment": true, "service": true, "node": true, "from": true, "to": true, "step": true, "series": true, "format": true,
	})
	if err != nil {
		return err
	}
	var path string
	switch {
	case flags["environment"] != "" && flags["service"] == "" && flags["node"] == "" && len(positional) == 1:
		env, err := c.environmentPath(positional[0], flags["environment"])
		if err != nil {
			return err
		}
		path = env + "/metrics"
	case !export && len(positional) == 0 && flags["environment"] == "" && flags["service"] != "" && flags["node"] == "":
		path = "services/" + url.PathEscape(flags["service"]) + "/metrics"
	case !export && len(positional) == 0 && flags["environment"] == "" && flags["node"] != "" && flags["service"] == "":
		path = "system/nodes/" + url.PathEscape(flags["node"]) + "/metrics"
	default:
		return errors.New("select a project and --environment, or query one --service or --node")
	}
	params := url.Values{}
	for _, key := range []string{"from", "to", "step", "series", "format"} {
		if flags[key] != "" {
			params.Set(key, flags[key])
		}
	}
	if export {
		res, err := c.doAPI("GET", path+"/export?"+params.Encode(), nil)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("metrics export: %s", res.Status)
		}
		_, err = io.Copy(c.out, res.Body)
		return err
	}
	out, err := c.request("GET", path+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	return c.print(out)
}

func (c *cli) runObservability(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: observability get SCOPE | set SCOPE FILE | export-test [PROBE_ID]")
	}
	if args[0] == "export-test" && len(args) <= 2 {
		method, path := "POST", "system/observability/export/test"
		if len(args) == 2 {
			method, path = "GET", path+"/"+url.PathEscape(args[1])
		}
		result, err := c.request(method, path, nil)
		if err != nil {
			return err
		}
		if err := c.print(result); err != nil {
			return err
		}
		if v, ok := result.(map[string]any); ok && v["state"] == "failed" {
			return errors.New("collector probe failed")
		}
		return nil
	}
	if len(args) != 2 && len(args) != 3 || args[0] != "get" && args[0] != "set" ||
		args[0] == "get" && len(args) != 2 || args[0] == "set" && len(args) != 3 {
		return errors.New("usage: observability get SCOPE | set SCOPE FILE | export-test [PROBE_ID]")
	}
	path := "system/observability"
	if args[1] != "system" {
		workspace, err := c.resolve("workspaces", args[1])
		if err != nil {
			return err
		}
		path = "workspaces/" + url.PathEscape(workspace) + "/observability"
	}
	method := "GET"
	var body any
	if args[0] == "set" {
		method = "PUT"
		var reader io.Reader = c.in
		if args[2] != "-" {
			file, err := os.Open(args[2])
			if err != nil {
				return err
			}
			defer file.Close()
			reader = file
		}
		decoder := json.NewDecoder(io.LimitReader(reader, 8193))
		if err := decoder.Decode(&body); err != nil || decoder.Decode(new(any)) != io.EOF || body == nil {
			return errors.New("invalid policy JSON")
		}
	}
	out, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	return c.print(out)
}

func (c *cli) runEnvironmentLogs(args []string) error {
	flags, positional, err := readFlags(args, map[string]bool{
		"environment": true, "deployment": true, "follow": false, "stream": true, "cursor": true,
	})
	if err != nil {
		return err
	}
	if len(positional) != 1 || flags["environment"] == "" {
		return errors.New("usage: logs PROJECT --environment ENV [--deployment ID] [--follow | --stream ID] [--cursor CURSOR]")
	}
	env, err := c.environmentPath(positional[0], flags["environment"])
	if err != nil {
		return err
	}
	if flags["follow"] != "" {
		if flags["stream"] != "" || flags["cursor"] != "" {
			return errors.New("--follow does not take --stream or --cursor")
		}
		parts := strings.Split(env, "/")
		project, _ := url.PathUnescape(parts[1])
		environment, _ := url.PathUnescape(parts[3])
		return c.followEnvironmentLogs(project, environment, flags["deployment"])
	}
	path := env + "/log-streams"
	if flags["stream"] != "" {
		path += "/" + url.PathEscape(flags["stream"]) + "/entries"
	}
	out, err := c.request("GET", path+"?deployment="+url.QueryEscape(flags["deployment"])+"&cursor="+url.QueryEscape(flags["cursor"]), nil)
	if err != nil {
		return err
	}
	return c.print(out)
}

func (c *cli) followEnvironmentLogs(project, env, deployment string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	server, client, err := c.transport()
	if err != nil {
		return err
	}
	headers := http.Header{"User-Agent": {"Startship-CLI"}}
	if strings.HasPrefix(c.Token, "sst_") {
		headers.Set("Authorization", "Bearer "+c.Token)
	} else if c.Token != "" {
		headers.Set("Cookie", (&http.Cookie{Name: "startship_session", Value: c.Token}).String())
	}
	ws, _, err := websocket.Dial(ctx, server+"/api/live?topic=log_tail", &websocket.DialOptions{HTTPClient: client, HTTPHeader: headers})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1 << 20)
	var ready struct{ Type string }
	if err := wsjson.Read(ctx, ws, &ready); err != nil {
		return err
	}
	if ready.Type != "ready" {
		return errors.New("unexpected live handshake")
	}
	if err := wsjson.Write(ctx, ws, map[string]string{"type": "subscribe", "id": "logs", "topic": "log_tail",
		"project_id": project, "environment_id": env, "deployment_id": deployment}); err != nil {
		return err
	}
	var lastAt int64
	var lastStream string
	for {
		var message struct {
			Type, Error string
			Data        []struct {
				Stream    string `json:"stream_id"`
				At        int64  `json:"at_ms"`
				Text      string `json:"text"`
				Truncated bool   `json:"truncated"`
			}
		}
		if err := wsjson.Read(ctx, ws, &message); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if message.Type == "error" {
			return errors.New(message.Error)
		}
		if message.Type != "snapshot" {
			continue
		}
		for i := len(message.Data) - 1; i >= 0; i-- {
			entry := message.Data[i]
			if entry.At < lastAt || entry.At == lastAt && entry.Stream <= lastStream {
				continue
			}
			lastAt, lastStream = entry.At, entry.Stream
			if c.raw {
				if err := json.NewEncoder(c.out).Encode(entry); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(c.out, "%s %s", time.UnixMilli(entry.At).UTC().Format(time.RFC3339), entry.Text)
				if entry.Truncated {
					fmt.Fprintln(c.out, "[Output truncated]")
				}
			}
		}
	}
}
