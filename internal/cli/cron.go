package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func (c *cli) runCron(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: cron list|create|update|enable|disable|delete|run|runs|logs PROJECT ...")
	}
	sub := args[0]
	projectID, err := c.resolve("projects", args[1])
	if err != nil {
		return err
	}
	base := "projects/" + url.PathEscape(projectID) + "/cron"

	switch sub {
	case "list", "ls":
		if len(args) != 2 {
			return errors.New("usage: cron list PROJECT")
		}
		out, err := c.request("GET", base, nil)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(out)
		}
		m, ok := out.(map[string]any)
		if !ok {
			return errors.New("expected cron snapshot")
		}
		jobs, _ := m["jobs"].([]any)
		if len(jobs) == 0 {
			fmt.Fprintln(c.out, "No scheduled jobs.")
			return nil
		}
		for _, item := range jobs {
			job, ok := item.(map[string]any)
			if !ok {
				continue
			}
			state := "enabled"
			if enabled, ok := job["enabled"].(bool); ok && !enabled {
				state = "disabled"
			}
			next := field(job, "next_run_human")
			if next == "" {
				next = "-"
			}
			desc := field(job, "schedule_description")
			if desc == "" {
				desc = field(job, "schedule")
			}
			fmt.Fprintf(c.out, "%s\t%s\t%s (%s)\t%s\tnext: %s\n",
				field(job, "id"),
				field(job, "name"),
				field(job, "schedule"),
				desc,
				state,
				next,
			)
		}
		return nil

	case "create", "add":
		payload := map[string]any{"enabled": true}
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--name":
				i++
				if i >= len(args) {
					return errors.New("--name requires a value")
				}
				payload["name"] = args[i]
			case "--schedule":
				i++
				if i >= len(args) {
					return errors.New("--schedule requires a value")
				}
				payload["schedule"] = args[i]
			case "--command", "--cmd":
				i++
				if i >= len(args) {
					return errors.New("--command requires a value")
				}
				payload["command"] = args[i]
			case "--container":
				i++
				if i >= len(args) {
					return errors.New("--container requires a value")
				}
				payload["container_id"] = args[i]
			case "--timezone", "--tz":
				i++
				if i >= len(args) {
					return errors.New("--timezone requires a value")
				}
				payload["timezone"] = args[i]
			case "--timeout":
				i++
				if i >= len(args) {
					return errors.New("--timeout requires a value")
				}
				sec, err := strconv.Atoi(args[i])
				if err != nil {
					return fmt.Errorf("invalid --timeout %q: %w", args[i], err)
				}
				payload["timeout_seconds"] = sec
			case "--enable":
				payload["enabled"] = true
			case "--disable":
				payload["enabled"] = false
			default:
				return fmt.Errorf("unknown flag: %s", args[i])
			}
		}
		if payload["name"] == nil || payload["schedule"] == nil || payload["command"] == nil {
			return errors.New("usage: cron create PROJECT --name NAME --schedule EXPR --command CMD [--container ID] [--timezone TZ] [--timeout SEC] [--disable]")
		}
		out, err := c.request("POST", base, payload)
		if err != nil {
			return err
		}
		return c.print(out)

	case "update", "edit":
		if len(args) < 4 {
			return errors.New("usage: cron update PROJECT JOB [--name NAME] [--schedule EXPR] [--command CMD] [--container ID] [--timezone TZ] [--timeout SEC] [--enable|--disable]")
		}
		jobID, err := c.resolveCronJob(base, args[2])
		if err != nil {
			return err
		}
		payload := map[string]any{}
		for i := 3; i < len(args); i++ {
			switch args[i] {
			case "--name":
				i++
				if i >= len(args) {
					return errors.New("--name requires a value")
				}
				payload["name"] = args[i]
			case "--schedule":
				i++
				if i >= len(args) {
					return errors.New("--schedule requires a value")
				}
				payload["schedule"] = args[i]
			case "--command", "--cmd":
				i++
				if i >= len(args) {
					return errors.New("--command requires a value")
				}
				payload["command"] = args[i]
			case "--container":
				i++
				if i >= len(args) {
					return errors.New("--container requires a value")
				}
				payload["container_id"] = args[i]
			case "--timezone", "--tz":
				i++
				if i >= len(args) {
					return errors.New("--timezone requires a value")
				}
				payload["timezone"] = args[i]
			case "--timeout":
				i++
				if i >= len(args) {
					return errors.New("--timeout requires a value")
				}
				sec, err := strconv.Atoi(args[i])
				if err != nil {
					return fmt.Errorf("invalid --timeout %q: %w", args[i], err)
				}
				payload["timeout_seconds"] = sec
			case "--enable":
				payload["enabled"] = true
			case "--disable":
				payload["enabled"] = false
			default:
				return fmt.Errorf("unknown flag: %s", args[i])
			}
		}
		if len(payload) == 0 {
			return errors.New("no fields provided to update")
		}
		out, err := c.request("PATCH", base+"/"+url.PathEscape(jobID), payload)
		if err != nil {
			return err
		}
		return c.print(out)

	case "enable", "disable":
		if len(args) != 3 {
			return fmt.Errorf("usage: cron %s PROJECT JOB", sub)
		}
		jobID, err := c.resolveCronJob(base, args[2])
		if err != nil {
			return err
		}
		out, err := c.request("PATCH", base+"/"+url.PathEscape(jobID), map[string]bool{"enabled": sub == "enable"})
		if err != nil {
			return err
		}
		return c.print(out)

	case "delete", "rm", "remove":
		if len(args) != 3 {
			return errors.New("usage: cron delete PROJECT JOB")
		}
		jobID, err := c.resolveCronJob(base, args[2])
		if err != nil {
			return err
		}
		out, err := c.request("DELETE", base+"/"+url.PathEscape(jobID), nil)
		if err != nil {
			return err
		}
		return c.print(out)

	case "run", "trigger":
		if len(args) != 3 {
			return errors.New("usage: cron run PROJECT JOB")
		}
		jobID, err := c.resolveCronJob(base, args[2])
		if err != nil {
			return err
		}
		out, err := c.request("POST", base+"/"+url.PathEscape(jobID)+"/run", nil)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(out)
		}
		m, ok := out.(map[string]any)
		if !ok {
			return c.print(out)
		}
		fmt.Fprintf(c.out, "Started run %s (%s)\n", field(m, "id"), field(m, "status"))
		return nil

	case "runs", "history":
		if len(args) < 3 {
			return errors.New("usage: cron runs PROJECT JOB [--limit N]")
		}
		jobID, err := c.resolveCronJob(base, args[2])
		if err != nil {
			return err
		}
		query := ""
		for i := 3; i < len(args); i++ {
			if args[i] == "--limit" {
				i++
				if i >= len(args) {
					return errors.New("--limit requires a value")
				}
				query = "?limit=" + url.QueryEscape(args[i])
			} else {
				return fmt.Errorf("unknown flag: %s", args[i])
			}
		}
		out, err := c.request("GET", base+"/"+url.PathEscape(jobID)+"/runs"+query, nil)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(out)
		}
		runs, _ := out.([]any)
		if len(runs) == 0 {
			fmt.Fprintln(c.out, "No runs recorded.")
			return nil
		}
		for _, item := range runs {
			run, ok := item.(map[string]any)
			if !ok {
				continue
			}
			exitStr := "-"
			if code, ok := run["exit_code"].(float64); ok {
				exitStr = fmt.Sprintf("%d", int(code))
			}
			durStr := "-"
			if ms, ok := run["duration_ms"].(float64); ok && ms > 0 {
				durStr = fmt.Sprintf("%dms", int64(ms))
			}
			fmt.Fprintf(c.out, "%s\t%s\t%s\texit=%s\tduration=%s\t%s\n",
				field(run, "id"),
				field(run, "status"),
				field(run, "trigger"),
				exitStr,
				durStr,
				field(run, "started_at"),
			)
		}
		return nil

	case "logs", "log":
		if len(args) != 3 {
			return errors.New("usage: cron logs PROJECT RUN_ID")
		}
		out, err := c.request("GET", base+"/runs/"+url.PathEscape(args[2]), nil)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(out)
		}
		m, ok := out.(map[string]any)
		if !ok {
			return errors.New("expected cron run")
		}
		logText := field(m, "log")
		if logText == "" {
			fmt.Fprintln(c.out, "(no output)")
			return nil
		}
		fmt.Fprint(c.out, logText)
		if !strings.HasSuffix(logText, "\n") {
			fmt.Fprintln(c.out)
		}
		return nil

	default:
		return fmt.Errorf("unknown cron subcommand: %s", sub)
	}
}

func (c *cli) resolveCronJob(base, target string) (string, error) {
	out, err := c.request("GET", base, nil)
	if err != nil {
		return "", err
	}
	m, ok := out.(map[string]any)
	if !ok {
		return target, nil
	}
	jobs, _ := m["jobs"].([]any)
	for _, item := range jobs {
		job, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if field(job, "id") == target {
			return target, nil
		}
	}
	var match string
	for _, item := range jobs {
		job, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if strings.EqualFold(field(job, "name"), target) {
			if match != "" {
				return "", fmt.Errorf("multiple cron jobs named %q; use job ID", target)
			}
			match = field(job, "id")
		}
	}
	if match != "" {
		return match, nil
	}
	return target, nil
}
