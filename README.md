<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/sammwyy/startship-branding/main/assets/svg/logo-brand.svg">
    <img src="https://raw.githubusercontent.com/sammwyy/startship-branding/main/assets/svg/logo-on-light.svg" width="260" alt="Startship">
  </picture>
</h1>

<p align="center"><strong>Deploy from Git or ZIP. Run it on your own server.</strong></p>

<p align="center">
  <a href="https://startship.sh/">Startship website</a> ·
  <a href="https://docs.startship.sh/">Startship documentation</a> ·
  <a href="https://github.com/sponsors/sammwyy">Sponsor Startship</a>
</p>

<p align="center">
  <a href="https://github.com/sammwyy/startship/releases/latest"><img src="https://img.shields.io/github/v/release/sammwyy/startship" alt="Latest release"></a>
  <a href="https://github.com/sammwyy/startship/actions/workflows/ci.yml"><img src="https://github.com/sammwyy/startship/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache%202.0-blue.svg" alt="License: Apache 2.0"></a>
</p>

Startship is a self-hosted deployment platform for web apps, APIs, and static sites. Connect a Git repository or upload a ZIP, build and deploy it on your own Docker host, and serve it on your domain with HTTPS. Run databases and self-hosted apps alongside your projects, and manage deployments, data, and access from the dashboard or CLI.

