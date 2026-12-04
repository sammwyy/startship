package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/sammwyy/startship/internal/backup"
)

const backupsUsage = "invalid backups arguments; run startship help"

var backupFlags = map[string]string{
	"list":               "service",
	"destinations":       "",
	"destination-add":    "local s3 bucket region prefix path-style iam",
	"destination-test":   "",
	"destination-delete": "",
	"create":             "destination",
	"policy":             "destination schedule timezone keep keep-days consistency off",
	"verify":             "",
	"pin":                "",
	"unpin":              "",
	"delete":             "",
	"download":           "output",
	"import":             "",
	"restore":            "service",
	"restores":           "",
	"restore-confirm":    "",
	"restore-rollback":   "",
	"inspect":            "",
	"unpack":             "",
}

// positional argument counts, workspace included
var backupArity = map[string]int{
	"list": 1, "destinations": 1, "destination-add": 2, "destination-test": 2, "destination-delete": 2,
	"create": 2, "policy": 2, "verify": 2, "pin": 2, "unpin": 2, "delete": 2, "download": 2,
	"import": 2, "restore": 2, "restores": 1, "restore-confirm": 2, "restore-rollback": 2,
	"inspect": 1, "unpack": 2,
}

func (c *cli) runBackups(args []string) error {
	if len(args) == 0 {
		return errors.New("backups action or workspace required; run startship help")
	}
	if _, ok := backupFlags[args[0]]; !ok {
		args = append([]string{"list"}, args...)
	}
	op := args[0]
	a, err := parseResourceArgs(args[1:], backupFlags[op])
	if err != nil {
		return err
	}
	if len(a.positional) != backupArity[op] {
		return errors.New(backupsUsage)
	}
	switch op {
	case "inspect":
		return c.inspectBundle(a.positional[0])
	case "unpack":
		return c.unpackBundle(a.positional[0], a.positional[1])
	}
	ws, err := c.resolve("workspaces", a.positional[0])
	if err != nil {
		return err
	}
	base := "workspaces/" + url.PathEscape(ws) + "/"
	arg := ""
	if len(a.positional) > 1 {
		arg = url.PathEscape(a.positional[1])
	}
	switch op {
	case "list":
		path := base + "backup-runs"
		if a.has("service") {
			target, err := c.serviceTarget(base, a.value("service"), false)
			if err != nil {
				return err
			}
			path += "?target_id=" + url.QueryEscape(target)
		}
		v, err := c.request("GET", path, nil)
		if err != nil || c.raw {
			if err == nil {
				return c.print(v)
			}
			return err
		}
		m, _ := v.(map[string]any)
		runs, _ := m["runs"].([]any)
		rows := make([]any, 0, len(runs))
		for _, r := range runs {
			run, _ := r.(map[string]any)
			target, _ := run["target"].(map[string]any)
			verified := "no"
			if run["verified_at"] != nil {
				verified = "yes"
			}
			rows = append(rows, map[string]any{"id": run["id"], "service": target["name"], "state": run["state"], "trigger": run["trigger"],
				"destination": run["destination_name"], "size_bytes": run["size_bytes"], "verified": verified, "pinned": run["pinned"], "created": run["created_at"]})
		}
		return c.printAccess(rows, "id", "service", "state", "trigger", "destination", "size_bytes", "verified", "pinned", "created")
	case "destinations":
		return c.resourceList(base+"backup-destinations", "destinations", "id", "name", "kind", "enabled", "off_host", "backups", "verified_at", "last_error")
	case "destination-add":
		body, err := destinationBody(a)
		if err != nil {
			return err
		}
		body["name"] = a.positional[1]
		v, err := c.request("POST", base+"backup-destinations", body)
		if err != nil {
			return err
		}
		if m, ok := v.(map[string]any); ok {
			if id, _ := m["id"].(string); id != "" {
				c.request("POST", base+"backup-destinations/"+url.PathEscape(id)+"/test", nil)
			}
		}
		return c.print(v)
	case "destination-test":
		return c.printRequest("POST", base+"backup-destinations/"+arg+"/test", nil)
	case "destination-delete":
		return c.printRequest("DELETE", base+"backup-destinations/"+arg, nil)
	case "create":
		target, err := c.serviceTarget(base, a.positional[1], true)
		if err != nil {
			return err
		}
		var body any
		if a.has("destination") {
			body = map[string]string{"destination_id": a.value("destination")}
		}
		return c.printRequest("POST", base+"backup-targets/"+url.PathEscape(target)+"/runs", body)
	case "policy":
		target, err := c.serviceTarget(base, a.positional[1], true)
		if err != nil {
			return err
		}
		body, err := policyBody(a)
		if err != nil {
			return err
		}
		if !a.has("destination") {
			if v, err := c.request("GET", base+"backup-targets/"+url.PathEscape(target)+"/policy", nil); err == nil {
				if m, ok := v.(map[string]any); ok {
					body["destination_id"] = m["destination_id"]
				}
			}
		}
		if body["destination_id"] == nil {
			return errors.New("--destination is required for a new policy")
		}
		return c.printRequest("PUT", base+"backup-targets/"+url.PathEscape(target)+"/policy", body)
	case "verify":
		return c.printRequest("POST", base+"backup-runs/"+arg+"/verify", nil)
	case "pin", "unpin":
		return c.printRequest("PATCH", base+"backup-runs/"+arg, map[string]bool{"pinned": op == "pin"})
	case "delete":
		return c.printRequest("DELETE", base+"backup-runs/"+arg, nil)
	case "import":
		return c.printRequest("POST", base+"backup-imports", map[string]string{"destination_id": a.positional[1]})
	case "restore":
		if !a.has("service") {
			return errors.New("--service is required")
		}
		return c.printRequest("POST", base+"restores", map[string]string{"backup_id": a.positional[1], "service_id": a.value("service")})
	case "restores":
		return c.resourceList(base+"restores", "restores", "id", "backup_id", "state", "awaiting_confirmation", "created_at", "error")
	case "restore-confirm":
		return c.printRequest("POST", base+"restores/"+arg+"/confirm", nil)
	case "restore-rollback":
		return c.printRequest("POST", base+"restores/"+arg+"/rollback", nil)
	}
	out := io.Writer(os.Stdout)
	if a.has("output") && a.value("output") != "-" {
		f, err := os.Create(a.value("output"))
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}
	return c.download(base+"backup-runs/"+arg+"/download", out)
}

