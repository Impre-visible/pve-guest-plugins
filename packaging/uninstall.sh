#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Removes everything install.sh added to the node.
#
#   ./uninstall.sh

set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
STATE=/var/lib/pve-guest-plugins
TPL=/usr/share/pve-manager/index.html.tpl
UI=/usr/sbin/pve-guest-plugins-ui
UNIT=pve-guest-pluginsd
APT_HOOK=/etc/apt/apt.conf.d/80pve-guest-plugins

say() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

[ "$(id -u)" = 0 ] || die "run this as root"

# The apt hook first, so that no package run puts the line back meanwhile.
rm -f "$APT_HOOK"

say "removing the loader from $TPL"
if [ -x "$UI" ]; then
    "$UI" disable
elif [ -x "$HERE/files$UI" ]; then
    "$HERE/files$UI" disable
else
    die "$UI not found: cannot remove the loader line"
fi

if [ -f "$STATE/index.html.tpl.sha256" ]; then
    if sha256sum --check --status "$STATE/index.html.tpl.sha256"; then
        say "the template is byte-identical to the one before installation"
    else
        warn "the template differs from the one saved at installation (a pve-manager upgrade or another tool changed it); the pve-guest-plugins lines are gone in any case"
    fi
fi

say "stopping $UNIT"
systemctl disable --now "$UNIT" >/dev/null 2>&1 || true

say "removing files"
if [ -f "$STATE/installed-files" ]; then
    while IFS= read -r f; do
        case "$f" in
            /usr/lib/pve-guest-plugins/* | /usr/sbin/pve-guest-plugins-ui | \
                /etc/systemd/system/pve-guest-pluginsd.service | "$APT_HOOK")
                rm -f "$f" && echo "  $f"
                ;;
            *) warn "not removing unexpected path $f" ;;
        esac
    done <"$STATE/installed-files"
fi
rm -rf /usr/lib/pve-guest-plugins
rm -f /etc/systemd/system/pve-guest-pluginsd.service /usr/sbin/pve-guest-plugins-ui
systemctl daemon-reload
systemctl reset-failed "$UNIT" >/dev/null 2>&1 || true

before=""
[ -f "$STATE/dpkg-verify.before" ] && before=$(cat "$STATE/dpkg-verify.before")
rm -rf "$STATE"

if command -v dpkg >/dev/null 2>&1; then
    say "dpkg --verify pve-manager (no output means every file is as shipped)"
    dpkg --verify pve-manager || true
    if [ -n "$before" ]; then
        say "it already reported this before installation:"
        printf '%s\n' "$before"
    fi
fi
say "done; reload the web interface (Ctrl+Shift+R)"
