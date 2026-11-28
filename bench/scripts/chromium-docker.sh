#!/bin/bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Local Stagehand baseline on the OpenBase browser image's own Chromium (the
# same build and /usr/bin/chromium launcher the agent uses), headful under its
# own Xvfb. Host network, so --remote-debugging-port binds the host loopback.
# The session's temp directory (profile, downloads, upload) is mounted at the
# same path, and so is Stagehand's extension (it loads it over CDP).
# Runs as root in the container, so Stagehand adds --no-sandbox.
# usage: STAGEHAND_CHROME_PATH=bench/scripts/chromium-docker.sh (see docs/tasks.md)
set -u
img=${EVALS_LOCAL_IMAGE:-openbase/browser:evals}
dir=""
ext=${STAGEHAND_EXTENSION_DIRECTORY_PATH:-$(cd "$(dirname "$0")/../../tasks" && pwd)/node_modules/@browserbasehq/stagehand/dist/extension}
for a in "$@"; do case "$a" in --user-data-dir=*) dir=$(dirname "${a#--user-data-dir=}");; esac; done
[ -n "$dir" ] || { echo "no --user-data-dir" >&2; exit 2; }
# Playwright's CDP client (isLocal) points downloads at its own artifacts
# directory under TMPDIR, so mount all of TMPDIR when the profile sits in it.
mnt=$dir; case "$dir" in "${TMPDIR:-/nonexistent}"/*) mnt=$TMPDIR;; esac
name=evals-lc-$$-$RANDOM
disp=$((200 + RANDOM % 700))
cleanup() { docker rm -f "$name" >/dev/null 2>&1; }
trap cleanup EXIT TERM INT HUP
docker run --rm --name "$name" --label evals-local-chromium=1 --network host --user 0:0 \
  --memory 3g --shm-size 1g -v "$mnt:$mnt" -v "${ext%/}:${ext%/}:ro" -e HOME=/tmp -e LANG=en_US.UTF-8 -e LANGUAGE=en-US \
  --entrypoint sh "$img" -c 'Xvfb :'$disp' -screen 0 1440x1000x24 -nolisten tcp >/dev/null 2>&1 & export DISPLAY=:'$disp'; sleep 0.5; exec /usr/bin/chromium "$@"' sh "$@" &
wait $!
