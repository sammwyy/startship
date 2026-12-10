package cli

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
)

func (c *cli) runLimits(args []string) error {
	if len(args) < 2 {
		return errors.New("expected limits get|set|clear PROJECT [options]")
	}
	action, project := args[0], args[1]
	args = args[2:]
	var envName string
	body := map[string]any{}
	for i := 0; i < len(args); i++ {
		flag, value, hasValue := strings.Cut(args[i], "=")
		needValue := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", flag)
			}
			i++
			return args[i], nil
		}
		if action == "clear" && flag != "--environment" && flag != "-e" {
			if hasValue {
				return fmt.Errorf("%s takes no value with limits clear", flag)
			}
			key := map[string]string{"--memory": "memory_mb", "--cpus": "cpus", "--pids": "pids_limit"}[flag]
			if key == "" {
				return fmt.Errorf("unknown limits option %q", flag)
			}
			body[key] = 0
			continue
		}
		val, err := needValue()
		if err != nil {
			return err
		}
		switch flag {
		case "--environment", "-e":
			envName = val
		case "--memory":
			mb, err := parseMemoryMB(val)
			if err != nil {
				return err
			}
			body["memory_mb"] = mb
		case "--cpus":
			cpus, err := strconv.ParseFloat(val, 64)
			if err != nil || cpus < 0 || math.IsNaN(cpus) || math.IsInf(cpus, 0) {
				return fmt.Errorf("invalid --cpus %q", val)
			}
			body["cpus"] = cpus
		case "--pids":
			pids, err := strconv.Atoi(val)
			if err != nil || pids < 0 {
				return fmt.Errorf("invalid --pids %q", val)
			}
			body["pids_limit"] = pids
		default:
			return fmt.Errorf("unknown limits option %q", flag)
		}
	}
	envPath, err := c.environmentPath(project, envName)
	if err != nil {
		return err
	}
	path := envPath + "/limits"
	var resp any
	switch action {
	case "get":
		if len(body) > 0 {
			return errors.New("limits get only accepts --environment")
		}
		resp, err = c.request(http.MethodGet, path, nil)
	case "set":
		if len(body) == 0 {
			return errors.New("limits set needs --memory, --cpus or --pids")
		}
		resp, err = c.request(http.MethodPut, path, body)
	case "clear":
		if len(body) == 0 {
			resp, err = c.request(http.MethodDelete, path, nil)
		} else {
			resp, err = c.request(http.MethodPut, path, body)
		}
	default:
		return fmt.Errorf("unknown limits action %q (expected get, set, or clear)", action)
	}
	if err != nil {
		return err
	}
	if c.raw {
		return c.print(resp)
	}
	return c.printLimits(resp)
}

// parseMemoryMB reads 512, 512m, 512MB, 1g or 1.5GB as mebibytes.
func parseMemoryMB(value string) (int, error) {
	v := strings.ToLower(strings.TrimSpace(value))
	v = strings.TrimSuffix(strings.TrimSuffix(v, "ib"), "b")
	factor := 1.0
	if strings.HasSuffix(v, "g") {
		factor, v = 1024, strings.TrimSuffix(v, "g")
	} else {
		v = strings.TrimSuffix(v, "m")
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("invalid --memory %q (use 512m or 1g)", value)
	}
	return int(math.Round(n * factor)), nil
}

func (c *cli) printLimits(v any) error {
	m, _ := v.(map[string]any)
	limits, _ := m["limits"].(map[string]any)
	defaults, _ := m["defaults"].(map[string]any)
	name := field(m, "environment")
	if name == "" {
		name = field(m, "environment_id")
	}
	fmt.Fprintf(c.out, "Environment: %s\n", name)
	row := func(label, key string, format func(float64) string) {
		if n, _ := limits[key].(float64); n > 0 {
			fmt.Fprintf(c.out, "%-12s %s\n", label, format(n))
		} else if n, _ := defaults[key].(float64); n > 0 {
			fmt.Fprintf(c.out, "%-12s %s (platform default)\n", label, format(n))
		} else {
			fmt.Fprintf(c.out, "%-12s unlimited\n", label)
		}
	}
	row("Memory:", "memory_mb", func(n float64) string {
		if n >= 1024 && math.Mod(n, 1024) == 0 {
			return fmt.Sprintf("%g GiB", n/1024)
		}
		return fmt.Sprintf("%g MiB", n)
	})
	row("CPU:", "cpus", func(n float64) string { return fmt.Sprintf("%g cores", n) })
	row("PIDs:", "pids_limit", func(n float64) string { return fmt.Sprintf("%g", n) })
	fmt.Fprintln(c.out, "Changes apply on the next deploy.")
	return nil
}
