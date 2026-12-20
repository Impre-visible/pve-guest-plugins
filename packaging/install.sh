#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Installs pve-guest-plugins on a Proxmox VE node. Run it as root from an
# unpacked release directory (made by "make dist").
#
#   ./install.sh [--no-apt-hook]
#
# What it changes on the node:
#   /usr/lib/pve-guest-plugins/                 daemon and plugins
#   /usr/sbin/pve-guest-plugins-ui              adds/removes the loader line
#   /etc/systemd/system/pve-guest-pluginsd.service
#   /etc/apt/apt.conf.d/80pve-guest-plugins     unless --no-apt-hook
#   /usr/share/pve-manager/index.html.tpl       three lines between markers
#   /var/lib/pve-guest-plugins/                 install record, template backup
# uninstall.sh undoes all of it.

set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
STATE=/var/lib/pve-guest-plugins
TPL=/usr/share/pve-manager/index.html.tpl
UI=/usr/sbin/pve-guest-plugins-ui
UNIT=pve-guest-pluginsd
APT_HOOK=/etc/apt/apt.conf.d/80pve-guest-plugins
PORT=8106

say() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

with_apt_hook=yes
for arg in "$@"; do
    case "$arg" in
        --no-apt-hook) with_apt_hook=no ;;
        -h | --help)
            sed -n '3,19p' "$0"
            exit 0
            ;;
        *) die "unknown option: $arg" ;;
    esac
done

# --- checks -----------------------------------------------------------------

[ "$(id -u)" = 0 ] || die "run this as root"
[ -f "$TPL" ] || die "$TPL not found: is this a Proxmox VE node?"
command -v pveversion >/dev/null 2>&1 || die "pveversion not found: is this a Proxmox VE node?"
[ -x "$HERE/files/usr/lib/pve-guest-plugins/pve-guest-pluginsd" ] ||
    die "$HERE/files is incomplete: run this from a directory made by 'make dist'"

version=$(pveversion | sed -n 's|^pve-manager/\([0-9][0-9]*\)\.\([0-9][0-9]*\).*|\1 \2|p')
[ -n "$version" ] || die "cannot read the pve-manager version from: $(pveversion)"
set -- $version
if [ "$1" -ne 9 ] || [ "$2" -lt 2 ]; then
    die "pve-manager $1.$2: this prototype supports Proxmox VE 9.2 and later 9.x"
fi
say "Proxmox VE $(pveversion)"

if ss -Hltn "sport = :$PORT" 2>/dev/null | grep -q . && ! systemctl is-active --quiet "$UNIT"; then
    die "something already listens on port $PORT: $(ss -Hltnp "sport = :$PORT")"
fi

if [ -S /var/run/docker.sock ]; then
    say "Docker socket found"
else
    warn "no /var/run/docker.sock: the Docker plugin will report errors until Docker runs on this node"
fi

# --- files ------------------------------------------------------------------

mkdir -p "$STATE"
chmod 0700 "$STATE"

say "installing files"
list=$(mktemp)
(cd "$HERE/files" && find . -type f | sed 's|^\./|/|' | sort) >"$list"
while IFS= read -r f; do
    install -D -o root -g root -m "$(stat -c %a "$HERE/files$f")" "$HERE/files$f" "$f"
    echo "  $f"
done <"$list"
if [ "$with_apt_hook" = yes ]; then
    install -D -o root -g root -m 0644 "$HERE/apt/80pve-guest-plugins" "$APT_HOOK"
    echo "$APT_HOOK" >>"$list"
    echo "  $APT_HOOK"
fi
mv "$list" "$STATE/installed-files"

# --- daemon -----------------------------------------------------------------

say "starting $UNIT"
systemctl daemon-reload
systemctl enable --quiet "$UNIT"
systemctl restart "$UNIT"

ok=no
for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
    if curl -sfk --noproxy '*' --max-time 2 "https://127.0.0.1:$PORT/api/v1/info" >/dev/null 2>&1; then
        ok=yes
        break
    fi
    sleep 0.5
done
if [ "$ok" != yes ]; then
    journalctl -u "$UNIT" -n 30 --no-pager >&2 || true
    die "$UNIT does not answer on port $PORT; the web UI was not changed"
fi
curl -sfk --noproxy '*' "https://127.0.0.1:$PORT/api/v1/info"
echo

# --- web UI -----------------------------------------------------------------

if [ "$("$UI" status)" = disabled ]; then
    cp -p "$TPL" "$STATE/index.html.tpl.orig"
    sha256sum "$TPL" >"$STATE/index.html.tpl.sha256"
    if command -v dpkg >/dev/null 2>&1; then
        dpkg --verify pve-manager >"$STATE/dpkg-verify.before" 2>&1 || true
    fi
fi
"$UI" enable

host=$(hostname -f 2>/dev/null || hostname)
cat <<EOF

Done. Next steps:
  1. In the browser you use for Proxmox VE, open https://$host:$PORT/ once
     (or the IP address you use for port 8006) and accept the certificate.
     It is the certificate of port 8006; Firefox asks again per port.
  2. Reload the Proxmox VE web interface without cache (Ctrl+Shift+R).

Daemon logs:   journalctl -u $UNIT -f
Loader state:  type PVEGuestPlugins in the browser console
Uninstall:     $HERE/uninstall.sh
EOF
