#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Compares the browser image's pinned Chromium major version with the current
# Chrome stable release for Linux (Google's Version History API) and fails
# when the pin is more than CHROMIUM_MAX_BEHIND (default 1) majors behind.
# Every image flavor next to it (Dockerfile.*, e.g. Dockerfile.headless-shell)
# must pin the same CHROMIUM and SNAPSHOT; a flavor that differs also fails.
# Exit codes: 0 current enough, 1 too far behind or flavors disagree, 2 the
# check itself failed.
# See docs/browser-image.md, "Keeping Chromium current".
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
dockerfile="${CHROMIUM_DOCKERFILE:-images/browser/Dockerfile}"
max_behind="${CHROMIUM_MAX_BEHIND:-1}"
api="${CHROME_VERSIONS_URL:-https://versionhistory.googleapis.com/v1/chrome/platforms/linux/channels/stable/versions}"

broken() { printf 'chromium-freshness: %s\n' "$*" >&2; exit 2; }
[[ "$max_behind" =~ ^[0-9]+$ ]] || broken "CHROMIUM_MAX_BEHIND must be a whole number"
[[ -f "$dockerfile" ]] || broken "$dockerfile does not exist"

pinned="$(sed -nE 's/^ARG CHROMIUM=([^[:space:]]+).*/\1/p' "$dockerfile")"
[[ "$pinned" =~ ^([0-9]+)\.[0-9]+\.[0-9]+\.[0-9]+ ]] || broken "no ARG CHROMIUM=<version> pin in $dockerfile"
pinned_major="${BASH_REMATCH[1]}"
snapshot="$(sed -nE 's/^ARG SNAPSHOT=([^[:space:]]+).*/\1/p' "$dockerfile")"

drift=()
for flavor in "$dockerfile".*; do
  [[ -f "$flavor" ]] || continue
  # Dockerfile.dockerignore and Dockerfile.<flavor>.dockerignore are the build
  # contexts' ignore files, not image flavors.
  [[ "$flavor" == *.dockerignore ]] && continue
  flavor_pin="$(sed -nE 's/^ARG CHROMIUM=([^[:space:]]+).*/\1/p' "$flavor")"
  flavor_snapshot="$(sed -nE 's/^ARG SNAPSHOT=([^[:space:]]+).*/\1/p' "$flavor")"
  if [[ "$flavor_pin" != "$pinned" || "$flavor_snapshot" != "$snapshot" ]]; then
    drift+=("$flavor pins CHROMIUM=${flavor_pin:-none} SNAPSHOT=${flavor_snapshot:-none}, $dockerfile pins CHROMIUM=$pinned SNAPSHOT=${snapshot:-none}")
  fi
done

body="$(curl -fsS --retry 3 --retry-delay 5 --max-time 30 "$api?pageSize=10")" ||
  broken "could not read Chrome stable versions from $api"
stable="$(grep -oE '"version"[[:space:]]*:[[:space:]]*"[0-9]+(\.[0-9]+){3}"' <<<"$body" |
  grep -oE '[0-9]+(\.[0-9]+){3}' | sort -t. -k1,1n -k2,2n -k3,3n -k4,4n | tail -n 1)" || true
[[ -n "$stable" ]] || broken "no Chrome stable version in the response from $api"
stable_major="${stable%%.*}"

behind=$((stable_major - pinned_major))
(( behind > 0 )) || behind=0
summary="Pinned Chromium $pinned (major $pinned_major); Chrome stable $stable (major $stable_major): $behind major(s) behind, limit $max_behind."
printf '%s\n' "$summary"
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then printf '%s\n' "$summary" >> "$GITHUB_STEP_SUMMARY"; fi
status=0
for line in "${drift[@]}"; do
  printf 'chromium-freshness: image flavors disagree: %s\n' "$line" >&2
  status=1
done
if (( behind > max_behind )); then
  printf 'chromium-freshness: Chromium is too far behind; bump CHROMIUM and SNAPSHOT in %s (docs/browser-image.md, "Updating Chromium")\n' "$dockerfile" >&2
  status=1
fi
exit "$status"
