#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Creates the Docker objects the tests expect, or removes them:
#   - Compose project "demo": web (logs on stdout and stderr), worker, oneshot
#   - container "solo-tty" (TTY, outside any project)
#   - container "created-only" (never started)
#
#   ./demo.sh up | down

set -eu
cd "$(dirname "$0")"
IMAGE=busybox:1.37

case "${1:-}" in
    up)
        docker compose -p demo -f compose.yaml up -d
        docker run -d -t --name solo-tty -e DEMO_SECRET=hunter2 "$IMAGE" \
            sh -c 'while true; do date; sleep 2; done'
        docker create --name created-only "$IMAGE" true
        ;;
    down)
        docker compose -p demo -f compose.yaml down
        docker rm -f solo-tty created-only
        ;;
    *)
        echo "usage: $0 up|down" >&2
        exit 2
        ;;
esac
