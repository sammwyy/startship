# Install Startship

Use the **systemd installer** for a Linux server, **Docker Compose** to run the daemon in a container, or **build from source** to try a checkout. Use a host you control: Startship has Docker access and executes code from the repositories you deploy. Only give trusted users access; project isolation is not a sandbox for untrusted tenants.

## Linux with systemd

Use Linux amd64 or arm64 with systemd, Docker Engine and the Buildx plugin, Git, curl, and standard Linux account and archive utilities. Check that Docker is running, `docker buildx version` works, and ports 80, 443, and 9000 are free. Docker Engine must provide the `docker` group. During first run, the dashboard listens on all interfaces at port 9000 unless you specify a listener. Restrict access to trusted clients before installing; finalize exposure during onboarding.

```sh
curl -fsSL https://raw.githubusercontent.com/sammwyy/startship/main/install.sh -o install.sh
# Review install.sh before running it as root.
sudo sh install.sh
```

The installer verifies release checksums, installs `startship` and `startshipd` in `/usr/local/bin`, installs Nixpacks, and starts the daemon. It keeps existing settings in the root-owned `/etc/startship/startshipd.env` and the daemon-writable `/etc/startship/config/startship.toml`. It also starts PostgreSQL in the `startship-postgres` container with no network access, generates its password in `/etc/startship/database/password`, and the daemon creates and seeds the schema on first start. By default, other state lives in `/var/lib/startship`. See [Database](docs/configuration.md#database). The service runs as `startship` with Docker access. Without a running systemd, the script writes the units but cannot start them.

To install a specific release instead of the latest, replace `vX.Y.Z` with a tag from the [releases page](https://github.com/sammwyy/startship/releases). Use the installer from that tag and pass the same version:

```sh
version=vX.Y.Z
curl -fsSL "https://raw.githubusercontent.com/sammwyy/startship/$version/install.sh" -o install.sh
sudo sh install.sh --version "$version"
```

### Installer options

Run `sh install.sh --help` for the full list. Values accept `--option VALUE` or `--option=VALUE`.

| Option | Effect |
| --- | --- |
| `--version TAG` | Install release `TAG` instead of the latest (also `STARTSHIP_VERSION`). |
| `--download-url URL` | Fetch the release assets and `checksums.txt` from `URL` (also `STARTSHIP_DOWNLOAD_URL`). |
| `--data-dir DIR` | Data directory, chosen on first install (also `STARTSHIP_DATA`; default `/var/lib/startship`). |
| `--dashboard-listen ADDRS` | Dashboard and API listeners, comma-separated, such as `127.0.0.1:9000`. |
| `--http-listen ADDRS`, `--https-listen ADDRS` | Application router listeners, comma-separated. |
| `--no-router` | Disable the application router, leaving ports 80 and 443 free. Enable it later with `startship router enable`. |
| `--dashboard-domain HOST` | Also serve the dashboard through the router at `HOST`. |
| `--acme-email EMAIL` | Account email for Let's Encrypt certificates. |
| `--network-firewall` | Enable the optional [network firewall](docs/firewall.md#network-firewall-l4) (also `STARTSHIP_NETWORK_FIREWALL=1`). |
| `--no-nixpacks` | Do not install Nixpacks. |
| `--no-start` | Do not enable or start the systemd units. The installer still provisions and starts PostgreSQL. |
| `--setup-mode solo\|team` | Run the [setup wizard](docs/configuration.md#setup-wizard) unattended on first install. |
| `--no-setup` | Do not display the first-run setup code automatically. |

For example, to keep the dashboard local and leave ports 80 and 443 to another web server:

```sh
sudo sh install.sh --dashboard-listen 127.0.0.1:9000 --no-router
```

Settings options are validated, then written to `/etc/startship/config/startship.toml`; a matching variable in `/etc/startship/startshipd.env` is removed so the file setting takes effect. Running the installer again upgrades the binaries and applies only the options you pass, keeping the other settings and the data directory.

## Docker Compose

Install Docker Engine with the Compose plugin and Git. The checkout builds the daemon image; no host Go or Node.js installation is needed. The Compose file mounts the host Docker socket and provisions PostgreSQL on a private network. It keeps daemon files in `startship-data`, PostgreSQL data in `startship-database`, and the generated database password in `startship-database-credentials`.

```sh
git clone https://github.com/sammwyy/startship.git
cd startship
docker compose up --build -d
docker compose exec startship curl -fsS --unix-socket /data/startship.sock http://localhost/api/setup/token
```

The last command retrieves the setup code locally inside the container. Open `http://localhost:9000` on the host: [compose.yaml](compose.yaml) binds the published dashboard port to loopback. For remote access, use a private tunnel rather than publishing port 9000. Keep the 80 and 443 mappings if Startship should serve public projects directly.

System telemetry measures disk usage at `STARTSHIP_HOST_ROOT` (default `/` on a native install). The provided Compose file mounts the host root read-only at `/host` and measures that path. If using a custom container configuration, bind the filesystem to measure read-only and set `STARTSHIP_HOST_ROOT` to its container path; without a host mount, telemetry does not report the container root filesystem as host disk.

## Build from source

Install Go 1.26+, Node.js 22.12+ with npm, Make, Git, Docker Engine, and Buildx. The user running the daemon needs Docker access. Node.js is used to build the embedded dashboard, not to run the compiled binary.

Unlike the installer and Compose, a native source build does not provision PostgreSQL. Create an empty database named `startship` owned by a PostgreSQL login role named `startship`. The example assumes PostgreSQL is reachable on loopback at port 5432. Save that role's password in a private file readable by the daemon user at `$HOME/.config/startship/database-password` (mode 0600).

```sh
git clone https://github.com/sammwyy/startship.git
cd startship
make build
STARTSHIP_DATABASE_URL='postgres://startship@127.0.0.1:5432/startship?sslmode=disable' \
STARTSHIP_DATABASE_PASSWORD_FILE="$HOME/.config/startship/database-password" \
STARTSHIP_DASHBOARD_ADDR=127.0.0.1:9000 \
STARTSHIP_HTTP_ADDR=127.0.0.1:8081 \
STARTSHIP_HTTPS_ADDR=127.0.0.1:8443 \
./startshipd
```

The example keeps all three listeners local and avoids privileged ports. For this run, the application HTTP router is on port 8081. The database example disables TLS only for a database on the same host; see [Database](docs/configuration.md#database) for the connection settings. Native source builds do not install Nixpacks; see [Project pipelines](docs/pipelines.md#build-engines) if you plan to use it. For build and test commands, see [Development](docs/development.md).

## Sign in and secure access

1. Read the setup code from the systemd installer's terminal output or run `sudo startship setup token` on the server. For a native source build, run `STARTSHIP_SOCKET="$PWD/_data/startship.sock" ./startship setup token` with the matching daemon socket path. The code is never written to logs or disk; restarting the daemon before setup completes replaces it.
2. Open a listed dashboard URL (or use a private tunnel), paste the code, and create your administrator account. To replace the code locally, run `sudo startship setup token --regenerate`.
3. Continue to [your first deployment](docs/getting-started.md).

| Default TCP port | Purpose | Exposure |
| --- | --- | --- |
| 9000 | Dashboard and API | Limit to localhost, a trusted private network, or a secured gateway. Do not expose first-run setup. |
| 80 | Application HTTP and ACME HTTP-01 validation | Public if serving public HTTP routes or issuing Let's Encrypt certificates. |
| 443 | Application HTTPS | Public if serving public HTTPS routes. A certificate must match the requested host. |

Both application router ports need to be available on the configured bind addresses even if you are not using HTTPS yet. See [Daemon configuration](docs/configuration.md) for private listeners and TLS. Keep SSH or local console access before enabling the optional [network firewall](docs/firewall.md#network-firewall-l4).

## Upgrade

**Startship v0.24.0 replaces SQLite with PostgreSQL.** It does not read or automatically migrate the old `startship.db` file. Back up that file before upgrading. On systemd, run the target release's installer to provision PostgreSQL; the CLI and dashboard updaters replace binaries but do not provision the database. Starting v0.24.0 against an empty PostgreSQL database starts a fresh instance, not a restored SQLite instance.

**Pre-1.0 releases have no migration or compatibility guarantee.** Before changing versions, back up the PostgreSQL database and its credentials, the daemon data directory and configuration, and any service or application volumes you need. A service backup alone does not cover the control plane. If compatibility is uncertain, use a separate empty database and data directory (or a fresh set of Compose volumes). Keep the original database, credentials, data, and configuration together for recovery. See [Operational recovery](docs/recovery.md).

- **Systemd install:** Run `startship update check` to check versions and `sudo startship update` to verify and install the latest release. The updater restarts the daemon. To install a specific release, run `sudo startship update vX.Y.Z`, replacing `vX.Y.Z` with a tag from the [releases page](https://github.com/sammwyy/startship/releases).
- **Dashboard or remote CLI:** A Platform Admin can use **Updates** or `startship update daemon` on a systemd install with the installer's updater running.
- **Compose:** Build the desired revision with `docker compose up --build -d` after choosing which volume set and configuration to use.
- **Source:** Build the desired revision with `make build`, then start the new daemon with the database, data directory, and configuration you intend to use.

## Uninstall

For a systemd install, run `sudo sh install.sh --uninstall` using the installer script. It removes the Startship CLI, daemon, and systemd units, but leaves the `startship-postgres` container, its Docker volume and password file, the daemon data and configuration, the service account, and the Nixpacks binary. It does not remove deployed workloads.

For Compose, run `docker compose down` from the checkout to stop and remove the stack's containers while keeping all three volumes. Do not add `--volumes` unless you intend to delete the daemon files, PostgreSQL data, and database credentials. For a source build, stop the daemon and remove the binaries; keep the database, credentials, and data directory if you want to reuse the installation.
