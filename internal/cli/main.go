package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	daemonconfig "github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/setup"
	"github.com/sammwyy/startship/internal/update"
	"github.com/sammwyy/startship/internal/version"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"
)

type config struct {
	Server  string `json:"server"`
	Token   string `json:"token"`
	Refresh string `json:"refresh,omitempty"`
}
type cli struct {
	config
	path                   string
	pathErr                error
	in                     *bufio.Reader
	out                    io.Writer
	client                 *http.Client
	raw                    bool
	noColor                bool
	socketPermissionDenied bool
	updates                *update.Client
	binDir                 string
	restart                func() (bool, error)
	poll                   time.Duration
	probes                 *setup.Probes
	terminal               func() bool
}

func (c *cli) transport() (string, *http.Client, error) {
	server := c.Server
	if server == "" {
		path := os.Getenv("STARTSHIP_SOCKET")
		if path == "" {
			path = "/run/startship/startship.sock"
		}
		if _, err := os.Stat(path); err == nil || errors.Is(err, os.ErrPermission) {
			conn, err := net.DialTimeout("unix", path, time.Second)
			if err == nil {
				conn.Close()
				server = "unix://" + path
			} else if errors.Is(err, syscall.EACCES) {
				c.socketPermissionDenied = true
			}
		}
		if server == "" {
			server = daemonconfig.DefaultDashboardURL
		}
	}
	u, err := url.Parse(server)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", nil, errors.New("server must be an http(s) URL or unix:///path without credentials, query or fragment")
	}
	if u.Scheme == "unix" && u.Host == "" && filepath.IsAbs(u.Path) {
		client := *c.client
		client.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
		}}
		return "http://startship", &client, nil
	}
	if u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", nil, errors.New("server must be an http(s) URL or unix:///path")
	}
	return strings.TrimRight(server, "/"), c.client, nil
}

func (c *cli) save() error {
	if c.pathErr != nil {
		return c.pathErr
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(c.path), ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(c.config); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), c.path)
}

type apiStatusError struct {
	code    int
	message string
}

func (e apiStatusError) Error() string { return e.message }

func (c *cli) request(method, path string, body any) (result any, requestErr error) {
	defer func() {
		if requestErr != nil && c.socketPermissionDenied {
			requestErr = fmt.Errorf("%w; run as root or join the startship group (usermod -aG startship $USER), or startship login", requestErr)
		}
	}()
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	resp, err := c.doAPI(method, path, b)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&result)
	if resp.StatusCode >= 300 {
		if m, ok := result.(map[string]any); ok {
			if msg, ok := m["error"].(string); ok {
				return nil, apiStatusError{resp.StatusCode, fmt.Sprintf("%s: %s", resp.Status, msg)}
			}
		}
		return nil, apiStatusError{resp.StatusCode, "API: " + resp.Status}
	}
	if err != nil {
		return nil, fmt.Errorf("invalid API response: %w", err)
	}
	if err := c.readCredentials(resp); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *cli) doAPI(method, path string, body []byte) (*http.Response, error) {
	return c.doAPIReader(method, path, bytes.NewReader(body), "application/json")
}

func (c *cli) doAPIReader(method, path string, body io.ReadSeeker, contentType string) (*http.Response, error) {
	server, client, err := c.transport()
	if err != nil {
		return nil, err
	}
	if contentType != "application/json" {
		copy := *client
		copy.Timeout = 5 * time.Minute
		client = &copy
	}
	send := func() (*http.Response, error) {
		var payload io.Reader
		if body != nil {
			if _, err := body.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			payload = struct{ io.Reader }{body}
			if _, ok := body.(*bytes.Reader); ok {
				payload = body
			}
		}
		r, err := http.NewRequest(method, server+"/api/"+path, payload)
		if err != nil {
			return nil, err
		}
		r.Header.Set("User-Agent", "Startship-CLI/"+version.Version)
		r.Header.Set("Content-Type", contentType)
		if strings.HasPrefix(c.Token, "sst_") {
			r.Header.Set("Authorization", "Bearer "+c.Token)
		} else if c.Token != "" && path != "refresh" {
			r.AddCookie(&http.Cookie{Name: "startship_session", Value: c.Token})
		}
		if c.Refresh != "" && (path == "refresh" || path == "logout" || path == "totp" || strings.HasPrefix(path, "totp/")) {
			r.AddCookie(&http.Cookie{Name: "startship_refresh", Value: c.Refresh})
		}
		return client.Do(r)
	}
	resp, err := send()
	if err != nil || resp.StatusCode != http.StatusUnauthorized || c.Refresh == "" || path == "login" || path == "logout" || path == "refresh" || path == "totp" || strings.HasPrefix(path, "totp/") {
		return resp, err
	}
	resp.Body.Close()
	if err = c.renewAccess(); err != nil {
		return nil, err
	}
	return send()
}

func (c *cli) renewAccess() error {
	if c.Refresh == "" {
		return errors.New("session expired; run startship login again")
	}
	_, err := c.request("POST", "refresh", nil)
	if err != nil {
		return fmt.Errorf("renew access (sign in again if the session was ended): %w", err)
	}
	return nil
}

func (c *cli) readCredentials(resp *http.Response) error {
	changed := false
	for _, cookie := range resp.Cookies() {
		value := cookie.Value
		if cookie.MaxAge < 0 {
			value = ""
		}
		switch cookie.Name {
		case "startship_session":
			c.Token, changed = value, true
		case "startship_refresh":
			c.Refresh, changed = value, true
		}
	}
	if changed {
		return c.save()
	}
	return nil
}

func (c *cli) prompt(label string, secret bool) (string, error) {
	fmt.Fprint(c.out, label+": ")
	if secret {
		cmd := exec.Command("stty", "-echo")
		cmd.Stdin = os.Stdin
		if cmd.Run() == nil {
			defer func() { cmd := exec.Command("stty", "echo"); cmd.Stdin = os.Stdin; _ = cmd.Run(); fmt.Fprintln(c.out) }()
		}
	}
	s, err := c.in.ReadString('\n')
	if err == io.EOF && s != "" {
		err = nil
	}
	return strings.TrimRight(s, "\r\n"), err
}

