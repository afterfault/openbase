#!/bin/sh
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

set -eu
# Docker installations use different socket groups. Drop privileges before
# reading configuration or starting the server.
if [ "$(id -u)" = 0 ]; then
    exec su-exec "65532:$(stat -c %g /var/run/docker.sock)" "$0" "$@"
fi
# secret NAME FILE generates a random value once and keeps it in the volume.
secret() {
    file=/var/lib/openbase/$2
    if [ ! -s "$file" ]; then
        umask 077
        candidate=$(mktemp /var/lib/openbase/.secret.XXXXXX)
        trap 'rm -f "$candidate"' EXIT
        od -An -N32 -tx1 /dev/urandom | tr -d ' \n' > "$candidate"
        ln "$candidate" "$file" || test -s "$file"
        rm -f "$candidate"
        trap - EXIT
    fi
    value=$(cat "$file")
    eval "$1=\$value"
    export "$1"
}
if [ -z "$OPENBASE_SECRET_KEY" ]; then
    secret OPENBASE_SECRET_KEY signing-secret
fi
# The dashboard signs in with the admin key. Set OPENBASE_ADMIN_KEY=off to
# disable the admin API and dashboard sign-in.
case "${OPENBASE_ADMIN_KEY:-}" in
"") secret OPENBASE_ADMIN_KEY admin-key ;;
off)
    OPENBASE_ADMIN_KEY=
    export OPENBASE_ADMIN_KEY
    ;;
esac
exec openbase serve