// serviceTarget finds the backup target of a service, creating it when asked.
func (c *cli) serviceTarget(base, service string, create bool) (string, error) {
	v, err := c.request("GET", base+"backup-targets", nil)
	if err != nil {
		return "", err
	}
	m, _ := v.(map[string]any)
	targets, _ := m["targets"].([]any)
	for _, t := range targets {
		if t, ok := t.(map[string]any); ok && (t["resource_id"] == service || t["name"] == service) {
			return t["id"].(string), nil
		}
	}
	if !create {
		return "", fmt.Errorf("service %q has no backups", service)
	}
	v, err = c.request("POST", base+"backup-targets", map[string]string{"kind": "managed_service", "resource_id": service})
	if err != nil {
		return "", err
	}
	if t, ok := v.(map[string]any); ok {
		if id, ok := t["id"].(string); ok {
			return id, nil
		}
	}
	return "", errors.New("unexpected backup target response")
}

func (c *cli) printRequest(method, path string, body any) error {
	v, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	return c.print(v)
}

// destinationBody reads S3 keys from the environment so they stay out of shell history.
func destinationBody(a accessArgs) (map[string]any, error) {
	switch {
	case a.has("local") == a.has("s3"):
		return nil, errors.New("use exactly one of --local PATH or --s3 ENDPOINT")
	case a.has("local"):
		if len(a.flags) != 1 {
			return nil, errors.New("--local takes no other options")
		}
		return map[string]any{"kind": "local", "config": map[string]string{"path": a.value("local")}}, nil
	}
	if !a.has("bucket") {
		return nil, errors.New("--bucket is required")
	}
	cfg := map[string]any{"endpoint": a.value("s3"), "bucket": a.value("bucket")}
	for _, k := range []string{"region", "prefix"} {
		if a.has(k) {
			cfg[k] = a.value(k)
		}
	}
	if a.has("path-style") {
		cfg["path_style"] = a.value("path-style") == "true"
	}
	body := map[string]any{"kind": "s3", "config": cfg}
	if a.has("iam") && a.value("iam") == "true" {
		cfg["iam"] = true
		return body, nil
	}
	id, secret := os.Getenv("STARTSHIP_S3_ACCESS_KEY_ID"), os.Getenv("STARTSHIP_S3_SECRET_ACCESS_KEY")
	if id == "" || secret == "" {
		return nil, errors.New("set STARTSHIP_S3_ACCESS_KEY_ID and STARTSHIP_S3_SECRET_ACCESS_KEY, or pass --iam")
	}
	body["credentials"] = map[string]string{"access_key_id": id, "secret_access_key": secret}
	return body, nil
}

func policyBody(a accessArgs) (map[string]any, error) {
	p := map[string]any{"enabled": !a.has("off"), "schedule": a.value("schedule"), "timezone": "UTC", "keep_count": 7, "keep_days": 30}
	if a.has("destination") {
		p["destination_id"] = a.value("destination")
	}
	if a.has("timezone") {
		p["timezone"] = a.value("timezone")
	}
	if a.has("consistency") {
		p["consistency"] = a.value("consistency")
	}
	for flag, key := range map[string]string{"keep": "keep_count", "keep-days": "keep_days"} {
		if a.has(flag) {
			n, err := strconv.Atoi(a.value(flag))
			if err != nil {
				return nil, fmt.Errorf("--%s must be a number", flag)
			}
			p[key] = n
		}
	}
	return p, nil
}

func (c *cli) inspectBundle(path string) error {
	m, r, closer, err := backup.OpenArtifact(path)
	if err != nil {
		return err
	}
	defer closer.Close()
	stats, err := backup.VerifyArchive(m, r, backup.Limits{})
	if err != nil {
		return fmt.Errorf("verification failed: %w", err)
	}
	return c.print(map[string]any{"verified": true, "manifest": m, "entries": stats.Entries, "uncompressed_bytes": stats.UncompressedBytes})
}

func (c *cli) unpackBundle(path, dir string) error {
	m, r, closer, err := backup.OpenArtifact(path)
	if err != nil {
		return err
	}
	defer closer.Close()
	stats, err := backup.Unpack(m, r, dir, backup.Limits{})
	if err != nil {
		return err
	}
	return c.print(map[string]any{"unpacked": dir, "backup_id": m.BackupID, "entries": stats.Entries, "uncompressed_bytes": stats.UncompressedBytes})
}

func (c *cli) download(path string, out io.Writer) error {
	resp, err := c.doAPI(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	_, err = io.Copy(out, resp.Body)
	return err
}
