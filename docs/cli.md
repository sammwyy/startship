# Startship CLI

Use `startship projects sleep ID` and `startship projects wake ID` to stop/start all containers in a project's active release. Enable idle sleep with `startship projects update ID '{"sleep_after":10}'` (minutes, 0 disables, maximum 10080). Sleep and wake require deploy permission; configuring idle sleep requires project settings permission.

The CLI talks to the daemon's dashboard API. It doesn't need Docker or direct access to the database. The systemd installer includes it; to build just the CLI from the checkout, run `go build -o startship ./cmd/startship`. Run `startship --help` for the full command list.

## Connect to a daemon

**On a systemd host**, root and trusted members of the `startship` group can use the Unix socket without an HTTP login:

```sh
sudo startship whoami
sudo startship workspaces list
```

The installer socket is `/run/startship/startship.sock`. Socket access grants Platform Admin privileges; do not give it to untrusted users. For a daemon run outside systemd, set `STARTSHIP_SOCKET` in the CLI to the same socket path used by the daemon. Use an HTTP session for account or password changes.

**From another machine**, use the dashboard's HTTPS URL. This example assumes `deploy.example.com` has been configured as the dashboard hostname:

```sh
startship login https://deploy.example.com
startship whoami
startship workspaces list
```

Login prompts for the username and password. Session settings are stored in `$XDG_CONFIG_HOME/startship/config.json` (or `~/.config/startship/config.json`). `STARTSHIP_SERVER` and `STARTSHIP_TOKEN` override saved server and credentials; `STARTSHIP_TOKEN` also accepts a personal access token (`sst_…`), sent as a Bearer token. Without a saved or explicit server, the CLI uses the local socket if accessible and otherwise falls back to `http://localhost:9000`. Run `startship logout` to end a saved session.

The CLI uses a saved refresh credential to renew its five-minute access credential. HTTP sessions last up to seven days unless revoked sooner. If the saved session is no longer valid, sign in again.

### Two-factor authentication

Set up an authenticator in **Account settings → Security** or run `startship totp enroll` from an HTTP session. Keep the setup key private. On future sign-ins, enter the six-digit code when prompted. A code cannot be reused: if you just enrolled or signed in on another device, wait for the next code.

Platform Admins can enforce two-factor authentication in **System settings → Policies**, or with `startship system policies set --require-totp true`. The policy defaults to off. Enabling it also gates existing sessions: users must verify or enroll before they regain access. `startship totp status`, `startship totp enroll`, and `startship totp verify` can continue a pending session; `startship totp disable` needs the password and a fresh code and is unavailable while enforcement is on.

