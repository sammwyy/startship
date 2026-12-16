package cli

import (
	"errors"
	"fmt"
)

func (c *cli) runTOTP(args []string) error {
	if len(args) > 1 {
		return errors.New("usage: totp [status|enroll|verify|disable]")
	}
	op := "status"
	if len(args) == 1 {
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
		return errors.New("usage: totp [status|enroll|verify|disable]")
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