func (c *cli) resolve(kind, value string) (string, error) {
	v, err := c.request("GET", kind, nil)
	if err != nil {
		return "", err
	}
	rows, ok := v.([]any)
	if !ok {
		return "", errors.New("expected API list")
	}
	id := ""
	for _, row := range rows {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		if m["id"] == value {
			return value, nil
		}
		nameKey := "name"
		if kind == "users" {
			nameKey = "username"
		}
		if m[nameKey] == value {
			if id != "" {
				return "", fmt.Errorf("ambiguous %s name %q; use an ID", kind, value)
			}
			id, _ = m["id"].(string)
		}
	}
	if id == "" {
		return "", fmt.Errorf("%s %q not found", kind, value)
	}
	return id, nil
}

func (c *cli) print(v any) error {
	if c.raw {
		e := json.NewEncoder(c.out)
		e.SetIndent("", "  ")
		return e.Encode(v)
	}
	if rows, ok := v.([]any); ok {
		return c.printRecords(rows, "id", "name", "status", "host")
	}
	if m, ok := v.(map[string]any); ok {
		return c.printObject(m)
	}
	return json.NewEncoder(c.out).Encode(v)
}
func field(m map[string]any, k string) string { s, _ := m[k].(string); return s }

const usage = `Usage: startship [--json] [--no-color] COMMAND

Global options
  --json                         Print API responses as JSON (place before logs).
  --no-color                     Disable terminal colors.
  help                           Show this command reference.

Auth & Account
  login [SERVER]                 prompt for username and password
  logout | whoami | passwd       session and account management
  totp [status | enroll [--yes] | verify | disable]  manage your HTTP session's authenticator
  account update [USERNAME] [--display-name NAME] [--email EMAIL]
  account sessions | account revoke SESSION
  account activity [--follow]    your recent actions
  account tokens                 personal access tokens for the API, CLI and MCP
  account token create NAME [--workspaces W1,W2 | --all] [--admin]
                    [--expires DAYS] [--no-api] [--no-mcp]
  account token revoke TOKEN_ID

Workspaces & Projects
  activity workspace|project TARGET [--follow]
  workspaces list|get ID|create NAME|rename ID NAME|delete ID
  transfer plan KIND ID | transfer copy|move KIND ID DESTINATION [--only | --include KIND:ID ...] [--detach-routes]
                                 kind: projects, apps, services, volumes
                                 includes all linked resources by default
  blueprint export (--workspace ID | --project ID) [--output startship.yaml]
  blueprint validate|apply --workspace ID [--file startship.yaml] [--prefix TEXT]
                           [--conflict fail|skip|rename] [--secret KEY=VALUE ...] [--secrets-file FILE]
  blueprint sync --workspace ID [--file startship.yaml] [--prefix TEXT] [--dry-run]
                 [--secret KEY=VALUE ...] [--secrets-file FILE]
  gitops status|enable|disable|sync --workspace ID
  gitops set --workspace ID (--repo URL | --integration ID --repository ID)
             [--branch main] [--path startship.yaml] [--interval 300] [--mode detect|apply] [--enabled]
  projects list [WORKSPACE] | projects get ID|create NAME WORKSPACE|delete ID
  projects update ID JSON        project settings (same fields as API)
  projects icon ID [default|symbol TEXT|favicon [CONTAINER_ID]|refresh]
  projects sleep ID | projects wake ID
  projects update ID --previews on|off
  previews PROJECT | previews remove PROJECT PREVIEW_ID
  projects update ID '{"sleep_after":10}'  sleep after idle minutes (0 = off)
  projects source ID JSON        git_url, branch, git_token, build defaults
  projects source ID --zip FILE  replace the source with a ZIP archive
  projects source ID             show the project's source and whether it is available
  projects source external-config ID
                                 preview external configuration on the production source
  projects source repos ID --integration INTEGRATION
                                 repositories the workspace integration can deploy
  projects source ID --github INTEGRATION --repo OWNER/NAME|ID [--branch BRANCH]
                                 deploy from a workspace GitHub integration
  integrations list WORKSPACE    workspace GitHub integrations and their status
  integrations github connect WORKSPACE [--no-wait] [--timeout 10m]
                                 open the GitHub App install link and wait for it
  integrations github refresh WORKSPACE INTEGRATION
  integrations github disconnect WORKSPACE INTEGRATION [--yes]
  projects create NAME WORKSPACE --zip FILE
  projects env get ID | projects env set ID KEY=VALUE...
  environments PROJECT
  env-groups list WORKSPACE
  env-groups create WORKSPACE NAME
  env-groups get|delete WORKSPACE GROUP
  env-groups rename WORKSPACE GROUP NAME
  env-groups set WORKSPACE GROUP KEY VALUE
  env-groups unset WORKSPACE GROUP KEY
  env-groups import WORKSPACE GROUP FILE|-
  env-groups link|unlink WORKSPACE GROUP PROJECT ENVIRONMENT
  env diff PROJECT SOURCE TARGET [--sync-missing]
  environment create PROJECT JSON | environment update PROJECT ENVIRONMENT JSON
  environment archive PROJECT ENVIRONMENT | environment inputs PROJECT ENVIRONMENT [JSON]
  environment access PROJECT ENVIRONMENT [JSON]
  environment secrets|set-secret|revoke-secret PROJECT ENVIRONMENT [NAME]
  environment bindings|bind|unbind PROJECT ENVIRONMENT [JSON|BINDING_ID]

Deployments & Logs
  deploy PROJECT [--environment NAME|ID] [--wait] [--no-cache]
  redeploy PROJECT [RELEASE] [--wait]
  deployments list [PROJECT] | deployments get RELEASE
  deployments slowdown RELEASE   inspect the stage timing comparison
  canary status|start|configure|set-weight|promote|abort PROJECT [--environment ENV]
    --weight 0..100 --sticky[=false] --header-override[=false] --source RELEASE
    --max-5xx PERCENT --min-requests COUNT | --no-guardrail
  maintenance status PROJECT [--environment NAME|ID]
  maintenance on PROJECT [--environment NAME|ID] [--headline TEXT] [--message TEXT]
                 [--retry-after SECONDS] [--eta TEXT] [--bypass-cidr CIDR,...] [--bypass-token TOKEN]
                 [--pause-cron|--no-pause-cron] [--stop-containers|--no-stop-containers]
  maintenance off PROJECT [--environment NAME|ID]
  limits get PROJECT [--environment NAME|ID]
  limits set PROJECT [--environment NAME|ID] [--memory 512m|1g] [--cpus CORES] [--pids COUNT]
  limits clear PROJECT [--environment NAME|ID] [--memory] [--cpus] [--pids]   no field clears all
  requests [list] PROJECT [--environment NAME|ID] [--method M] [--status 404|5xx] [--path TEXT]
                 [--limit N] [--follow]   in-memory, redacted request inspector
  requests show|curl|replay PROJECT REQUEST_ID [--environment NAME|ID]
  requests capture PROJECT on|off [--bodies|--no-bodies] [--environment NAME|ID]
  requests clear PROJECT [--environment NAME|ID]
  rollback PROJECT ENVIRONMENT RELEASE --confirm-compatibility [--wait]
  promote PROJECT --from ENVIRONMENT --to ENVIRONMENT --release RELEASE --confirm [--rebuild-if-incompatible] [--wait]
  config sync PROJECT --from ENVIRONMENT --to ENVIRONMENT [--apply SOURCE_VERSION TARGET_VERSION]
  hooks get|set PROJECT ENVIRONMENT [JSON|-]
  hooks runs PROJECT ENVIRONMENT RELEASE
  hooks tail PROJECT ENVIRONMENT RELEASE RUN [--wait]
  hooks retry PROJECT ENVIRONMENT RELEASE RUN --confirm
  hooks resolve PROJECT ENVIRONMENT RELEASE RUN abandon|attest_completed --confirm
  projects strategy PROJECT [JSON] | compose validate PROJECT [JSON]
  deployments PROJECT [--environment NAME|ID] [--cursor CURSOR]
  logs PROJECT | logs --container CONTAINER [--follow] | logs --deployment RELEASE
  logs ... [--grep PATTERN [--regex]] [--level error|warn|info|debug] [--json]
                                 filter lines (case-insensitive); --level matches
                                 JSON level/severity/lvl or plain-text prefixes;
                                 --json after logs keeps only JSON lines (JSONL)
  containers list [PROJECT] | containers get ID
  traffic PROJECT | detect JSON
  uptime PROJECT [enable|disable] project health history and incidents
  cron list PROJECT              list scheduled jobs for a project
  cron create PROJECT --name NAME --schedule EXPR --command CMD [--container ID] [--timezone TZ] [--timeout SEC] [--disable]
  cron update PROJECT JOB [--name NAME] [--schedule EXPR] [--command CMD] [--container ID] [--timezone TZ] [--timeout SEC] [--enable|--disable]
  cron enable|disable|delete|run PROJECT JOB
  cron runs PROJECT JOB [--limit N]
  cron logs PROJECT RUN_ID       inspect stdout/stderr logs for a scheduled job run
  build-bot list WORKSPACE
  build-bot create WORKSPACE CONFIG.json
  build-bot update WORKSPACE PROJECT CONFIG.json
  build-bot show|delete|runs|artifacts WORKSPACE PROJECT
  build-bot trigger WORKSPACE PROJECT [--branch REF | --tag TAG] [--version VERSION]
  build-bot logs WORKSPACE PROJECT RUN
  build-bot download WORKSPACE PROJECT VERSION ARTIFACT OUTPUT

Apps & Services
  catalog [refresh [WORKSPACE]]   service engines, versions and ports
  apps recipes [list|show RECIPE|refresh [WORKSPACE]]
  apps ls WORKSPACE | apps show WORKSPACE APP
  apps install WORKSPACE RECIPE NAME [--config JSON] [--ports JSON]
  apps start|stop|restart|update WORKSPACE APP
  apps delete WORKSPACE APP [--purge]
  apps config get WORKSPACE APP [--file ID]
  apps config set WORKSPACE APP [--config JSON] [--ports JSON] [--file ID --restart]
  apps domains list WORKSPACE APP
  apps domains add WORKSPACE APP ENDPOINT HOST [--certificate ID] [--force-https]
  apps domains rm WORKSPACE APP HOST
  services [list] WORKSPACE
  services create WORKSPACE ENGINE NAME [--version V] [--set KEY=VALUE]... [--port N] [--volume ID] [--node NODE_ID]
  services show ID | services patch ID [--version V] [--set KEY=VALUE]... [--port N]
  services start|stop|restart ID | services logs ID [--tail N]
  services delete ID [--delete-volume]  keeps data by default
  connections [list] WORKSPACE
  connections create WORKSPACE FROM TO ALIAS   FROM/TO: project:REF, app:ID or service:ID; FROM reaches TO as ALIAS
  connections delete ID
  networks [list] WORKSPACE | networks create WORKSPACE NAME | networks rename ID NAME | networks delete ID
  networks join ID MEMBER | networks leave ID MEMBER   MEMBER: project:REF, app:ID or service:ID
  volumes [list] WORKSPACE
  volumes create WORKSPACE NAME [--project P --mount /path]
  volumes attach ID PROJECT /path | volumes detach ID | volumes delete ID
  files ls|cat|get|put|rm|mkdir|mv|edit|zip|unzip TARGET [PATH ...]
                                 TARGET: volume:ID, container:ID, app:WS/ID/CONTAINER
  exec TARGET [-- COMMAND ARGS...]   TARGET: container:ID, app:WS/ID/CONTAINER, service:ID
  backups [list] WORKSPACE [--service ID]
  backups destinations WORKSPACE | backups destination-test|destination-delete WORKSPACE ID
  backups destination-add WORKSPACE NAME --local PATH
  backups destination-add WORKSPACE NAME --s3 ENDPOINT --bucket B [--region R] [--prefix P] [--path-style] [--iam]
                                 keys come from STARTSHIP_S3_ACCESS_KEY_ID and STARTSHIP_S3_SECRET_ACCESS_KEY
  backups create WORKSPACE SERVICE [--destination ID]
  backups policy WORKSPACE SERVICE [--destination ID] [--schedule CRON] [--timezone TZ] [--keep N] [--keep-days N] [--consistency paused|stopped] [--off]
  backups verify|pin|unpin|delete WORKSPACE ID | backups download WORKSPACE ID [--output FILE]
  backups import WORKSPACE DESTINATION   catalog manifests already stored in a destination (fresh host recovery)
  backups restore WORKSPACE ID --service ID   restores into a new volume; the old one is kept until confirmed
  backups restores WORKSPACE | backups restore-confirm|restore-rollback WORKSPACE RESTORE
  backups inspect FILE|DIR | backups unpack FILE|DIR TARGET_DIR   offline, no server needed

Networking & Domains
  routing list PROJECT [--environment ENV]
  routing add-redirect PROJECT --path PATH --target TARGET [--match exact|prefix|wildcard] [--status 302] [--preserve-query]
  routing add-rewrite PROJECT --path PATH --target TARGET [--match exact|prefix|wildcard]
  routing add-header PROJECT --path PATH --name NAME [--action set|append|remove] [--value VALUE]
  routing remove PROJECT --index INDEX
  routing test PROJECT --path PATH [--method GET]
                                 All routing commands accept --environment ENV and --json.
  routes list [PROJECT] | routes add PROJECT CONTAINER HOST [PATH] | routes rm ID
  routes update ID JSON          edit an existing route
  routes eligible PROJECT [--environment ID]
  routes list|add PROJECT ... [--environment ID]
  routes get|update|rm PROJECT ID ... --environment ID
  domains list WORKSPACE
  domains add WORKSPACE DOMAIN [--subdomains]
  domains policy WORKSPACE DOMAIN apex|descendants all|selected|restricted|off [--detach]
  domains grants list WORKSPACE DOMAIN
  domains grants add WORKSPACE DOMAIN COVERAGE PROJECT zone|host|wildcard|namespace [PATTERN] [--environment ID]
  domains grants remove WORKSPACE DOMAIN GRANT [--detach]
  domains rm WORKSPACE DOMAIN [--detach]
  firewall show WS | firewall export WS | firewall apply WS FILE.json
  firewall mode WS off|monitor|enforce
  firewall managed WS RULE on|off [--action block|allow|log|ban]
  firewall limits WS [--rate N/DUR] [--rate-action block|ban] [--ban DUR]
    [--concurrent N] [--max-body SIZE] [--max-url SIZE]
  firewall rules list WS
  firewall rules add WS --name NAME --when 'FIELD OP VALUE' [--when ...]
    [--any] --action block|allow|log|rate_limit|ban [--rate N/DUR] [--ban DUR]
                                 'in' values are comma-separated; rate is per IP
  firewall rules rm|enable|disable WS RULE
  firewall rules move WS RULE POS positions are 1-based
  firewall lists list WS | firewall lists add WS NAME [--kind block|allow]
  firewall lists rm WS LIST
  firewall lists entry add WS LIST VALUE [--for DUR]
  firewall lists entry rm WS LIST VALUE
  network status | network list
  network block VALUE [--for DUR] [--router-only] [--note TEXT]
  network unblock ID|VALUE       IP, CIDR or ISO-2 country; platform permission
  firewall ban WS IP [--for DUR] | firewall unban WS IP
  firewall events WS [--follow]   live snapshots over HTTP(S) or Unix socket
                                 --json --follow prints new events as NDJSON
                                 durations: 30s/15m/1h/7d; sizes: 10MB/512KB
  workspaces domains ...         alias for domains; quote wildcard names
  interfaces                     list host network interfaces available for listening
  dashboard [show]               show active dashboard listeners, HTTPS domain, and trusted proxies
  dashboard set [--listen ADDR[,ADDR]] [--interface IFACE[,IFACE]|any] [--port PORT]
                [--domain HOST] [--trusted-proxies CIDR[,CIDR]] [--public-url ORIGIN]
  router [show]                  show active router settings and startup overrides
  router set [--http ADDR[,ADDR]] [--https ADDR[,ADDR]] [--interface IFACE[,IFACE]|any] [--http-port PORT] [--https-port PORT]
  router disable | router enable  apply and save changes without a restart (Platform Admin)
  status-page show WORKSPACE
  status-page set WORKSPACE [--slug SLUG] [--title TITLE] [--projects ID,NAME,...] [--enable|--disable]

Access & Security
  users list|create USER|rename USER NAME|reset-password USER|delete USER
  roles list|get ROLE|create NAME|edit ROLE|delete ROLE
    --clone-of ROLE (create only) --name NAME (edit) --color HEX --icon ICON
    --perm p,...                  repeatable; replaces permissions; '' clears
  permissions                    permission catalog and role icons
  grant USER ROLE [--workspace W | --project P]
  revoke USER ROLE [--workspace W | --project P]
  assignments list [--user U] [--workspace W | --project P]
  members WORKSPACE | workspaces members WORKSPACE
  overrides list workspace|project TARGET
  overrides set workspace|project TARGET --role R|--user U [--allow p,...] [--deny p,...]
                                 empty allow/deny clears the override
  effective [USER] [--workspace W | --project P]
  audit [--workspace W]
  protection status PROJECT [--environment NAME|ID | --previews]
  protection set PROJECT JSON|- [--environment NAME|ID | --previews]

System & Config
  config [--config PATH] path|show|get KEY|set KEY VALUE...|unset KEY
                                 edit daemon TOML, not saved login settings
  setup|init [--non-interactive] [--mode solo|team] [--exposure loopback|tunnel|vpn|proxy|domain]
                                 onboarding wizard: panel access, Git and domain policies (setup --help)
  version
  notifications list|log WORKSPACE
  notifications add WORKSPACE --name NAME --kind discord|slack|webhook --url URL [--events EVENT,...] [--enable]
  notifications update WORKSPACE CHANNEL_ID [--name NAME] [--kind KIND] [--url URL] [--events EVENT,...] [--enable|--disable]
  notifications remove|test WORKSPACE CHANNEL_ID
  system telemetry               stream host and Docker telemetry (Platform Admin)
  system policies [show]         show platform Git source and domain security policies (Platform Admin)
  system policies totp-impact    preview two-factor enforcement impact (Platform Admin)
  system policies set [--allow-local-git BOOL] [--allow-private-git BOOL]
                      [--require-dns-verification BOOL] [--restrict-project-domains BOOL]
                      [--admin-domain-bypass BOOL]
  system prune [--yes]           prune dangling images and unused build cache (Platform Admin)
  nodes list|show|add|enroll|listener|update|drain|revoke|delete|upgrade
  placement options|environment|service
  github app [test]              show or test the instance GitHub App (Platform Admin)
  github app set --app-id ID --slug SLUG --client-id ID --private-key-file FILE
                 --webhook-secret-file FILE [--client-secret-file FILE]
  migrate detect [--platform P]  detect Openship, Dokploy, and Coolify installations (Platform Admin)
  migrate import PLATFORM (--all | --project ID[:NAME]...) (--workspace WS | --create-workspace NAME) [options]
  migrate jobs [JOB_ID]          list or inspect competitor migration jobs (Platform Admin)
  update check                   CLI, daemon and latest release versions
  update [VERSION]               install the latest (or VERSION) CLI and daemon
                                 beside this binary and restart startshipd (root)
  update daemon [VERSION]        ask the connected daemon to update itself
                                 (Platform Admin; needs the installer's updater)

Notes
Names or IDs accepted for workspaces/projects/containers. JSON objects may be
passed as '-' to read stdin. STARTSHIP_SERVER and STARTSHIP_TOKEN override config.
Without a saved server, the local admin socket needs no login (root/startship group).
STARTSHIP_SOCKET overrides /run/startship/startship.sock; unix:///path is also accepted.
If unavailable, uses ` + daemonconfig.DefaultDashboardURL + `. Use login URL for remote servers.
`

