#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Moves the browser images' Chromium pin (ARG CHROMIUM and ARG SNAPSHOT in
# images/browser/Dockerfile and every flavor next to it) to the newest Debian
# trixie-security build that the Debian snapshot archive has at one version
# for chromium, chromium-common and chromium-headless-shell on every image
# architecture (CHROMIUM_ARCHES, default "amd64 arm64"). A version one
# architecture lacks is skipped, so the images never ship different Chromium
# builds per architecture. It never moves the pin backwards.
#
# The snapshot is CHROMIUM_SNAPSHOT (default: yesterday 00:00 UTC, a time the
# archive has finished importing, so the same timestamp always resolves to
# the same packages). Every version and timestamp is checked against a strict
# pattern before it is written; apt then verifies the packages' signatures
# when the image is built.
#
# Exit codes: 0 the pin was moved (the new pin is printed), 3 nothing newer on
# every architecture, 2 the check itself failed.
# See docs/browser-image.md, "Keeping Chromium current".
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
dockerfile="${CHROMIUM_DOCKERFILE:-images/browser/Dockerfile}"
doc="${CHROMIUM_DOC:-docs/browser-image.md}"
archive="${DEBIAN_SNAPSHOT_URL:-https://snapshot.debian.org/archive/debian-security}"
snapshot="${CHROMIUM_SNAPSHOT:-$(date -u -d yesterday +%Y%m%dT000000Z)}"
read -r -a arches <<<"${CHROMIUM_ARCHES:-amd64 arm64}"
packages=(chromium chromium-common chromium-headless-shell)
version_re='^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+-[0-9]+(~deb13u[0-9]+)?$'

broken() { printf 'chromium-bump: %s\n' "$*" >&2; exit 2; }
[[ "$snapshot" =~ ^[0-9]{8}T[0-9]{6}Z$ ]] || broken "CHROMIUM_SNAPSHOT must look like 20261128T060000Z, got '$snapshot'"
(( ${#arches[@]} > 0 )) || broken "CHROMIUM_ARCHES is empty"
for arch in "${arches[@]}"; do
  [[ "$arch" =~ ^[a-z0-9]+$ ]] || broken "bad architecture '$arch' in CHROMIUM_ARCHES"
done
[[ -f "$dockerfile" ]] || broken "$dockerfile does not exist"
command -v dpkg >/dev/null || broken "dpkg is needed to compare Debian versions"
command -v xz >/dev/null || broken "xz is needed to read the archive's package lists"

pinned="$(sed -nE 's/^ARG CHROMIUM=([^[:space:]]+).*/\1/p' "$dockerfile")"
pinned_snapshot="$(sed -nE 's/^ARG SNAPSHOT=([^[:space:]]+).*/\1/p' "$dockerfile")"
[[ "$pinned" =~ $version_re ]] || broken "no valid ARG CHROMIUM pin in $dockerfile"
[[ "$pinned_snapshot" =~ ^[0-9]{8}T[0-9]{6}Z$ ]] || broken "no valid ARG SNAPSHOT pin in $dockerfile"

# Lines "arch<TAB>package<TAB>version" for every chromium package in the
# snapshot. The version is the whole field, so a value with spaces in it is
# checked as a whole (and refused), not cut to its first word.
listing="$(mktemp)"
trap 'rm -f "$listing"' EXIT
for arch in "${arches[@]}"; do
  url="$archive/$snapshot/dists/trixie-security/main/binary-$arch/Packages.xz"
  # Redirects (snapshot.debian.org answers with one to /file/<hash>) stay on HTTPS.
  body="$(curl -fsSL --proto '=https,file' --proto-redir '=https' --retry 3 --retry-delay 5 --max-time 300 "$url" | xz -dc)" ||
    broken "could not read $url"
  awk -v arch="$arch" '
    /^Package: / { pkg = substr($0, 10) }
    /^Version: / && (pkg == "chromium" || pkg == "chromium-common" || pkg == "chromium-headless-shell") { print arch "\t" pkg "\t" substr($0, 10) }
    /^$/ { pkg = "" }' <<<"$body" >>"$listing"
done

# Newest version per architecture, for the message, and the versions every
# architecture has for every package.
need=$(( ${#arches[@]} * ${#packages[@]} ))
candidates=()
while read -r version; do
  if [[ ! "$version" =~ $version_re ]]; then
    printf 'chromium-bump: ignoring malformed version %q\n' "$version" >&2
    continue
  fi
  have="$(awk -F '\t' -v v="$version" '$3 == v { print $1, $2 }' "$listing" | sort -u | wc -l)"
  (( have == need )) && candidates+=("$version")
done < <(awk -F '\t' '{ print $3 }' "$listing" | sort -u)

newest=""
for version in "${candidates[@]}"; do
  if [[ -z "$newest" ]] || dpkg --compare-versions "$version" gt "$newest"; then newest="$version"; fi
done
for arch in "${arches[@]}"; do
  top=""
  while read -r version; do
    [[ "$version" =~ $version_re ]] || continue
    if [[ -z "$top" ]] || dpkg --compare-versions "$version" gt "$top"; then top="$version"; fi
  done < <(awk -F '\t' -v a="$arch" '$1 == a && $2 == "chromium" { print $3 }' "$listing")
  printf 'Snapshot %s, %s: newest chromium %s\n' "$snapshot" "$arch" "${top:-none}"
done

if [[ -z "$newest" ]] || ! dpkg --compare-versions "$newest" gt "$pinned"; then
  printf 'Pinned %s; newest on every architecture (%s) with all of %s: %s. Nothing to do.\n' \
    "$pinned" "${arches[*]}" "${packages[*]}" "${newest:-none}"
  exit 3
fi

# The pinned values passed version_re and the snapshot pattern, so they hold
# only [0-9A-Za-z.~-]; escape the dots for sed.
esc() { sed 's/[.]/\\./g' <<<"$1"; }
files=("$dockerfile")
for flavor in "$dockerfile".*; do
  [[ -f "$flavor" && "$flavor" != *.dockerignore ]] && files+=("$flavor")
done
for f in "${files[@]}"; do
  sed -i -E -e "s/^ARG CHROMIUM=.*/ARG CHROMIUM=$newest/" -e "s/^ARG SNAPSHOT=.*/ARG SNAPSHOT=$snapshot/" "$f"
done
if [[ -f "$doc" ]]; then
  sed -i -E -e "s/Chromium \`$(esc "$pinned")\` \(trixie-security, snapshot \`$(esc "$pinned_snapshot")\`\)/Chromium \`$newest\` (trixie-security, snapshot \`$snapshot\`)/" \
    -e "s#snapshot\.debian\.org/package/chromium/$(esc "$pinned")/#snapshot.debian.org/package/chromium/$newest/#" "$doc"
fi
printf 'Moved Chromium from %s (snapshot %s) to %s (snapshot %s) in %s.\n' "$pinned" "$pinned_snapshot" "$newest" "$snapshot" "${files[*]}"
