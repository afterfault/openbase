#!/usr/bin/env bash
# Compares the browser image's pinned Chromium major version with the current
# Chrome stable release for Linux (Google's Version History API) and fails
# when the pin is more than CHROMIUM_MAX_BEHIND (default 1) majors behind.
# Exit codes: 0 current enough, 1 too far behind, 2 the check itself failed.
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
if (( behind > max_behind )); then
  printf 'chromium-freshness: Chromium is too far behind; bump CHROMIUM and SNAPSHOT in %s (docs/browser-image.md, "Updating Chromium")\n' "$dockerfile" >&2
  exit 1
fi