func (c *cli) printUsage() error {
	if !c.useColor() {
		_, err := io.WriteString(c.out, usage)
		return err
	}
	var out strings.Builder
	section := true
	for line := range strings.SplitSeq(strings.TrimSuffix(usage, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "Usage: "):
			line = tint("Usage:", bold, true) + " " + strings.TrimPrefix(line, "Usage: ")
		case strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   "):
			command, args, hasArgs := strings.Cut(line[2:], " ")
			line = "  " + tint(command, cyan, true)
			if hasArgs {
				line += " " + args
			}
		case section && line != "":
			line = tint(line, bold, true)
		}
		section = line == ""
		out.WriteString(line)
		out.WriteByte('\n')
	}
	_, err := io.WriteString(c.out, out.String())
	return err
}

func (c *cli) takeLeadingOutputFlags(args []string) []string {
	for len(args) > 0 {
		switch args[0] {
		case "--json":
			c.raw = true
		case "--no-color":
			c.noColor = true
		default:
			return args
		}
		args = args[1:]
	}
	return args
}

func isLocalConfig(args []string) bool {
	return len(args) > 0 && args[0] == "config" && (len(args) < 2 || args[1] != "sync")
}

func (c *cli) run(args []string) error {
	args = c.takeLeadingOutputFlags(args)
	if isLocalConfig(args) {
		return c.runConfig(args[1:])
	}
	if len(args) > 0 && args[0] == "exec" {
		return c.runExec(args[1:])
	}
	var a []string
	var filter logFilter
	wait, noCache := false, false
	for _, s := range args {
		switch s {
		case "--json":
			// After `logs`, --json is the structured-lines filter; before a command it requests API JSON.
			if len(a) > 0 && a[0] == "logs" {
				a = append(a, s)
			} else {
				c.raw = true
			}
		case "--no-color":
			c.noColor = true
		case "--wait":
			wait = true
		case "--no-cache":
			noCache = true
		default:
			a = append(a, s)
		}
	}
	if len(a) == 0 || a[0] == "help" || a[0] == "--help" {
		return c.printUsage()
	}
	cmd := a[0]
	a = a[1:]
	if cmd == "env-groups" {
		return c.runEnvGroups(a)
	}
	if cmd == "env" {
		return c.runEnvDiff(a)
	}
	if cmd == "environment" {
		return c.runEnvironmentWrite(a)
	}
	if cmd == "canary" {
		return c.runCanary(a)
	}
	if cmd == "routing" {
		return c.runRouting(a)
	}
	if cmd == "maintenance" {
		return c.runMaintenance(a)
	}
	if cmd == "limits" {
		return c.runLimits(a)
	}
	if cmd == "requests" {
		return c.runRequests(a)
	}
	if cmd == "protection" {
		return c.runProtection(a)
	}
	if cmd == "deployments" && len(a) > 1 && a[0] == "slowdown" {
		if len(a) != 2 || a[1] == "" {
			return errors.New("expected deployments slowdown RELEASE")
		}
		return c.runDeploymentSlowdown(a[1])
	}
	if cmd == "environments" || cmd == "deployments" && len(a) > 0 && a[0] != "list" && a[0] != "get" {
		return c.runEnvironmentReads(cmd, a)
	}
	if cmd == "transfer" {
		return c.runTransfer(a)
	}
	if cmd == "blueprint" {
		return c.runBlueprint(a)
	}
	if cmd == "gitops" {
		return c.runGitOps(a)
	}
	if cmd == "config" {
		if len(a) > 0 && a[0] == "sync" {
			return c.runConfigSync(a[1:])
		}
		return c.runConfig(a)
	}
	if cmd == "promote" {
		return c.runPromote(a, wait)
	}
	if cmd == "hooks" {
		return c.runHooks(a, wait)
	}
	if cmd == "update" {
		return c.runUpdate(a)
	}
	if cmd == "domains" {
		return c.runDomains(a)
	}
	if cmd == "routes" && (len(a) > 0 && a[0] == "eligible" || slices.Contains(a, "--environment")) {
		return c.runScopedRoutes(a)
	}
	if cmd == "firewall" {
		return c.runFirewall(a)
	}
	if cmd == "network" {
		return c.runNetwork(a)
	}
	if cmd == "setup" || cmd == "init" {
		return c.runSetup(a)
	}
	if cmd == "interfaces" {
		return c.runInterfaces(a)
	}
	if cmd == "dashboard" {
		return c.runDashboard(a)
	}
	if cmd == "router" {
		return c.runRouter(a)
	}
	if cmd == "system" {
		return c.runSystem(a)
	}
	if cmd == "policies" {
		return c.runSystemPolicies(a)
	}
	if cmd == "nodes" {
		return c.runNodes(a)
	}
	if cmd == "placement" {
		return c.runPlacement(a)
	}
	if cmd == "migrate" {
		return c.runMigrate(a)
	}
	if cmd == "catalog" {
		return c.runCatalog(a)
	}
	if cmd == "services" {
		return c.runServices(a)
	}
	if cmd == "connections" {
		return c.runConnections(a)
	}
	if cmd == "networks" {
		return c.runNetworks(a)
	}
	if cmd == "apps" {
		return c.runApps(a)
	}
	if cmd == "volumes" {
		return c.runVolumes(a)
	}
	if cmd == "files" {
		return c.runFiles(a)
	}
	if cmd == "backups" {
		return c.runBackups(a)
	}
	if cmd == "workspaces" && len(a) > 0 && a[0] == "domains" {
		return c.runDomains(a[1:])
	}
	if cmd == "account" {
		return c.runAccount(a)
	}
	if cmd == "github" {
		return c.runGitHub(a)
	}
	if cmd == "integrations" {
		return c.runIntegrations(a)
	}
	if cmd == "projects" && len(a) > 1 && a[0] == "source" && projectSourceCommand(a[1:]) {
		_, err := c.runProjectSource(a[1:])
		return err
	}
	if cmd == "projects" && len(a) > 0 && a[0] == "icon" {
		return c.runProjectIcon(a[1:])
	}
	if cmd == "activity" {
		return c.runActivity(a)
	}
	if handled, err := c.runAccess(cmd, a); handled {
		return err
	}
	method, path := "GET", ""
	var body any
	need := func(n int) error {
		if len(a) != n {
			return fmt.Errorf("invalid arguments; run startship help")
		}
		return nil
	}
	object := c.jsonObject
	switch cmd {
	case "compose":
		if len(a) < 2 || len(a) > 3 || a[0] != "validate" {
			return errors.New("expected compose validate PROJECT [JSON]")
		}
		id, err := c.resolve("projects", a[1])
		if err != nil {
			return err
		}
		method, path, body = "POST", "projects/"+url.PathEscape(id)+"/strategy/compose/validate", map[string]any{}
		if len(a) == 3 {
			body, err = object(a[2])
			if err != nil {
				return err
			}
		}
	case "rollback":
		if len(a) != 4 || a[3] != "--confirm-compatibility" {
			return errors.New("expected rollback PROJECT ENVIRONMENT RELEASE --confirm-compatibility")
		}
		env, err := c.environmentPath(a[0], a[1])
		if err != nil {
			return err
		}
		method, path, body = "POST", env+"/deployments/"+url.PathEscape(a[2])+"/rollback", map[string]bool{"confirm_compatibility": true}
	case "previews":
		remove := len(a) > 0 && (a[0] == "remove" || a[0] == "rm")
		if remove {
			a = a[1:]
		}
		if len(a) != 1 && !remove || remove && len(a) != 2 {
			return errors.New("use previews PROJECT or previews remove PROJECT PREVIEW_ID")
		}
		id, e := c.resolve("projects", a[0])
		if e != nil {
			return e
		}
		path = "projects/" + url.PathEscape(id) + "/previews"
		if remove {
			method = "DELETE"
			path += "/" + url.PathEscape(a[1])
		}
		if !remove {
			v, e := c.request("GET", path, nil)
			if e != nil {
				return e
			}
			if c.raw {
				return c.print(v)
			}
			rows, _ := v.([]any)
			cells := make([][]string, 0, len(rows))
			for _, row := range rows {
				m, _ := row.(map[string]any)
				addresses, _ := m["addresses"].([]any)
				parts := []string{}
				for _, address := range addresses {
					parts = append(parts, fmt.Sprint(address))
				}
				status := field(m, "status")
				if m["sleeping"] == true {
					status = "sleeping"
				}
				cells = append(cells, []string{field(m, "id"), field(m, "branch"), c.styleStatus(status), strings.Join(parts, ","), field(m, "commit")})
			}
			return c.printTable([]string{"ID", "BRANCH", "STATUS", "ADDRESS", "COMMIT"}, cells)
		}
	case "version":
		fmt.Fprintln(c.out, version.Version)
		return nil
	case "login":
		if len(a) > 1 {
			return need(1)
		}
		if len(a) == 1 {
			c.Server = a[0]
			c.Token, c.Refresh = "", ""
		}
		if c.Server == "" {
			c.Server = daemonconfig.DefaultDashboardURL
		}
		u, e := c.prompt("Username", false)
		if e != nil {
			return e
		}
		p, e := c.prompt("Password", true)
		if e != nil {
			return e
		}
		method, path, body = "POST", "login", map[string]string{"username": u, "password": p}
	case "logout":
		if e := need(0); e != nil {
			return e
		}
		if c.Server == "" {
			c.Token, c.Refresh = "", ""
			return c.save()
		}
		method, path = "POST", "logout"
	case "whoami":
		if e := need(0); e != nil {
			return e
		}
		path = "me"
	case "totp":
		return c.runTOTP(a)
	case "passwd":
		if e := need(0); e != nil {
			return e
		}
		p, e := c.prompt("Current password", true)
		if e != nil {
			return e
		}
		n, e := c.prompt("New password", true)
		if e != nil {
			return e
		}
		method, path, body = "PATCH", "me", map[string]string{"current_password": p, "new_password": n}
	case "uptime":
		return c.runUptime(a)
	case "cron":
		return c.runCron(a)
	case "build-bot":
		return c.runBuildBot(a)
	case "status-page":
		return c.runStatusPage(a)
	case "notifications":
		return c.runNotifications(a)
	case "metrics":
		return c.runMetrics(a)
	case "observability":
		return c.runObservability(a)
	case "deploy", "redeploy", "traffic", "logs":
		if cmd == "logs" {
			var e error
			if filter, a, e = splitLogFilter(a); e != nil {
				return e
			}
		}
		if len(a) == 0 {
			return errors.New("project or log target required")
		}
		if cmd == "logs" && slices.Contains(a, "--environment") {
			return c.runEnvironmentLogs(a, filter)
		}
		if cmd == "logs" && len(a) == 3 && a[0] == "--container" && a[2] == "--follow" {
			id, e := c.resolve("containers", a[1])
			if e != nil {
				return e
			}
			return c.followContainerLogs(id, filter)
		}
		if cmd == "deploy" && len(a) == 3 && a[1] == "--environment" {
			env, err := c.environmentPath(a[0], a[2])
			if err != nil {
				return err
			}
			method, path, body = "POST", env+"/deployments", map[string]bool{"no_cache": noCache}
		} else if cmd == "logs" && len(a) == 2 && (a[0] == "--container" || a[0] == "--deployment") {
			if a[0] == "--container" {
				id, e := c.resolve("containers", a[1])
				if e != nil {
					return e
				}
				path = "containers/" + url.PathEscape(id) + "/logs"
			} else {
				path = "releases/" + url.PathEscape(a[1])
			}
		} else {
			if len(a) > 1 && !(cmd == "redeploy" && len(a) == 2) {
				return errors.New("unexpected arguments")
			}
			id, e := c.resolve("projects", a[0])
			if e != nil {
				return e
			}
			path = "projects/" + url.PathEscape(id)
			switch cmd {
			case "traffic":
				path += "/traffic"
			case "logs":
				v, e := c.request("GET", "releases?project_id="+url.QueryEscape(id)+"&logs=false", nil)
				if e != nil {
					return e
				}
				rows, ok := v.([]any)
				if !ok {
					return errors.New("expected API list")
				}
				if len(rows) == 0 {
					return c.print(map[string]any{"log": "No project deployment yet."})
				}
				latest, _ := rows[0].(map[string]any)
				for _, row := range rows[1:] {
					m, _ := row.(map[string]any)
					if field(m, "created") > field(latest, "created") {
						latest = m
					}
				}
				path = "releases/" + url.PathEscape(field(latest, "id"))
			default:
				method = "POST"
				path += "/" + cmd
				m := map[string]any{"no_cache": noCache}
				if len(a) == 2 {
					m["deployment_id"] = a[1]
				}
				body = m
			}
		}
	case "detect":
		if e := need(1); e != nil {
			return e
		}
		m, e := object(a[0])
		if e != nil {
			return e
		}
		method, path, body = "POST", "detect", m
	case "workspaces", "projects", "containers", "deployments", "routes":
		if cmd == "projects" && len(a) > 0 && a[0] == "strategy" {
			if len(a) < 2 || len(a) > 3 {
				return errors.New("expected projects strategy PROJECT [JSON]")
			}
			id, err := c.resolve("projects", a[1])
			if err != nil {
				return err
			}
			path = "projects/" + url.PathEscape(id) + "/strategy"
			if len(a) == 3 {
				method = "PUT"
				body, err = object(a[2])
				if err != nil {
					return err
				}
			}
			break
		}
		kind := cmd
		if kind == "deployments" {
			kind = "releases"
		}
		if len(a) == 0 {
			a = []string{"list"}
		}
		op := a[0]
		a = a[1:]
		if kind == "projects" && op == "update" && len(a) == 3 && a[1] == "--previews" {
			if a[2] != "on" && a[2] != "off" {
				return errors.New("--previews expects on or off")
			}
			id, e := c.resolve(kind, a[0])
			if e != nil {
				return e
			}
			path, method, body = kind+"/"+url.PathEscape(id), "PATCH", map[string]any{"previews": a[2] == "on"}
			break
		}
		path = kind
		if op == "list" {
			if len(a) > 1 || (kind == "workspaces" && len(a) > 0) {
				return errors.New("unexpected list arguments")
			}
			if len(a) == 1 {
				parent, query := "projects", "project_id"
				if kind == "projects" {
					parent, query = "workspaces", "workspace_id"
				}
				id, e := c.resolve(parent, a[0])
				if e != nil {
					return e
				}
				path += "?" + query + "=" + url.QueryEscape(id)
			}
			break
		}
		if kind == "projects" && op == "env" {
			if len(a) < 2 {
				return errors.New("use projects env get ID or set ID KEY=VALUE...")
			}
			mode := a[0]
			id, e := c.resolve(kind, a[1])
			if e != nil {
				return e
			}
			path += "/" + url.PathEscape(id)
			if mode == "get" && len(a) == 2 {
				v, e := c.request("GET", path, nil)
				if e != nil {
					return e
				}
				m, _ := v.(map[string]any)
				env := m["env"]
				if env == nil {
					env = map[string]any{}
				}
				return c.print(env)
			}
			if mode != "set" {
				return errors.New("unknown env action")
			}
			env := map[string]string{}
			for _, s := range a[2:] {
				k, v, ok := strings.Cut(s, "=")
				if !ok || k == "" {
					return errors.New("expected KEY=VALUE")
				}
				env[k] = v
			}
			method, body = "PATCH", map[string]any{"env": env}
			break
		}
		if op == "create" && kind == "workspaces" {
			if e := need(1); e != nil {
				return e
			}
			method, body = "POST", map[string]string{"name": a[0]}
			break
		}
		if op == "create" && kind == "projects" {
			withZIP := len(a) == 4 && a[2] == "--zip"
			if len(a) != 2 && !withZIP {
				return errors.New("use projects create NAME WORKSPACE [--zip FILE]")
			}
			id, e := c.resolve("workspaces", a[1])
			if e != nil {
				return e
			}
			if withZIP {
				return c.uploadProjectSource("POST", path, a[3], map[string]string{"name": a[0], "workspace_id": id})
			}
			method, body = "POST", map[string]string{"name": a[0], "workspace_id": id}
			break
		}
		if op == "add" && kind == "routes" {
			if len(a) < 3 || len(a) > 4 {
				return errors.New("use routes add PROJECT CONTAINER HOST [PATH]")
			}
			p, e := c.resolve("projects", a[0])
			if e != nil {
				return e
			}
			id, e := c.resolve("containers", a[1])
			if e != nil {
				return e
			}
			prefix := "/"
			if len(a) == 4 {
				prefix = a[3]
			}
			method, body = "POST", map[string]string{"project_id": p, "container_id": id, "host": a[2], "path_prefix": prefix}
			break
		}
		if len(a) == 0 {
			return errors.New("ID required")
		}
		id := a[0]
		if kind == "projects" || kind == "workspaces" || kind == "containers" {
			var e error
			id, e = c.resolve(kind, id)
			if e != nil {
				return e
			}
		}
		path += "/" + url.PathEscape(id)
		switch {
		case kind == "projects" && (op == "sleep" || op == "wake"):
			if e := need(1); e != nil {
				return e
			}
			method, path = "POST", path+"/"+op
		case op == "get":
			if e := need(1); e != nil {
				return e
			}
		case (op == "delete" || op == "rm") && kind != "containers" && kind != "releases":
			if e := need(1); e != nil {
				return e
			}
			method = "DELETE"
		case op == "rename" && kind == "workspaces":
			if e := need(2); e != nil {
				return e
			}
			method, body = "PATCH", map[string]string{"name": a[1]}
		case (op == "update" && (kind == "projects" || kind == "routes")) || (op == "source" && kind == "projects"):
			if op == "source" && len(a) == 3 && a[1] == "--zip" {
				return c.uploadProjectSource("PATCH", path, a[2], map[string]string{})
			}
			if e := need(2); e != nil {
				return e
			}
			m, e := object(a[1])
			if e != nil {
				return e
			}
			method, body = "PATCH", m
		default:
			return errors.New("unsupported action; run startship help")
		}
	default:
		return fmt.Errorf("unknown command %q; run startship help", cmd)
	}
	v, err := c.request(method, path, body)
	if err != nil {
		return err
	}
	if cmd == "login" {
		account, _ := v.(map[string]any)
		switch field(account, "totp") {
		case "verify":
			if err := c.runTOTP([]string{"verify"}); err != nil {
				return err
			}
		case "enroll":
			if err := c.enrollTOTP(body.(map[string]string)["password"]); err != nil {
				return err
			}
		default:
			return c.print(v)
		}
		v, err = c.request("GET", "me", nil)
		if err != nil {
			return err
		}
	}
	if wait && (cmd == "deploy" || cmd == "redeploy" || cmd == "rollback") {
		return c.waitDeployment(v)
	}
	if cmd == "logs" && (filter.active || !c.raw) {
		m, _ := v.(map[string]any)
		if filter.active {
			return filter.write(c.out, field(m, "log"), "")
		}
		fmt.Fprintln(c.out, field(m, "log"))
		return nil
	}
	if rows, ok := v.([]any); cmd == "detect" && !c.raw && ok {
		return c.printDetectedPipelines(rows)
	}
	return c.print(v)
}

