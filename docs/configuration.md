# Daemon configuration

Startship loads settings at startup. For listener addresses (`dashboard_listen`, `http_listen`, and `https_listen`), precedence is **TOML → daemon flags → environment variables → defaults**, from highest to lowest. For all other settings, precedence is **daemon flags → environment variables → TOML → defaults**. Select the TOML file with `startshipd --config PATH` or `STARTSHIP_CONFIG`; otherwise Startship uses `/etc/startship/config/startship.toml` if present. An explicitly selected file must exist and be valid.

| TOML key | Environment variable | Default |
| --- | --- | --- |
| `dashboard_listen` | `STARTSHIP_DASHBOARD_ADDR` | `127.0.0.1:9000` |
| `http_listen` | `STARTSHIP_HTTP_ADDR` | `:80` |
| `https_listen` | `STARTSHIP_HTTPS_ADDR` | `:443` |
| `router_disabled` | `STARTSHIP_ROUTER_DISABLED` | `false` |
| `data_dir` | `STARTSHIP_DATA` | `./_data`; the systemd installer uses `/var/lib/startship` |
| `database_url` | `STARTSHIP_DATABASE_URL` | Required; the installer and Compose file point it at their PostgreSQL container |
| `database_password_file` | `STARTSHIP_DATABASE_PASSWORD_FILE` | Unset; the password is then read from `database_url` |
| `dashboard_domain` | `STARTSHIP_DASHBOARD_DOMAIN` | Unset; dashboard not served on the application router |
| `acme_email` | `STARTSHIP_ACME_EMAIL` | Unset |
| `acme_directory` | `STARTSHIP_ACME_DIRECTORY` | Let's Encrypt production |
| `socket_path` | `STARTSHIP_SOCKET` | `$RUNTIME_DIRECTORY/startship.sock`, or `startship.sock` in the data directory |
| `trusted_proxies` | `STARTSHIP_TRUSTED_PROXIES` | None |
| `geoip_database` | `STARTSHIP_GEOIP_DB` | Unset |
| `network_firewall` | `STARTSHIP_NETWORK_FIREWALL` | Off; see [Firewall and WAF](firewall.md#network-firewall-l4) before enabling |

## Database

Startship stores platform state in PostgreSQL. On startup the daemon waits up to two minutes for the database, creates the schema in an empty database, and seeds the local node. It refuses a database created for another schema version. `database_url` accepts a `postgres://` URL or a key/value connection string; keep the password in `database_password_file` (an absolute path, trailing newline ignored) rather than in the URL. The daemon removes both variables from its environment, so builds and deployments do not inherit them.

- **Installer:** runs the `startship-postgres` container with `--network none` and disables PostgreSQL TCP listeners. The daemon connects through the Unix socket in `<data_dir>/postgres-socket`, which only root and the `startship` user can reach on the host. The generated password is in `/etc/startship/database/password` (root:startship, mode 0640), and data lives in the `startship-postgres` Docker volume. Reinstalling keeps the container, password, and data.
- **Compose:** a one-shot `postgres-credentials` service generates the password into the `startship-database-credentials` volume. The `postgres` service keeps its data in the `startship-database` volume, joins only the internal `startship-database` network, and publishes no ports.

Before v0.24.0, Startship used a SQLite file, `startship.db`, in the data directory. Startship no longer reads it and does not migrate it automatically. See [Upgrade](../INSTALL.md#upgrade) and [Operational recovery](recovery.md#back-up-the-control-plane).

Run `startshipd --help` for the corresponding flags. Listeners accept `host:port`, `[IPv6]:port`, `:port` for all interfaces, or a name such as `eth0:9000` to bind the interface's current addresses. Environment variables accept comma-separated entries and listener flags can be repeated.

## Setup wizard

`startship setup` (alias `startship init`) asks who uses the server (solo self-hoster or team), how to reach the dashboard (loopback, a VPN interface, a tunnel, a reverse proxy, or an HTTPS admin domain with an automatic Let's Encrypt certificate), Git source and domain policies, and whether to configure a separate public webhook URL. It detects Tailscale, Cloudflare Tunnel, WireGuard and other VPN interfaces, and LAN and public addresses to mark the safest option as `[recommended]`. Nothing is written until you confirm the summary.

When the daemon is reachable, setup applies the answers through the API and saves them to the TOML. Before the first start it writes the TOML and leaves the platform policies in `setup-policies.json` next to it; the daemon applies and removes that file when it starts. To preconfigure these settings unattended, run the installer with `--setup-mode solo|team`. Explicit installer options such as `--dashboard-listen` take precedence over the wizard's answers. First-run administrator creation is separate: open the dashboard and enter the code from `startship setup token` on the server.

For scripts, pass `--non-interactive` with flags such as `--mode team`, `--exposure proxy --trusted-proxies 10.0.0.0/8`, `--exposure domain --domain admin.example.com --acme-email ops@example.com`, `--allow-private-git`, or `--require-dns-verification`. Run `startship setup --help` for the full list.

## Platform policies

Platform Admins can edit Git source and domain policies live under **System → Policies**. By default, Git sources cannot point to host-local repositories or private and link-local network destinations. Enable those exceptions only on hosts whose users and repositories you trust. By default, projects are restricted to domains allowed by their workspace; DNS TXT verification for new domain claims and the Platform Admin bypass are separate options, both off unless configured.

## Bind the dashboard privately

For a native install, set `STARTSHIP_DASHBOARD_ADDR=127.0.0.1:9000` in the service environment or add this to the TOML file:

```toml
dashboard_listen = ["127.0.0.1:9000"]
```

A Platform Admin can also change the dashboard listener in Node Settings or with `startship dashboard set --listen 127.0.0.1:9000`. Live changes are saved to the TOML and take precedence over startup defaults after a restart. On a systemd install, restart the daemon only if you edited TOML or the service environment directly. With Compose, change the host port mapping instead; the host's network interfaces normally are not visible in the container. Restricting this listener does not restrict the application router: leave `dashboard_domain` unset if the dashboard should be reachable only through the private listener.

If a reverse proxy fronts the dashboard, configure `trusted_proxies` with only its addresses or CIDRs. Startship uses forwarded client information for login rate limiting only when the immediate peer is a trusted proxy.

## Change or disable the application router

Use `startship router show` to see the active listeners, config path, and whether the router's enabled state is overridden at startup. A Platform Admin can apply changes without restarting the daemon:

```sh
startship router set --http :8081 --https :8443
startship router disable
startship router enable
```

The application router is separate from the dashboard listener and admin socket. To start the dashboard on a host where another service already uses ports 80 or 443, set `router_disabled = true` in the daemon TOML before starting Startship. Compose publishes ports separately; remove or change its host port mappings if they conflict. Live listener changes are saved to the TOML and take precedence over startup defaults. The router's enabled state still cannot be changed live when `STARTSHIP_ROUTER_DISABLED` or `--router-disabled` is set.

## HTTPS and certificates

The router listens on both HTTP and HTTPS. To serve TLS, the request's hostname must have a usable certificate; simply opening port 443 is not enough.

- **Application domains:** Add the hostname to the workspace and point its DNS at Startship. Under workspace **Certificates**, request a Let's Encrypt certificate or upload your own. Set an ACME account email before requesting certificates, and make sure public port 80 reaches Startship for HTTP-01 validation. HTTP-01 cannot issue wildcard certificates. In a project's **Domains**, choose a matching certificate or let the router select one, and enable HTTPS redirection if you want it.
- **Dashboard hostname:** Set `STARTSHIP_DASHBOARD_DOMAIN` and `STARTSHIP_ACME_EMAIL`, point the hostname at the server, and allow public TCP 80 and 443. These settings enable the automatic certificate flow and expose the panel through the application router over HTTPS only. HTTP requests redirect once HTTPS is available; until then, use the private dashboard listener for setup. Keep raw dashboard port 9000 private.

## Public GitHub webhooks with a private dashboard

Set **Public webhook URL** under **System → Network → Dashboard**, run
`startship dashboard set --public-url hooks.example.com`, or add
`public_url = "https://hooks.example.com"` to `startship.toml`. The setup wizard
offers an editable suggestion if it finds a public interface IP. It does not
verify internet reachability; addresses behind NAT must be entered manually.
Unattended setup only uses an explicit `--public-url`.

Use a separate hostname from the dashboard and project domains. Point its DNS
at the enabled application router, configure an ACME account email, and allow
TCP 80 and 443 for automatic HTTPS. A bare IP selects HTTP instead (for
example, `203.0.113.10:8081`); the chosen port must reach the router’s HTTP
listener, never the dashboard listener. GitHub signs webhook payloads but
sends them unencrypted over HTTP. Use an HTTPS domain for encrypted delivery.
Startship does not open firewall ports or change DNS.

This host accepts only `/_public/webhooks/github/…` and the router’s ACME
challenge when applicable. **Create GitHub App** automatically supplies this
URL to GitHub; browser callbacks still use the dashboard address. Existing
Apps and repository hooks keep their current URLs in GitHub, and the legacy
`/api/webhooks/github/…` route remains on the dashboard. Clear the setting
with `startship dashboard set --public-url=""` to disable the separate host.

Store the PostgreSQL database, its password file, the daemon's data directory, and any copies of them securely: the database holds platform state, including private certificate material. Keep copies of service and application volumes separately; service backups go to the workspace's backup destinations.

## Other environment settings

| Environment variable | Purpose |
| --- | --- |
| `STARTSHIP_ADMIN_USER` and `STARTSHIP_ADMIN_PASSWORD` | Seed the initial administrator on an empty database without a forced password change. Otherwise, Startship generates an in-memory setup code available only through the local Unix socket. |
| `STARTSHIP_SELF_CONTAINER` | Override how the daemon identifies its own container when joining project networks. The provided Compose file sets it. |
| `STARTSHIP_BACKUP_IMAGE` | Override the service backup helper image (default `busybox:1.37`). |
| `STARTSHIP_BACKUP_LOCAL_ROOTS` | Colon-separated host directories that workspaces may use as local backup destinations. Unset disables local destinations. Mount them from storage that survives the host. |
| `STARTSHIP_BACKUP_PRIVATE_ENDPOINTS` | Set to `1` to allow S3 endpoints on private or loopback addresses, such as a self-hosted MinIO on the same network. |
| `STARTSHIP_UPDATE_CHECK` | Set to `off` to disable the background release check. |
| `STARTSHIP_GITHUB_TOKEN` | Authenticate GitHub release checks if the shared unauthenticated rate limit is a problem. |

Builds use a persistent, project-specific Buildx builder; builds for a given project are serialized. These environment variables set daemon-wide resource defaults:

| Variable | Default | What it limits |
| --- | --- | --- |
| `STARTSHIP_APP_MEMORY` | `512m` | App and test container memory |
| `STARTSHIP_APP_CPUS` | `1` | App and test container CPU quota |
| `STARTSHIP_APP_PIDS` | `512` | App and test container processes |
| `STARTSHIP_BUILD_MEMORY` | `1g` | BuildKit worker memory |
| `STARTSHIP_BUILD_CPUS` | `1` | BuildKit worker CPU quota |
| `STARTSHIP_BUILD_CACHE` | `5g` | Best-effort build cache retention per project, not a disk quota |
