#!/bin/sh
set -eu

accent='' success='' reset=''
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
    accent=$(printf '\033[1;36m')
    success=$(printf '\033[1;32m')
    reset=$(printf '\033[0m')
fi
die() { printf '\nStartship: %s\n' "$*" >&2; exit 1; }
section() { printf '\n%s%s%s\n' "$accent" "$1" "$reset"; }
detail() { printf '  %s\n' "$@"; }
usage() {
    cat <<'EOF'
Startship installer

Usage: sudo sh install.sh [options]
       sudo sh install.sh --uninstall

Install options:
  --version TAG             install release TAG instead of the latest (STARTSHIP_VERSION)
  --download-url URL        fetch release assets and checksums.txt from URL (STARTSHIP_DOWNLOAD_URL)
  --data-dir DIR            data directory, chosen on first install (STARTSHIP_DATA; default /var/lib/startship)
  --dashboard-listen ADDRS  dashboard and API listeners, comma-separated (default 127.0.0.1:9000)
  --http-listen ADDRS       application router HTTP listeners, comma-separated (default :80)
  --https-listen ADDRS      application router HTTPS listeners, comma-separated (default :443)
  --no-router               disable the application router so ports 80 and 443 stay free
  --dashboard-domain HOST   also serve the dashboard through the router at HOST
  --acme-email EMAIL        account email for Let's Encrypt certificates
  --network-firewall        enable the platform network firewall (STARTSHIP_NETWORK_FIREWALL=1)
  --no-nixpacks             do not install Nixpacks
  --no-start                install the services without enabling or starting them
  --setup-mode solo|team    first install: run startship setup unattended with this mode
  --no-setup                do not display the first-run setup code automatically
  -h, --help                show this help

On first install, open the dashboard and paste the code shown in your local
terminal to create your administrator account and configure Startship.
Values accept --option VALUE or --option=VALUE. Settings are written to
/etc/startship/config/startship.toml; on a reinstall, omitted options keep the
current settings.
EOF
}
version=${STARTSHIP_VERSION:-} base=${STARTSHIP_DOWNLOAD_URL:-} data=${STARTSHIP_DATA:-}
firewall=${STARTSHIP_NETWORK_FIREWALL:-0}
uninstall=0 nixpacks=1 start=1 no_router=0 options=0 setup=auto setup_mode=''
dashboard_listen='' http_listen='' https_listen='' dashboard_domain='' acme_email=''
while [ "$#" -gt 0 ]; do
    opt=$1 val='' inline=0
    case "$opt" in --*=*) val=${opt#*=} opt=${opt%%=*} inline=1 ;; esac
    shift
    options=$((options + 1))
    case "$opt" in
        --version|--download-url|--data-dir|--dashboard-listen|--http-listen|--https-listen|--dashboard-domain|--acme-email|--setup-mode)
            if [ "$inline" = 0 ]; then
                [ "$#" -gt 0 ] || die "$opt requires a value"
                val=$1
                shift
            fi
            [ -n "$val" ] || die "$opt requires a value" ;;
        *) [ "$inline" = 0 ] || die "$opt does not take a value" ;;
    esac
    case "$opt" in
        -h|--help) usage; exit 0 ;;
        --uninstall) uninstall=1 ;;
        --version) version=$val ;;
        --download-url) base=$val ;;
        --data-dir) data=$val ;;
        --dashboard-listen) dashboard_listen=$val ;;
        --http-listen) http_listen=$val ;;
        --https-listen) https_listen=$val ;;
        --no-router) no_router=1 ;;
        --dashboard-domain) dashboard_domain=$val ;;
        --acme-email) acme_email=$val ;;
        --network-firewall) firewall=1 ;;
        --no-nixpacks) nixpacks=0 ;;
        --no-start) start=0 ;;
        --setup-mode) case "$val" in solo|team) setup_mode=$val ;; *) die '--setup-mode must be solo or team' ;; esac ;;
        --no-setup) setup=0 ;;
        *) die "unknown option $opt (see sh install.sh --help)" ;;
    esac
