package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

func (c *cli) confirmTOTPChange(warning string, yes bool) (bool, error) {
	if c.raw {
		out := c.out
		c.out = os.Stderr
		defer func() { c.out = out }()
	}
	fmt.Fprintln(c.out, warning)
	if yes {
		return true, nil
	}
	answer, err := c.prompt("Continue? [y/N]", false)
	if err != nil {
		return false, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

func (c *cli) runTOTP(args []string) error {
	const usage = "usage: totp [status | enroll [--yes] | verify | disable]"
	yes := len(args) == 2 && args[0] == "enroll" && args[1] == "--yes"
	if len(args) > 1 && !yes {
		return errors.New(usage)
	}
	op := "status"
	if len(args) > 0 {
		op = args[0]
	}
	switch op {
	case "status":
		v, err := c.request("GET", "totp", nil)
		if err != nil {
			return err
		}
		return c.print(v)
	case "enroll", "disable", "verify":
		if op == "enroll" {
			ok, err := c.confirmTOTPChange("Enabling two-factor authentication blocks your personal access tokens for both API and MCP. Automations using those tokens will stop working.", yes)
			if err != nil || !ok {
				return err
			}
		}
		input := map[string]string{}
		if op != "verify" {
			password, err := c.prompt("Current password", true)
			if err != nil {
				return err
			}
			if op == "enroll" {
				return c.enrollTOTP(password)
			}
			input["password"] = password
		}
		code, err := c.prompt("Authenticator code", true)
		if err != nil {
			return err
		}
		input["code"] = code
		if _, err = c.request("POST", "totp/"+op, input); err != nil {
			return err
		}
		if op == "disable" {
			fmt.Fprintln(c.out, "Two-factor authentication disabled.")
		}
		return nil
	default:
		return errors.New(usage)
	}
}

func (c *cli) enrollTOTP(password string) error {
	v, err := c.request("POST", "totp/enroll", map[string]string{"password": password})
	if err != nil {
		return err
	}
	data, _ := v.(map[string]any)
	secret := field(data, "secret")
	if secret == "" {
		return errors.New("no setup key received")
	}
	fmt.Fprintf(c.out, "Add a time-based account in your authenticator using this setup key. Keep it private.\nSetup key: %s\n", secret)
	code, err := c.prompt("Authenticator code", true)
	if err != nil {
		return err
	}
	if _, err = c.request("POST", "totp/confirm", map[string]string{"code": code}); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Two-factor authentication enabled.")
	return nil
}
