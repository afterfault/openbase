#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Runs fetch-cache.mjs against a fresh Chromium from the browser image per
# mode and appends the rows, with provenance, to fetch-cache.jsonl.
# Usage: bench/diet/fetch-cache.sh <browser image> [cdp port] [fixture port]
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
image="${1:?browser image}"; cdp="${2:-19801}"; fixture="${3:-19802}"
name="openbase-fetchcache-$$"
commit="$(git rev-parse --short HEAD)"; host="${OPENBASE_BENCH_HOST:-$(hostname)}"
image_id="$(docker image inspect "$image" --format '{{.Id}}')"
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
for mode in none fetch-request fetch-types fetch-response cache-disabled; do
  # Host networking: Chromium 156 binds remote debugging to loopback only.
  # --no-sandbox only because this throwaway container has no seccomp
  # profile; it does not change caching.
  docker run -d --rm --name "$name" --network host --shm-size 512m --entrypoint /usr/lib/chromium/chromium "$image" \
    --headless=new --no-sandbox --remote-debugging-port="$cdp" --user-data-dir=/tmp/p --no-first-run about:blank >/dev/null
  for _ in $(seq 1 40); do curl -sf "127.0.0.1:$cdp/json/version" >/dev/null && break; sleep 0.25; done
  row="$(timeout 90 node fetch-cache.mjs "127.0.0.1:$cdp" "$fixture" "$mode")"
  docker rm -f "$name" >/dev/null
  node -e 'const r=JSON.parse(process.argv[1]);Object.assign(r,{host:process.argv[2],commit:process.argv[3],image:process.argv[4],at:new Date().toISOString()});console.log(JSON.stringify(r))' "$row" "$host" "$commit" "$image_id" | tee -a fetch-cache.jsonl
done