done
[ "$(id -u)" = 0 ] || die 'run as root (sudo sh install.sh)'
config=/etc/startship/config/startship.toml
env_file=/etc/startship/startshipd.env
if [ "$uninstall" = 1 ]; then
    [ "$options" = 1 ] || die '--uninstall takes no other options'
    section 'Removing Startship'
    if [ -d /run/systemd/system ]; then systemctl --quiet disable --now startship-update.path startshipd.service || true; fi
    rm -f /etc/systemd/system/startshipd.service /etc/systemd/system/startship-update.path /etc/systemd/system/startship-update.service /usr/local/bin/startship /usr/local/bin/startshipd
    if [ -d /run/systemd/system ]; then systemctl daemon-reload; fi
    detail 'Binaries and systemd units removed.' 'Data, configuration, the database container, and the startship user were kept.'
    detail "Configuration: $config" "Environment:   $env_file"
    detail 'Remove the database and its data: docker rm -f startship-postgres && docker volume rm startship-postgres'
    exit 0
fi
installed_data=''
if [ -f "$env_file" ]; then installed_data=$(sed -n 's/^STARTSHIP_DATA=//p' "$env_file" | tail -n 1); fi
data=${data:-${installed_data:-/var/lib/startship}}
case "$data" in /*) ;; *) die 'the data directory must be absolute' ;; esac
case "$data" in *[!a-zA-Z0-9_./-]*) die 'the data directory contains unsupported characters' ;; esac
data=${data%/}
[ -n "$data" ] || die 'the data directory cannot be /'
if [ -n "$installed_data" ] && [ "$data" != "${installed_data%/}" ]; then
    die "this host already uses data directory $installed_data ($env_file); the data directory can only be chosen on first install"
fi
[ "$(uname -s)" = Linux ] || die 'only Linux is supported'
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) die 'supported architectures: amd64, arm64' ;; esac
for tool in curl sha256sum tar docker git useradd usermod getent runuser; do command -v "$tool" >/dev/null 2>&1 || die "install $tool first"; done
caps=CAP_NET_BIND_SERVICE
if [ "$firewall" = 1 ]; then
    for tool in ipset iptables ip6tables; do command -v "$tool" >/dev/null 2>&1 || die "install $tool first"; done
    caps="$caps CAP_NET_ADMIN CAP_NET_RAW"
fi
getent group docker >/dev/null || die 'Docker group missing; install Docker Engine first'
if [ -z "$base" ]; then
    if [ -n "$version" ]; then base="https://github.com/sammwyy/startship/releases/download/$version"
    else base=https://github.com/sammwyy/startship/releases/latest/download; fi
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
fetch() { curl --fail --location --silent --show-error "$base/$1" -o "$tmp/$1"; }
section 'Downloading Startship'
detail "Platform: Linux $arch"
if [ -n "$version" ]; then detail "Release: $version"; fi
fetch checksums.txt
for bin in startship startshipd; do
    asset="${bin}_linux_${arch}"
    fetch "$asset"
    expected=$(awk -v name="$asset" '$2 == name {print $1}' "$tmp/checksums.txt")
    [ "${#expected}" = 64 ] || die "missing or invalid checksum for $asset"
    printf '%s  %s\n' "$expected" "$tmp/$asset" | sha256sum -c --status - || die "checksum mismatch for $asset"
done
detail 'CLI and daemon checksums verified.'
if [ "$nixpacks" = 1 ]; then
    detail 'Downloading and verifying Nixpacks...'
    case "$arch" in
        amd64) nixarch=x86_64; nixsum=0f55de7874507b9cf7502113120bd96f2ab6979f78d10eaf2eb2ade9207b3af6 ;;
        arm64) nixarch=aarch64; nixsum=912bd02dd2bb6f9c3a9ed965fe8a68b4aa318dc7a2546e2eca6f2806a894ba39 ;;
    esac
    curl --fail --location --silent --show-error "https://github.com/railwayapp/nixpacks/releases/download/v1.41.0/nixpacks-v1.41.0-$nixarch-unknown-linux-musl.tar.gz" -o "$tmp/nixpacks.tar.gz"
    printf '%s  %s\n' "$nixsum" "$tmp/nixpacks.tar.gz" | sha256sum -c --status - || die 'Nixpacks checksum mismatch'
    tar -xzf "$tmp/nixpacks.tar.gz" -C "$tmp" nixpacks
fi
section 'Installing Startship'
detail 'Setting up binaries, configuration, and systemd units...'
if ! id startship >/dev/null 2>&1; then useradd --system --home-dir "$data" --shell /usr/sbin/nologin startship; fi
usermod -a -G docker startship
if ! runuser -u startship -- docker compose version --short >/dev/null 2>&1; then
    detail 'Docker Compose CLI plugin not found for the Startship service user. Compose deployments are disabled until it is installed.'
fi
install -d -m 0755 /usr/local/bin
install -d -o root -g root -m 0755 /etc/startship
install -d -o startship -g startship -m 0750 /etc/startship/config
if [ "$nixpacks" = 1 ]; then install -m 0755 "$tmp/nixpacks" /usr/local/bin/nixpacks; fi
install -d -o startship -g startship -m 0700 "$data"
install -d -o startship -g startship -m 0750 "$data/update"
for bin in startship startshipd; do
    install -m 0755 "$tmp/${bin}_linux_${arch}" "/usr/local/bin/.$bin.new"
    mv -f "/usr/local/bin/.$bin.new" "/usr/local/bin/$bin"
done
# Settings given as options are checked on a copy first, then written to the TOML.
# A matching variable in the environment file is removed when an option is supplied.
configure() { # TOML EDIT_ENV [RUNNER...]
    file=$1 edit_env=$2
    shift 2
    for setting in router_disabled http_listen https_listen dashboard_listen dashboard_domain acme_email network_firewall; do
        case "$setting" in
            router_disabled) value=$no_router; [ "$value" = 1 ] && value=true || value='' ;;
            http_listen) value=$http_listen ;;
            https_listen) value=$https_listen ;;
            dashboard_listen) value=$dashboard_listen ;;
            dashboard_domain) value=$dashboard_domain ;;
            acme_email) value=$acme_email ;;
            network_firewall) value=$firewall; [ "$value" = 1 ] && value=true || value='' ;;
        esac
        [ -n "$value" ] || continue
        "$@" /usr/local/bin/startship config --config "$file" set "$setting" "$value" >/dev/null || return 1
        if [ "$edit_env" = 1 ] && [ -f "$env_file" ]; then
            variable=$(printf 'STARTSHIP_%s' "$setting" | tr a-z A-Z)
            case "$setting" in *_listen) variable=STARTSHIP_$(printf '%s' "${setting%_listen}" | tr a-z A-Z)_ADDR ;; esac
            sed -i "/^$variable=/d" "$env_file"
        fi
    done
}
if [ -f "$config" ]; then cp "$config" "$tmp/check.toml"; fi
configure "$tmp/check.toml" 0 || die 'invalid settings; nothing was configured'
dashboard_summary='Dashboard: see configuration and environment below'
if [ -n "$dashboard_listen" ]; then
    dashboard_summary="Dashboard listeners: $dashboard_listen"
elif [ ! -f "$env_file" ]; then
    dashboard_summary='Dashboard:     http://localhost:9000'
fi
if [ ! -f "$env_file" ]; then
    printf 'STARTSHIP_DATA=%s\n' "$data" > "$env_file"
    chmod 0600 "$env_file"
fi
# PostgreSQL runs in a container without networking and is reached only
# through a Unix socket inside the data directory. The password is generated
# once and readable by root and the startship group.
db_container=startship-postgres db_image=postgres:17-alpine
db_credentials=/etc/startship/database db_socket="$data/postgres-socket"
detail 'Provisioning the PostgreSQL database container...'
install -d -o root -g startship -m 0750 "$db_credentials"
if [ ! -s "$db_credentials/password" ]; then
    (umask 077; head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$db_credentials/password.new")
    chgrp startship "$db_credentials/password.new"
    chmod 0640 "$db_credentials/password.new"
    mv -f "$db_credentials/password.new" "$db_credentials/password"
fi
install -d -m 0755 "$db_socket"
if ! docker container inspect "$db_container" >/dev/null 2>&1; then
    docker run --detach --name "$db_container" --restart unless-stopped --network none \
        --env POSTGRES_USER=startship --env POSTGRES_DB=startship \
        --env POSTGRES_PASSWORD_FILE=/run/secrets/postgres-password \
        --env 'POSTGRES_INITDB_ARGS=--auth-local=scram-sha-256 --auth-host=scram-sha-256' \
        --volume startship-postgres:/var/lib/postgresql/data \
        --volume "$db_credentials/password:/run/secrets/postgres-password:ro" \
        --volume "$db_socket:/var/run/postgresql" \
        "$db_image" -c listen_addresses= >/dev/null || die 'could not start the PostgreSQL container'
else
    docker start "$db_container" >/dev/null || die 'could not start the PostgreSQL container'
fi
ready=0
for _ in $(seq 60); do
    if docker exec "$db_container" pg_isready -q >/dev/null 2>&1; then ready=1; break; fi
    sleep 1
done
[ "$ready" = 1 ] || die "PostgreSQL did not become ready; see docker logs $db_container"
for setting in "STARTSHIP_DATABASE_URL=postgres:///startship?host=$db_socket&user=startship" "STARTSHIP_DATABASE_PASSWORD_FILE=$db_credentials/password"; do
    sed -i "/^${setting%%=*}=/d" "$env_file"
    printf '%s\n' "$setting" >> "$env_file"
done
if [ -f "$data/startship.db" ]; then
    detail "The SQLite database $data/startship.db is no longer used; Startship now stores its state in PostgreSQL." \
        'Move existing data with the standalone SQLite-to-PostgreSQL migration script before signing in.'
fi
first_install=0
if [ ! -f "$config" ]; then
    first_install=1
    printf '%s\n' '# Listener precedence: this file > flags > environment > defaults.' '# Other daemon settings: flags > environment > this file > defaults.' '# dashboard_listen = ["127.0.0.1:9000"]' '# dashboard_listen = ["tailscale0:9000", "127.0.0.1:9000"]' '# http_listen = [":80"]' '# https_listen = [":443"]' '# router_disabled = false' "# data_dir = \"$data\"" '# dashboard_domain = "deploy.example.com" # exposes the panel via the proxy too' '# acme_email = "admin@example.com"' '# acme_directory = "https://acme-v02.api.letsencrypt.org/directory"' '# socket_path = "/run/startship/startship.sock"' |
        runuser -u startship -- sh -c 'umask 027; cat > "$1"' sh "$config"
fi
# Explicit options are written after the wizard, so they take precedence over its answers.
run_setup() { runuser -u startship -- env HOME="$data" XDG_CONFIG_HOME="$data/.config" STARTSHIP_SERVER= /usr/local/bin/startship setup --target config --config "$config" "$@"; }
if [ "$first_install" = 1 ] && [ -n "$setup_mode" ]; then
    section 'Setting up Startship'
    run_setup --non-interactive --mode "$setup_mode" || die 'startship setup failed'
    dashboard_summary='Dashboard: configured by startship setup (see configuration below)'
fi
configure "$config" 1 runuser -u startship -- || die "could not write settings to $config"
install -d -m 0755 /etc/systemd/system
printf '%s\n' '[Unit]' 'Description=Startship deployment daemon' 'After=network-online.target docker.service' 'Wants=network-online.target docker.service' '' '[Service]' 'Type=simple' 'User=startship' 'Group=startship' 'RuntimeDirectory=startship' 'RuntimeDirectoryMode=0750' 'SupplementaryGroups=docker' 'EnvironmentFile=/etc/startship/startshipd.env' 'WorkingDirectory=/var/lib/startship' 'Environment=STARTSHIP_UPDATE_REQUEST=/var/lib/startship/update/request.json' 'Environment=STARTSHIP_UPDATE_STATUS=/var/lib/startship/update/status.json' 'ExecStart=/usr/local/bin/startshipd' 'AmbientCapabilities=CAP_NET_BIND_SERVICE' 'CapabilityBoundingSet=CAP_NET_BIND_SERVICE' 'Restart=on-failure' 'RestartSec=5' '' '[Install]' 'WantedBy=multi-user.target' > /etc/systemd/system/startshipd.service
# The daemon cannot replace root-owned binaries; it queues a request that this root-only updater applies.
sed -i "s/^AmbientCapabilities=.*/AmbientCapabilities=$caps/; s/^CapabilityBoundingSet=.*/CapabilityBoundingSet=$caps/" /etc/systemd/system/startshipd.service
printf '%s\n' '[Unit]' 'Description=Startship update request watcher' '' '[Path]' 'PathExists=/var/lib/startship/update/request.json' 'Unit=startship-update.service' '' '[Install]' 'WantedBy=multi-user.target' > /etc/systemd/system/startship-update.path
printf '%s\n' '[Unit]' 'Description=Install the Startship release requested from the dashboard or CLI' 'After=network-online.target' 'Wants=network-online.target' '' '[Service]' 'Type=oneshot' 'Environment=STARTSHIP_UPDATE_REQUEST=/var/lib/startship/update/request.json' 'Environment=STARTSHIP_UPDATE_STATUS=/var/lib/startship/update/status.json' 'ExecStart=/usr/local/bin/startship update apply-request' > /etc/systemd/system/startship-update.service
# The data directory may be overridden on first install.
sed -i "s|/var/lib/startship|$data|g" /etc/systemd/system/startshipd.service /etc/systemd/system/startship-update.path /etc/systemd/system/startship-update.service
if [ "$start" = 0 ]; then
    if [ -d /run/systemd/system ]; then systemctl daemon-reload; fi
    status='Services were not started (--no-start).'