Before enabling the global policy, run `startship system policies totp-impact` to see how many users still need to enroll, how many currently usable personal tokens would stop working, and how many of those have recorded use in the last seven days. This read-only command requires Platform Admin access and supports `--json`. Recent use does not identify which automations depend on the tokens. See the [HTTP API contract](api.md#preview-two-factor-enforcement).

The CLI asks you to confirm before enrollment or enabling the policy. Add `--yes` to skip that confirmation; enrollment still requires your password and an authenticator code.

Personal access tokens (including MCP tokens) cannot satisfy the authenticator prompt. Existing tokens are blocked while the platform requires two-factor authentication, or while their owner has an authenticator enabled. Use an HTTP login session instead. The trusted local administration socket is not an HTTP user session and can still manage system policy. Preserve the instance's data directory and master key when backing up the database so users can keep their existing authenticators.

See [Build Bot](build-bot.md#cli) for commands to configure CI projects, trigger builds, inspect logs, and download artifacts.

Use [`startship setup`](configuration.md#setup-wizard) to configure dashboard access and platform policies. Use [`startship gitops`](blueprints.md#continuous-gitops) to manage continuous workspace reconciliation.

## Account and activity

```sh
startship account update --display-name "Jane Doe" --email jane@example.com
startship passwd
startship account sessions
startship account revoke SESSION_ID
startship account activity
startship account tokens
startship account token create ci --workspaces prod,staging --expires 30 --no-mcp
startship account token create agent --all --admin --expires 0
startship account token revoke TOKEN_ID
startship activity workspace Team --follow
startship activity project website
```

Account activity includes the session that performed each action when known. Use `--follow` on any activity feed to receive new actions over the WebSocket, or add `--json` before the command for machine-readable output. Theme preference is local to the dashboard browser.

### Uptime and public status

`startship uptime PROJECT` shows the current state, 24-hour/7-day/30-day uptime, latest probe latency, and incidents. Add `enable` or `disable` to change the project opt-in. Uptime is the percentage of successful checks; sleeping and static projects are not probed. Two consecutive failures start an incident dated from the first failure. The next success resolves it.

`startship status-page show WORKSPACE` shows the workspace's publishing settings. For example:

```sh
startship status-page set "Team" --slug team-status --title "Team status" --projects "API,Website" --enable
```

Visitors can open `/status/team-status` on the dashboard origin without signing in. They see only the selected projects' public summaries as of page load. To unpublish, use `startship status-page set "Team" --disable`.

## Deploy a project

Replace `Team` with your workspace and the example Git URL with your repository. These examples use an existing workspace and create a new project:

```sh
startship projects create website Team
startship projects source website '{"git_url":"https://github.com/owner/repo","branch":"main"}'
startship deploy website --wait
startship --json deployments list website
startship logs website
startship containers list website
```

`startship logs website` shows the build log; use `startship logs --container CONTAINER_ID` for runtime output and add `--follow` to stream it live. Filter any `logs` command with `--grep PATTERN` (case-insensitive text; add `--regex` for a regular expression) and `--level error|warn|info|debug`, which reads JSON `level`/`severity`/`lvl` fields and common plain-text prefixes such as `[WARN]` or `ERROR:`. `--json` after `logs` keeps only structured JSON lines and prints them as JSONL, for example `startship logs --container web --follow --level error --json | jq .`. Use IDs when names are ambiguous. `startship --json` before a command requests the API response as JSON. `startship projects env set` replaces the whole environment, not just the named keys.

For a ZIP source, create a project with `startship projects create website Team --zip ./site.zip` or replace its source with `startship projects source website --zip ./site.zip`. Uploading does not deploy the project; run `startship deploy website --wait`. ZIP sources do not receive Git webhooks.

### Edge routing rules

Inspect or edit an environment's [edge routing rules](environments.md#edge-routing-rules):

```sh
startship routing list website --environment Staging
startship routing add-redirect website --environment Staging --path '/old/*' --target '/new/$1' --status 308 --preserve-query
startship routing test website --environment Staging --path '/old/page?from=docs'
```

Use `add-rewrite` or `add-header` for the other rule types. To remove a rule, pass its one-based index from `routing list` to `routing remove --index` for the same project and environment. The default environment is Production.

### Project icons

Set the icon from the project's overview or with the CLI:

```sh
startship projects icon website
startship projects icon website symbol "🌐"
startship projects icon website favicon
startship projects icon website favicon CONTAINER_ID
startship projects icon website refresh
startship projects icon website default
```

Favicon mode uses the first running production HTTP container with an icon
unless you select a specific container (find IDs with
`startship containers list website`). Startship reads the page's same-origin
icon links and falls back to `/favicon.ico`. It shows the default project
icon if none is available and caches a successful extraction until you change
the icon settings or refresh it. Refreshing does not wake sleeping projects.

### Deployment protection

```sh
startship protection status website --environment Staging
startship protection set website - --environment Staging < protection.json
startship protection set website '{"mode":"login"}' --previews
startship protection set website '{"mode":"off"}'
```

Without a scope flag the command targets Production. `set` accepts a JSON patch
with `mode` (`off`, `password`, or `login`), `password`, `bypass_token`, and
`public_paths` (an array of exact paths or prefixes ending in `/*`). Omit a
field to keep it unchanged or pass an empty `bypass_token` to remove it. For
passwords and bypass tokens, use standard input (`-`) rather than putting
secrets in command arguments. See [Deployment protection](environments.md#deployment-protection).

### Environments and deployment history

```sh
startship environments website
startship environment create website '{"name":"Staging","ref_kind":"branch","source_ref":"staging","limits":{"memory_mb":512,"cpus":1}}'
startship --json environment inputs website Staging
startship environment inputs website Staging '{"version":1,"build":{},"runtime":{"APP_MODE":"staging"}}'
startship environment set-secret website Staging DATABASE_PASSWORD < ./secret-value
startship deploy website --environment Staging --wait
startship rollback website Staging RELEASE_ID --confirm-compatibility --wait
startship deployments website
startship --json deployments website --environment 'preview/my-branch'
startship deployments slowdown RELEASE_ID
startship limits set website --environment Staging --memory 512m --cpus 1 --pids 256
```

Deployment history defaults to Production. Select another environment by name or ID, and pass `--cursor` with the returned cursor to read the next page. With `--json`, these commands return the same JSON as the [environment API](environments.md). Replace the example input version with the current version. Secret values are read as-is from standard input, including any trailing newline.

`deployments slowdown RELEASE_ID` shows the same stage timing comparison as the Deployments view. It reports the stage with the largest increase over its median, using three to five earlier successful runs in the same environment with matching deployment path and cache mode. It reports when timings or comparable runs are missing, and gives the line number if the stage heading is still in the retained logs. Use `--json` for the raw comparison (including the zero-based log line).

Use `limits get`, `limits set`, and `limits clear` to manage [environment resource limits](environments.md#resource-limits-and-oom-guard-prototype). Use `environment update` with the current version to edit target settings, `environment archive` to archive an inactive target, and `environment secrets` or `environment bindings` to inspect metadata. Use `environment bind website Staging '{"service_id":"SERVICE_ID","alias":"database","confirm_shared_credentials":true}'` to bind a workspace service.

Use `startship --json environment access website Staging` to read restrictions and their current version. Pass a JSON policy, or `-` to read it from standard input, to replace the restrictions.

### Docker Compose

```sh
startship --json projects strategy website
startship compose validate website '{"config":{"profiles":["jobs"],"ingress_service":"web","ingress_port":8080}}'
startship projects strategy website '{"version":1,"kind":"compose","config":{"profiles":["jobs"],"ingress_service":"web","ingress_port":8080}}'
startship deploy website --environment Staging --wait
```

Replace the example strategy version with the current version. Add `environment_id` to the validation request to validate a non-Production target. See [Compose support and rollback behavior](environments.md#docker-compose).

### GitHub repositories and webhook filters

GitHub access belongs to a workspace, not to the person who connected it. A
Platform Admin registers one GitHub App for the whole instance; each workspace
then connects its own App installations. Connected installations, project
sources and webhook deploys keep working after the person who connected them
leaves the workspace or is deleted.

```sh
# Platform Admin: register the instance GitHub App (secrets are read from files)
startship github app                      # Show registration, webhook and callback URLs
startship github app set '{"app_id":123,"slug":"my-startship","client_id":"Iv1.abc"}' \
  --private-key-file app.pem --webhook-secret-file webhook.txt --client-secret-file client.txt
startship github app test                 # Verify the App credentials against GitHub

# Workspace managers (integrations.manage)
startship integrations github connect acme   # Open the printed link and wait for the installation
startship integrations github list acme      # Status, account and repository access
startship integrations github refresh acme INTEGRATION
startship integrations github disconnect acme INTEGRATION --yes

# Project source (project.source)
startship projects source repos website      # Repositories available to the project's workspace
startship projects source website '{"github":{"integration_id":"INTEGRATION","repository_id":34,"repository":"my-org/website"},"branch":"main"}'
startship projects update website '{"webhook_filters":{"branches":["main","feature/**"],"include_paths":["src/**"],"exclude_paths":["src/docs/**"],"skip_markers":["[skip ci]","[ci skip]"]}}'
```

When a Platform Admin creates the App through the dashboard, Startship
automatically registers the [public webhook URL](configuration.md#public-github-webhooks-with-a-private-dashboard)
with GitHub as `/_public/webhooks/github/app`. If no separate URL is configured,
the App uses the dashboard’s existing `/api/webhooks/github/app` endpoint.
Startship verifies the signature, records the delivery once, and deploys only
projects whose source references an active integration in the same workspace,
at the exact pushed commit. Each clone uses a short-lived token scoped to one
repository with read-only contents access.

To connect an organization installation, the GitHub App must have read access
to the organization's **Members** permission so Startship can verify that the
signed-in GitHub user is an owner. For an existing App that lacks this
permission, an App administrator must add it and the organization must accept
the update on GitHub. If the App is already installed, open **Configure** on
GitHub to find the number after `/installations/` in the URL, then use
**Connect existing installation** in the workspace's **Integrations** view.

Disconnecting an integration stops its webhooks and future source fetches; it
doesn't uninstall the App on GitHub. Projects whose repository is no longer
reachable fail new deploys with `source_unavailable` and keep their release
history, so existing artifacts can still be rolled back or promoted. Switch to a
manual source with `projects source ID` and a JSON object containing
`"github":null` and a `git_url`.

## Common operations

| Task | Command |
| --- | --- |
| Inspect project routes | `startship routes list website` |
| Inspect allowed workspace domains | `startship domains list Team` |
| Set independent apex or descendant access | `startship domains policy Team example.com descendants restricted` |
| List assignments | `startship domains grants list Team example.com` |
| Delegate one hostname to a project | `startship domains grants add Team example.com descendants website host www.example.com` |
| Inspect an environment’s eligible hostnames | `startship routes eligible website --environment ENV_ID` |
| Bind an environment route | `startship routes add website CONTAINER www.example.com / --environment ENV_ID` |
| Browse the service catalog | `startship catalog` |
| List services, volumes, and backups | `startship services list Team`, `startship volumes list Team`, `startship backups list Team` |
| View project connections | `startship services connections website` |
| Inspect workspace members and audit history | `startship members Team`, `startship audit --workspace Team` |
| Read the daemon's TOML configuration file | `startship config show` (does not include overrides from flags or environment) |
| Check release versions | `startship update check` |

See the [installation guide](../INSTALL.md#upgrade) for updates, and [Firewall and WAF](firewall.md#cli) for firewall commands.

New coverage is restricted. An `all` policy allows every project in the workspace;
`selected` requires a `zone` assignment; `restricted` requires a `host`,
`wildcard`, or `namespace` assignment. A wildcard such as `*.apps.example.com`
matches one label, while a namespace matches strict descendants at any depth.
The closest covering zone decides, with no fallback to a broader zone.
Use `--environment ENV_ID` when adding an assignment to limit it to one environment.
An environment that claims a hostname owns all paths on that hostname until
its last route is detached. Use `domains grants remove Team example.com GRANT_ID`
to revoke an assignment, adding `--detach` only to accept the affected routes
being removed. A project copy does not copy claims or assignments; use
`--detach-routes` to explicitly detach public routes when moving a project.
