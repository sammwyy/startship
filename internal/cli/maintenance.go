package cli

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

func (c *cli) runMaintenance(args []string) error {
	if len(args) < 2 {
		return errors.New("expected maintenance status|on|off PROJECT [options]")
	}
	action, project := args[0], args[1]
	args = args[2:]

	var envName string
	body := map[string]any{}
	var bypassCIDRs []string
	setCIDRs := false

	for i := 0; i < len(args); i++ {
		flag := args[i]
		needValue := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", flag)
			}
			i++
			return args[i], nil
		}
		switch flag {
		case "--environment", "-e":
			val, err := needValue()
			if err != nil {
				return err
			}
			envName = val
		case "--headline":
			val, err := needValue()
			if err != nil {
				return err
			}
			body["headline"] = val
		case "--message":
			val, err := needValue()
			if err != nil {
				return err
			}
			body["message"] = val
		case "--retry-after":
			val, err := needValue()
			if err != nil {
				return err
			}
			sec, err := strconv.Atoi(val)
			if err != nil || sec < 0 {
				return fmt.Errorf("invalid --retry-after %q", val)
			}
			body["retry_after_seconds"] = sec
		case "--eta":
			val, err := needValue()
			if err != nil {
				return err
			}
			body["eta"] = val
		case "--bypass-cidr":
			val, err := needValue()
			if err != nil {
				return err
			}
			setCIDRs = true
			for _, item := range strings.Split(val, ",") {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					bypassCIDRs = append(bypassCIDRs, trimmed)
				}
			}
		case "--bypass-token":
			val, err := needValue()
			if err != nil {
				return err
			}
			body["bypass_token"] = val
		case "--pause-cron", "--no-pause-cron":
			body["pause_cron"] = flag == "--pause-cron"
		case "--stop-containers", "--no-stop-containers":
			body["stop_containers"] = flag == "--stop-containers"
		default:
			return fmt.Errorf("unknown maintenance option %q", flag)
		}
	}

	envPath, err := c.environmentPath(project, envName)
	if err != nil {
		return err
	}
	path := envPath + "/maintenance"

	var resp any
	switch action {
	case "status":
		if len(body) > 0 || setCIDRs {
			return errors.New("maintenance status only accepts --environment")
		}
		resp, err = c.request(http.MethodGet, path, nil)
	case "on":
		body["enabled"] = true
		if setCIDRs {
			body["bypass_cidrs"] = bypassCIDRs
		}
		resp, err = c.request(http.MethodPut, path, body)
	case "off":
		if len(body) > 0 || setCIDRs {
			return errors.New("maintenance off only accepts --environment")
		}
		resp, err = c.request(http.MethodPut, path, map[string]any{"enabled": false})
	default:
		return fmt.Errorf("unknown maintenance action %q (expected status, on, or off)", action)
	}
	if err != nil {
		return err
	}
	if c.raw {
		return c.print(resp)
	}
	return c.printMaintenanceStatus(resp)
}

func (c *cli) printMaintenanceStatus(v any) error {
	m, _ := v.(map[string]any)
	maint, _ := m["maintenance"].(map[string]any)
	enabled, _ := maint["enabled"].(bool)
	state := "off"
	if enabled {
		state = "on"
	}
	envName := field(m, "environment_name")
	if envName == "" {
		envName = field(m, "environment_id")
	}
	fmt.Fprintf(c.out, "Environment: %s\n", envName)
	fmt.Fprintf(c.out, "Maintenance: %s\n", state)
	if headline := field(maint, "headline"); headline != "" {
		fmt.Fprintf(c.out, "Headline:    %s\n", headline)
	}
	if message := field(maint, "message"); message != "" {
		fmt.Fprintf(c.out, "Message:     %s\n", message)
	}
	if retry, ok := maint["retry_after_seconds"].(float64); ok && retry > 0 {
		fmt.Fprintf(c.out, "Retry-After: %ds\n", int(retry))
	}
	if eta := field(maint, "eta"); eta != "" {
		fmt.Fprintf(c.out, "ETA:         %s\n", eta)
	}
	if rawCIDRs, ok := maint["bypass_cidrs"].([]any); ok && len(rawCIDRs) > 0 {
		cidrs := make([]string, 0, len(rawCIDRs))
		for _, item := range rawCIDRs {
			if s, ok := item.(string); ok {
				cidrs = append(cidrs, s)
			}
		}
		fmt.Fprintf(c.out, "Bypass CIDR: %s\n", strings.Join(cidrs, ", "))
	}
	if configured, _ := maint["bypass_token_configured"].(bool); configured {
		fmt.Fprintf(c.out, "Bypass token: configured\n")
	}
	if pause, _ := maint["pause_cron"].(bool); pause {
		fmt.Fprintf(c.out, "Cron jobs:   paused while on\n")
	}
	if stop, _ := maint["stop_containers"].(bool); stop {
		fmt.Fprintf(c.out, "Containers:  stopped while on\n")
	}
	if n, ok := m["containers_stopped"].(float64); ok && n > 0 {
		fmt.Fprintf(c.out, "Stopped now: %d container(s)\n", int(n))
	}
	if msg := field(m, "runtime_error"); msg != "" {
		return fmt.Errorf("maintenance settings saved, but containers were not fully reconciled: %s", msg)
	}
	return nil
}
