#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Keeps the release version in one place across the deploy manifests.
#   release-version.sh set vX.Y.Z   writes the version into the Helm chart
#                                   (version X.Y.Z, appVersion vX.Y.Z) and the
#                                   operator manifest's image tag, the npm
#                                   wrapper and the MCP Registry server.json
#   release-version.sh check        fails unless they all agree
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
chart=deploy/helm/openbase/Chart.yaml
operator=deploy/operator/operator.yaml
cli_pkg=packages/cli/package.json
server_json=server.json
tag_pattern='^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$'
fail() { printf 'release-version: %s\n' "$*" >&2; exit 1; }

field() { sed -nE "s/^$1:[[:space:]]*\"?([^\"[:space:]]+)\"?[[:space:]]*$/\\1/p" "$chart"; }
server_versions() { sed -nE 's/^[[:space:]]*"version":[[:space:]]*"([^"]+)".*/\1/p' "$server_json"; }
cli_version() { sed -nE 's/^[[:space:]]*"version":[[:space:]]*"([^"]+)".*/\1/p' "$cli_pkg" | head -n 1; }

case "${1:-}" in
  set)
    tag="${2:-}"
    [[ "$tag" =~ $tag_pattern ]] || fail "usage: $0 set vX.Y.Z (got '$tag')"
    sed -i -E "s/^version:.*/version: ${tag#v}/; s/^appVersion:.*/appVersion: \"$tag\"/" "$chart"
    sed -i -E "s#(image: ghcr\.io/afterfault/openbase):[^[:space:]]+#\\1:$tag#" "$operator"
    sed -i -E "s/^([[:space:]]*\"version\":[[:space:]]*\")[^\"]+(\")/\\1${tag#v}\\2/" "$cli_pkg"
    sed -i -E "s/^([[:space:]]*\"version\":[[:space:]]*\")[^\"]+(\")/\\1${tag#v}\\2/" "$server_json"
    "$0" check
    ;;
  check)
    version="$(field version)"
    app="$(field appVersion)"
    [[ "$app" =~ $tag_pattern ]] || fail "$chart appVersion '$app' is not a release tag (vX.Y.Z)"
    [[ "v$version" == "$app" ]] || fail "$chart version '$version' does not match appVersion '$app'"
    cli_ver="$(cli_version)"
    [[ "$cli_ver" == "$version" ]] || fail "$cli_pkg version '$cli_ver' does not match $chart version '$version'"
    while IFS= read -r v; do
      [[ "$v" == "$version" ]] || fail "$server_json version '$v' does not match $chart version '$version'"
    done <<<"$(server_versions)"
    images="$(grep -E 'image: ghcr\.io/afterfault/' "$operator" | sed -E 's/.*image:[[:space:]]*//' | sort -u)"
    [[ -n "$images" ]] || fail "$operator has no OpenBase image"
    while IFS= read -r image; do
      [[ "$image" == "ghcr.io/afterfault/openbase:$app" ]] || fail "$operator runs $image, expected ghcr.io/afterfault/openbase:$app"
    done <<<"$images"
    printf 'release-version: %s\n' "$app"
    ;;
  *) fail "usage: $0 set vX.Y.Z | check" ;;
esac
