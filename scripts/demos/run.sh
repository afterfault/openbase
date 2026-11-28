#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# run.sh: rebuild every demo clip and screenshot from scratch ("make demos").
#
# It builds the images (skip with DEMOS_SKIP_BUILD=1), starts a throwaway stack
# (stack.sh), runs each scripted scene against the public API, SDK and MCP,
# encodes the media into docs/media/demos and stops the stack. No model is
# called and no model API key is used. Needs Linux with Docker, Xvfb, kitty,
# ffmpeg, xdotool, xsetroot, node, bun, jq and curl.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../.." && pwd)
export DEMOS_TAG=${DEMOS_TAG:-demos}
export DEMOS_WORK=${DEMOS_WORK:-$root/.demos-work}
media=${DEMOS_MEDIA:-$root/docs/media/demos}
out=$DEMOS_WORK/out
scenes=${DEMOS_SCENES:-hero term mcp handoff api shots term-shot}

missing=()
for c in docker ffmpeg ffprobe Xvfb kitty xdotool xsetroot node bun jq curl go; do
  command -v "$c" >/dev/null || missing+=("$c")
done
[ ${#missing[@]} -eq 0 ] || { echo "run.sh: missing: ${missing[*]}" >&2; exit 1; }

cd "$root"
make build
if [ -z "${DEMOS_SKIP_BUILD:-}" ]; then
  make image BROWSER_IMAGE="openbase/browser:$DEMOS_TAG" FUNCTION_IMAGE="openbase/functions:$DEMOS_TAG"
  make image-server SERVER_IMAGE="openbase/openbase:$DEMOS_TAG"
fi

cd "$here"
bun install --frozen-lockfile
# Without DEMOS_CHROMIUM, use the Chromium build that playwright-core expects.
[ -n "${DEMOS_CHROMIUM:-}" ] || bunx playwright-core install chromium

if [ -z "${DEMOS_KEEP_STACK:-}" ]; then trap '"$here/stack.sh" down' EXIT; fi
"$here/stack.sh" up
export DEMOS_ENV=$DEMOS_WORK/stack/demo.env
mkdir -p "$out"
for scene in $scenes; do
  echo "== $scene"
  node "$here/$scene.mjs" "$out"
done
bash "$here/encode.sh" "$out" "$media"