**On this page:** [Quick start](#quick-start) · [Features](#what-you-can-do) · [CLI](#cli) · [Self-hosted apps](#self-hosted-apps) · [Architecture](#how-it-fits-together) · [Documentation](#documentation)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/dashboard.png">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/dashboard-light.png">
  <img src="docs/assets/dashboard.png" alt="Startship workspace dashboard showing projects, running containers, and recent deployment activity">
</picture>

## Quick start

Use the systemd installer on a Linux amd64 or arm64 server with Git, curl, and a running Docker Engine with Buildx. The daemon has Docker access and runs code from repositories you deploy, so use a server you control and give access only to trusted users. [Review the installer](install.sh) before running it as root.

```sh
curl -fsSL https://raw.githubusercontent.com/sammwyy/startship/main/install.sh -o install.sh && sudo sh install.sh
```

On a first install from a terminal, the installer starts the `startship setup` wizard unless you specify a dashboard listener or domain or pass `--no-setup`. It detects Tailscale, Cloudflare Tunnel, WireGuard and public interfaces, recommends how to expose the dashboard, and sets Git source and domain policies. Use `--setup-mode solo|team` for unattended first-run setup, or `sudo startship setup` to change the answers later.

1. Find the temporary administrator credentials with `sudo journalctl -u startshipd`. Open `http://localhost:9000` on the host or through a private tunnel, sign in, and change the temporary password. Keep the dashboard listener private.
2. In a workspace, open **Projects → New project**. Enter a **Git** URL and branch or upload a **ZIP file**. If you've [connected GitHub](https://docs.startship.sh/start/first-deployment/#connect-a-github-account) using a dashboard URL reachable by GitHub over HTTPS, you can also pick a repository from your GitHub App installation. Review the stages under **Pipeline**.
3. Open **Deployments → Deploy** to start a release and follow its build output. Once it's ready, connect a hostname and path under **Domains** to serve it through the application router, not the dashboard listener.

See the [installation guide](https://docs.startship.sh/start/installation/) for [Docker Compose](https://docs.startship.sh/start/installation/#docker-compose), [source builds](https://docs.startship.sh/start/installation/#build-from-source), and remote access. The [first deployment guide](https://docs.startship.sh/start/first-deployment/) walks through routing, certificates, and services.

**Upgrading from before v0.24.0?** Startship now uses PostgreSQL and does not automatically migrate the old SQLite file. Follow the [upgrade instructions](https://docs.startship.sh/start/installation/#upgrade) before replacing your binaries.

## What you can do

### Deploy and serve

| Feature | What it does |
| --- | --- |
| **Git and ZIP sources** | Use a Git URL with an optional repository token, select a public or private repository through the [GitHub App connection](https://docs.startship.sh/start/first-deployment/#connect-a-github-account), or upload a ZIP. Replace ZIP sources manually; they don't receive Git webhooks. |
| **Build, test, and deploy** | Auto-detect application roots, pick a template, or customize pipeline stages. Build with Docker (including a source Dockerfile), Nixpacks, or Buildpacks (Linux amd64). Serve static artifacts directly, run an app in Docker, or deploy multiple detected components in one release. |
| **Docker Compose** | Deploy a [Compose project](https://docs.startship.sh/guides/environments/#docker-compose) with isolated resources per environment and route HTTP to a selected service. Requires the Docker Compose plugin. |
| **Environments and previews** | Keep independent release histories for Production, Staging, and other [persistent environments](https://docs.startship.sh/guides/environments/). Configure source refs, variables, versioned secrets, and access restrictions per target. Share variables with [Env Groups](https://docs.startship.sh/guides/environments/#workspace-env-groups-and-environment-diff) and compare environments before copying missing keys. Keep temporary branch previews separate. |
| **Release and roll back** | Configure TCP or HTTP readiness checks and keep the previous release serving if a build, test, or readiness check fails. Build without cache or redeploy a successful release from retained artifacts without rebuilding. |
| **Promotions, hooks, and canaries** | [Promote retained artifacts](https://docs.startship.sh/guides/environments/#promotion-and-configuration-sync) between compatible environments, configure [lifecycle hooks](https://docs.startship.sh/guides/environments/#deployment-lifecycle-hooks), and try [canary traffic splitting](https://docs.startship.sh/guides/environments/#canary-rollouts-prototype) with optional automatic rollback for supported local deployments. |
| **Automate deploys and previews** | Use the GitHub App's signed events or configure a signed GitHub webhook manually. Filter pushes by branch, changed paths, or skip markers. Deploy the configured branch and opt into preview releases for other branches, cleaned up on branch deletion or pull request closure. |
| **Route traffic with HTTPS** | Claim domains for a workspace, optionally including subdomains, and route by hostname and path. Issue Let's Encrypt certificates or upload your own when connecting a route, and optionally redirect HTTP to HTTPS. |
| **Edge routing rules** | Configure path redirects, rewrites, and response headers per environment. Preview the effect of saved rules with the [rule tester](https://docs.startship.sh/guides/environments/#edge-routing-rules). |
| **Deployment protection and maintenance** | Gate routed environments or previews with a password or Startship login. Put an environment into maintenance mode to serve an optional branded 503 page. |
| **Sleep idle projects** | Stop runtime containers after a configurable idle period and wake them on the next allowed request. You can also sleep and wake projects manually. |
| **Organize workloads** | Group resources in workspaces. Give projects a custom symbol or use a favicon from a running HTTP container. Move or copy projects, installed apps, services, and eligible volumes between workspaces. |

![Project Deployments view showing the release history and build output](docs/assets/deployments.png)

![Production environment showing runtime variables and versioned secrets](docs/assets/environment.png)

### Run services and apps

| Feature | What it does |
| --- | --- |
| **Managed services** | Run engines such as PostgreSQL, Redis, and S3-compatible SeaweedFS. Link projects, apps and services through **Connections** (one private network per link, internal DNS and env vars), or group them in workspace **Networks**. |
| **Volumes and backups** | Mount persistent volumes, including in project containers that run as non-root. Schedule [service backups](https://docs.startship.sh/guides/backups/) to S3-compatible storage or an allowed local directory, and import and restore them on a fresh host. |
| **Execution agents** | Place supported Dockerfile deployments and managed services on [optional Linux agents](https://docs.startship.sh/guides/agents/) while the control plane continues to handle routing and TLS. |
| **Portable blueprints and GitOps** | Export workspace configuration as [`startship.yaml`](https://docs.startship.sh/guides/blueprints/). Preview changes before importing or syncing, or use [continuous GitOps](https://docs.startship.sh/guides/blueprints/#continuous-gitops) to detect or apply changes from Git. Blueprints do not include secret values or workload data. |
| **App recipes** | Browse the **App marketplace** and install [self-hosted apps](#self-hosted-apps) such as Jellyfin, Gitea, Minecraft, or TeamSpeak. Each installation has its own Docker network, volumes, and configuration. Use built-in or remote catalogs for recipes and service engines. |
| **Migration** | Platform Admins can import selected resources from Openship, Dokploy, or Coolify installations on the same host without modifying the source. Supported data varies by source and can include projects, services, volumes, domains, and logs. |

### Monitor, secure, and operate

| Feature | What it does |
| --- | --- |
| **Live dashboard** | Follow build and test output in **Deployments**, container output in **Logs**, and routed requests in **Traffic**. Search the workspace **Map** to explore resource relationships, jump between resources with the command palette (**Ctrl+K** / **⌘K**), and choose your theme and accent color. |
| **Observability** | Explore [historical traffic and resource metrics](https://docs.startship.sh/guides/observability/), search and filter structured logs, inspect and replay eligible HTTP requests in **Requests**, and opt in to runtime log retention or OTLP export. |
| **Host telemetry and Docker cleanup** | Platform Admins can see host CPU, memory, and disk usage, Docker storage, and resource use by running Startship workloads under **System → General**. Prune eligible dangling images and build caches after confirming. |
| **Uptime and alerts** | Opt projects into uptime checks, publish selected projects on a workspace status page, and send deployment or uptime notifications to Slack, Discord, or an HTTP webhook. |
| **Traffic policies** | Monitor or block requests with workspace Firewall and WAF rules. Native Linux deployments can opt in to the host-wide network firewall. |
| **Listener interfaces** | Platform Admins can change the interface or port from the dashboard or CLI. Saved listener addresses take precedence over startup defaults. |
| **Roles and audit history** | Assign built-in or custom roles at workspace and project scope. Follow workspace and project activity and review the audit log. |
| **Account and sessions** | Edit your profile, review personal activity, and revoke individual sign-in sessions. |
| **Automation and MCP** | Use scoped personal access tokens with the API, CLI, or built-in [MCP server](https://docs.startship.sh/api/mcp/). MCP tools use the same permissions and audit trail as the API. |
| **Updates** | Systemd installs with the update helper can update the daemon from the dashboard or CLI. |

### Build without deploying

[Build Bot](https://docs.startship.sh/guides/build-bot/) runs repository or dashboard-defined build jobs in isolated Docker containers. Trigger jobs manually or from GitHub pushes and tags, publish immutable, versioned artifacts with checksums, and optionally attach artifacts to a GitHub Release.

## CLI

The installer includes `startship`. On the server, use the Unix socket as root or as a trusted member of the `startship` group. Socket access grants Platform Admin privileges.

```sh
sudo startship workspaces list
```

From another machine, use your configured dashboard HTTPS URL. Substitute your workspace name for `Team` and your project name for `website`:

```sh
startship login https://deploy.example.com
startship projects list Team
startship deploy website --wait
startship logs website
```

Run `startship --help` or see the [CLI guide](https://docs.startship.sh/cli/commands/) for more commands.

## File explorer

Select **Files** on a workspace or project volume, a deployed project container, or an installed App's container or persistent volume. Use the breadcrumbs to browse, drag in files to upload them, and open UTF-8 text files up to 5 MiB in the syntax-aware editor. Use **Format** for supported languages such as JSON and YAML and **Ctrl+S** (or **⌘S**) to save. Download files directly or folders as ZIP or TAR.GZ. Select files to compress them on the target, or extract ZIP, TAR, and TAR.GZ archives into a directory. Extraction does not replace existing top-level entries.

**Read files** and **Write files** are separate permissions. Project containers and attached project volumes use project permissions; container file access also respects the deployment environment's restrictions. Standalone workspace volumes and installed Apps use workspace permissions. Stopped and shell-less containers support browsing and copy-based changes, but not deletion or moving files. Changes to a container's writable layer disappear when it is replaced; put persistent configuration in a volume. Startship-managed service backup volumes use the dedicated Backups screen.

The same operations are available over the CLI's usual HTTPS or Unix-socket connection. Replace the sample identifiers with Startship IDs:

```sh
startship files ls volume:VOLUME_ID /
startship files put volume:VOLUME_ID ./settings.json /settings.json
startship files edit volume:VOLUME_ID /settings.json  # uses $EDITOR
startship files get container:CONTAINER_ID /config ./config.tar.gz
startship files ls app:WORKSPACE_ID/APP_ID/web /
startship files ls app-volume:WORKSPACE_ID/APP_ID/data /
startship files zip volume:VOLUME_ID /config.zip /settings.json
startship files unzip volume:VOLUME_ID /config.zip /restored
```

## Container terminal

Select **Terminal** beside **Files** on a running project or App container, or on a Service's detail page. Startship opens an interactive shell with Bash when available and falls back to sh. The **Open container terminals** permission (`containers.exec`) can be granted at project scope for project containers or at workspace scope for the workspace's containers. Project containers also respect the deployment environment's restrictions. Grant terminal access only to users you trust to run commands with the container's configured user and access, including its environment variables and mounted data.

The CLI uses the same terminal over HTTPS or the local admin socket. Use Startship IDs and pass a command after `--` if you don't want a shell:

```sh
startship exec container:CONTAINER_ID
startship exec app:WORKSPACE_ID/APP_ID/web
startship exec service:SERVICE_ID -- redis-cli --help
```

## Self-hosted apps

Open **Apps** in a workspace and select **Install app** to browse the marketplace
and choose a recipe. App management requires the workspace **Manage apps** permission. Each app's
containers can communicate by service name on their own bridge and are not
attached to projects, managed services or other apps' private networks unless
you add a Connection or a workspace Network. Apps
can still reach public endpoints, including ports deliberately published to
the host.

![Workspace App marketplace filtered to communication apps](docs/assets/apps-marketplace.png)

Connect a workspace domain to an app's HTTP endpoint. Non-HTTP endpoints such
as Minecraft and TeamSpeak use host ports instead; set a host port to `0` to
leave it unpublished. **Configure** edits install settings and any files
declared by the recipe. Updating re-pulls the recipe's images without replacing
volumes. Deleting keeps the Docker volumes unless **Purge** is selected.

```sh
startship apps recipes list
startship apps install WORKSPACE gitea git --config '{"root_url":"https://git.example.com/"}'
startship apps domains add WORKSPACE git web git.example.com
startship apps ls WORKSPACE
```

See [the recipe format](https://docs.startship.sh/guides/recipes/) and [catalog refresh and remote registry setup](https://docs.startship.sh/guides/catalogs/).

## How it fits together

- **Control plane:** The Go daemon (`startshipd`) embeds the React dashboard, serves the API and live WebSocket updates, and stores platform state in PostgreSQL. The installer and Compose file provision a private PostgreSQL container; no separate web server is required.
- **Builds and runtime:** A project has one source (a Git repository or ZIP archive), one pipeline, and one release history. The daemon uses Docker and Buildx to build and run workloads, can serve static artifacts directly, and can deploy multiple detected components together.
- **Application router:** The daemon routes application traffic by hostname and path. By default, the dashboard and API listen on port `9000`, separate from the application router on ports `80` and `443`.
- **Management clients:** The dashboard, `startship` CLI, and MCP clients use the daemon's API. The CLI does not need direct access to Docker or the database.

## Documentation

Visit [docs.startship.sh](https://docs.startship.sh/) for the canonical documentation. The [in-repo guides](docs/README.md) remain available alongside the source.

| I want to… | Read |
| --- | --- |
| Install, upgrade, or uninstall Startship | [Installation](https://docs.startship.sh/start/installation/) |
| Deploy a project, add a domain, or connect GitHub | [First deployment](https://docs.startship.sh/start/first-deployment/) |
| Configure listeners, storage, and certificates | [Daemon configuration](https://docs.startship.sh/reference/configuration/) |
| Manage Startship from a terminal | [CLI guide](https://docs.startship.sh/cli/commands/) |
| Connect AI assistants or automation with tokens | [Access tokens and MCP](https://docs.startship.sh/api/mcp/) |
| Customize build, test, or deploy stages | [Project pipelines](https://docs.startship.sh/guides/pipelines/) |
| Configure environments, protections, or rollouts | [Environments and deployment history](https://docs.startship.sh/guides/environments/) |
| Publish artifacts without deploying an app | [Build Bot](https://docs.startship.sh/guides/build-bot/) |
| Back up services or copy workspace configuration | [Backups](https://docs.startship.sh/guides/backups/) · [Portable blueprints](https://docs.startship.sh/guides/blueprints/) |
| Recover after a restart, outage, or failed upgrade | [Recovery runbook](https://docs.startship.sh/guides/recovery/) |
| Place workloads on another host | [Execution agents](https://docs.startship.sh/guides/agents/) |
| Configure metrics, retained logs, or export | [Observability](https://docs.startship.sh/guides/observability/) |
| Deploy using Vercel, Railway, Render, or Fly.io config | [External configuration](https://docs.startship.sh/guides/external-configuration/) |
| Write an app recipe or configure external catalogs | [App recipes](https://docs.startship.sh/guides/recipes/) · [Catalogs](https://docs.startship.sh/guides/catalogs/) |
| Configure WAF rules or the optional network firewall | [Firewall and WAF](https://docs.startship.sh/guides/firewall/) |
| Integrate with dashboard live updates | [Live API](https://docs.startship.sh/api/live-updates/) |
| Build and test a change locally | [Development](https://docs.startship.sh/development/local-build/) |

Dashboard builds fetch one snapshot of [Startship Branding](https://github.com/sammwyy/startship-branding) from `main`. The dashboard serves the resulting files locally. If the fetch or validation fails, the build uses the committed kit in `web/public/`; set `STARTSHIP_BRANDING_OFFLINE=1` to use that kit without fetching, or `STARTSHIP_BRANDING_DIR` to build with a local checkout of the branding repo. The kit in `assets/` is a reference snapshot, not a build input.

## License

Startship is licensed under the [Apache License 2.0](LICENSE).

Developed by [Sammwy](https://github.com/sammwyy). If Startship helps you run your own infrastructure, consider [supporting its development on GitHub Sponsors](https://github.com/sponsors/sammwyy). Find related projects in the [Startship GitHub organization](https://github.com/startship-sh).
