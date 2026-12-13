#!/bin/sh
set -eu
umask 077

endpoint=$1
ca=$2
peer=$3

die() { printf '%s\n' "$1" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "Run this command in a root shell."
[ "$(uname -s)" = Linux ] || die "Startship agents require Linux."
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64) arch=arm64 ;;
  *) die "Startship agents require amd64 or arm64." ;;
esac
command -v systemctl >/dev/null || die "systemd is required."
systemctl show-environment >/dev/null || die "systemd must be running."
docker --host unix:///var/run/docker.sock info >/dev/null 2>&1 || die "Docker must be running on its local Unix socket."

state=/var/lib/startship-agent
bin=/usr/local/bin/startship-agent
unit=/etc/systemd/system/startship-agent.service
[ ! -e "$state" ] && [ ! -e "$bin" ] && [ ! -e "$unit" ] || die "An existing agent installation or state directory was found."
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
fetch() {
  curl -q --noproxy '*' --proto '=https' -fsS --max-time 90 --cacert "$ca" --capath "$d" "$@"
}
if [ -n "$peer" ]; then
  host=${endpoint#https://}
  case "$host" in
    *:*) port=${host##*:}; host=${host%:*} ;;
    *) port=443 ;;
  esac
  fetch --interface if!tailscale0 --resolve "$host:$port:$peer" -D "$d/headers" -o "$d/agent" "$endpoint/join/agent/$arch"
else
  fetch -D "$d/headers" -o "$d/agent" "$endpoint/join/agent/$arch"
fi
digest=$(awk 'tolower($1)=="x-startship-checksum:" { sub(/\r$/, "", $2); print $2 }' "$d/headers")
case "$digest" in ""|*[!0-9a-f]*) die "Invalid agent checksum." ;; esac
[ "${#digest}" = 64 ] || die "Invalid agent checksum."
printf '%s  %s\n' "$digest" "$d/agent" | sha256sum -c -
chmod 700 "$d/agent"
"$d/agent" -data "$d/state" -join "$endpoint" -join-ca "$ca" -join-tailnet-peer "$peer"

install -d -m 0700 "$state"
install -m 0600 "$d/state/identity.json" "$state/identity.json"
install -m 0755 "$d/agent" "$bin"
install -m 0644 /dev/stdin "$unit" <<'UNIT'
[Unit]
Description=Startship execution agent
After=network-online.target docker.service tailscaled.service
Wants=network-online.target
Requires=docker.service

[Service]
ExecStart=/usr/local/bin/startship-agent
Restart=on-failure
RestartSec=5
UMask=0077
StateDirectory=startship-agent
StateDirectoryMode=0700
Environment=DOCKER_CONFIG=/var/lib/startship-agent/docker
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=full
ReadWritePaths=/usr/local/bin
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now startship-agent