func (c *cli) printDetectedPipelines(rows []any) error {
	cells := make([][]string, 0, len(rows))
	for _, row := range rows {
		m, _ := row.(map[string]any)
		p, _ := m["pipeline"].(map[string]any)
		d, _ := p["deploy"].(map[string]any)
		runtime := "Container"
		if static, _ := d["static"].(bool); static {
			runtime = "Static"
			if artifact := field(d, "artifact"); artifact != "" {
				runtime += " (" + artifact + ")"
			}
		}
		cells = append(cells, []string{field(m, "root_dir"), field(m, "template"), runtime})
	}
	return c.printTable([]string{"ROOT", "TEMPLATE", "RUNTIME"}, cells)
}

func (c *cli) printError(stderr *os.File, err error) {
	color := c.colorAllowed() && term.IsTerminal(int(stderr.Fd()))
	fmt.Fprintln(stderr, tint("error:", red, color), err)
}

func Run() {
	c := &cli{in: bufio.NewReader(os.Stdin), out: os.Stdout, client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	args := c.takeLeadingOutputFlags(os.Args[1:])
	if isLocalConfig(args) {
		if err := c.runConfig(args[1:]); err != nil {
			c.printError(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	// Services such as startship-update.service run without $HOME; only commands that save login state need it.
	dir, err := os.UserConfigDir()
	if err == nil {
		c.path = filepath.Join(dir, "startship", "config.json")
		var b []byte
		if b, err = os.ReadFile(c.path); err == nil {
			err = json.Unmarshal(b, &c.config)
		}
	} else {
		c.pathErr, err = err, nil
	}
	if err != nil && !os.IsNotExist(err) {
		c.printError(os.Stderr, err)
		os.Exit(1)
	}
	if s := os.Getenv("STARTSHIP_SERVER"); s != "" && s != c.Server {
		c.Server, c.Token, c.Refresh = s, "", ""
	}
	if s := os.Getenv("STARTSHIP_TOKEN"); s != "" {
		c.Token, c.Refresh = s, ""
	}
	if err = c.run(args); err != nil {
		var status terminalExit
		if errors.As(err, &status) && status > 0 && status < 256 {
			os.Exit(int(status))
		}
		c.printError(os.Stderr, err)
		os.Exit(1)
	}
}
