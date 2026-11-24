#!/bin/sh
set -eu
# Docker installations use different socket groups. Drop privileges before
# reading configuration or starting the server.
if [ "$(id -u)" = 0 ]; then
    exec su-exec "65532:$(stat -c %g /var/run/docker.sock)" "$0" "$@"
fi
if [ -z "$OPENBASE_SECRET_KEY" ]; then
    key=/var/lib/openbase/signing-secret
    if [ ! -s "$key" ]; then
        umask 077
        candidate=$(mktemp /var/lib/openbase/.signing-secret.XXXXXX)
        trap 'rm -f "$candidate"' EXIT
        od -An -N32 -tx1 /dev/urandom | tr -d ' \n' > "$candidate"
        ln "$candidate" "$key" || test -s "$key"
        rm -f "$candidate"
        trap - EXIT
    fi
    OPENBASE_SECRET_KEY=$(cat "$key")
    export OPENBASE_SECRET_KEY
fi
exec openbase serve
