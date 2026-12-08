package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
)

func (c *cli) runCanary(args []string) error {
	if len(args) < 2 {
		return errors.New("expected canary status|start|configure|set-weight|promote|abort PROJECT [options]")
	}
	action, project := args[0], args[1]
	flags := flag.NewFlagSet("canary", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var env string
	flags.StringVar(&env, "environment", "", "environment name or ID (defaults to Production)")
	flags.StringVar(&env, "e", "", "environment name or ID")
	weight := flags.Int("weight", 0, "percentage of canary traffic")
	sticky := flags.Bool("sticky", false, "enable sticky assignment")
	header := flags.Bool("header-override", false, "enable QA header override")
	source := flags.String("source", "", "reuse a sealed release")
	threshold := flags.Float64("max-5xx", 0, "maximum 5xx percentage")
	minimum := flags.Int64("min-requests", 0, "minimum canary requests before rollback")
	noGuardrail := flags.Bool("no-guardrail", false, "disable auto-rollback")
	if err := flags.Parse(args[2:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected canary arguments")
	}
	set := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if *weight < 0 || *weight > 100 {
		return errors.New("canary weight must be 0–100")
	}
	if set["max-5xx"] != set["min-requests"] || set["max-5xx"] &&
		(*noGuardrail || math.IsNaN(*threshold) || *threshold < 0 || *threshold > 100 || *minimum < 1) {
		return errors.New("specify both --max-5xx (0–100) and --min-requests (positive) to enable the guardrail")
	}
	switch action {
	case "start", "configure", "set-weight", "status", "promote", "abort":
	default:
		return fmt.Errorf("unknown canary action %q", action)
	}
	for name := range set {
		if name == "environment" || name == "e" {
			continue
		}
		if (action == "start" || action == "configure" && name != "source") || action == "set-weight" && name == "weight" {
			continue
		}
		return fmt.Errorf("--%s is not supported for canary %s", name, action)
	}
	if action == "set-weight" && !set["weight"] {
		return errors.New("set-weight requires --weight")
	}
	path, err := c.environmentPath(project, env)
	if err != nil {
		return err
	}
	path += "/canary"
	policy := map[string]any{"weight": 0, "sticky": false, "header_override": false, "guardrail": nil}
	body := map[string]any{}
	method := http.MethodPost
	if action != "start" {
		status, err := c.request(http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		if action == "status" {
			return c.print(status)
		}
		view, _ := status.(map[string]any)
		rollout, _ := view["rollout"].(map[string]any)
		id := field(rollout, "deployment_id")
		if id == "" {
			return errors.New("no canary rollout for this environment")
		}
		body["deployment_id"] = id
		if action == "promote" || action == "abort" {
			result, err := c.request(method, path+"/"+action, body)
			if err != nil {
				return err
			}
			return c.print(result)
		}
		if existing, ok := rollout["policy"].(map[string]any); ok {
			policy = existing
		}
		method = http.MethodPut
	} else {
		body["source_deployment_id"] = *source
	}
	for flag, key := range map[string]string{"weight": "weight", "sticky": "sticky", "header-override": "header_override"} {
		if set[flag] {
			policy[key] = map[string]any{"weight": *weight, "sticky": *sticky, "header-override": *header}[flag]
		}
	}
	if *noGuardrail {
		policy["guardrail"] = nil
	}
	if set["max-5xx"] {
		policy["guardrail"] = map[string]any{"error_rate": *threshold, "min_requests": *minimum}
	}
	body["policy"] = policy
	result, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	return c.print(result)
}