elif [ -d /run/systemd/system ]; then
    detail 'Starting systemd services...'
    systemctl daemon-reload
    systemctl --quiet enable --now startshipd.service startship-update.path
    systemctl restart startshipd.service
    status=''
else
    status='Services were not started because systemd is not running.'
fi
printf '\n%sStartship installed%s\n' "$success" "$reset"
detail "$dashboard_summary" "Data:          $data" "Database:      PostgreSQL container $db_container (no network access)" "Configuration: $config" "Environment:   $env_file"
if [ -n "$status" ]; then
    section 'Start the services'
    detail "$status" 'Run when systemd is available:' '  sudo systemctl enable --now startshipd.service startship-update.path'
fi
setup_status=''
if [ -z "$status" ]; then
    socket=${STARTSHIP_SOCKET:-/run/startship/startship.sock}
    tries=0
    while [ "$tries" -lt 10 ]; do
        if setup_status=$(curl --silent --fail --max-time 0.5 --unix-socket "$socket" http://localhost/api/setup); then
            break
        fi
        tries=$((tries + 1))
        sleep 0.5
    done
fi
case "$setup_status" in
    *'"token_required":true'*|'')
        section 'First sign-in'
        if [ -n "$setup_status" ] && [ "$setup" = auto ] && [ -t 1 ]; then
            STARTSHIP_SOCKET="$socket" /usr/local/bin/startship setup token || detail 'Could not read the setup code yet.'
        else
            detail 'Once the daemon is ready, get the setup code from your local terminal.'
        fi
        detail 'Show the code and dashboard URLs:  sudo startship setup token' \
               'Generate a new code:               sudo startship setup token --regenerate'
        ;;
esac
section 'Change settings later'
detail 'Re-run the setup wizard against the running daemon:' '  sudo startship setup'
section 'CLI access'
detail 'Local: root and members of the startship group do not need to log in.' \
    '  sudo usermod -aG startship USER  (then sign out and back in)' \
    'Remote: startship login URL'
