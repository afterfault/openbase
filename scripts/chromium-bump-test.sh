#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Checks scripts/chromium-bump.sh against a fake snapshot archive on disk:
# it moves the pin (Dockerfile, flavor, doc) when every architecture has the
# new version for all three packages; it leaves everything alone when one
# architecture or one package lags, when the archive's newest is the pin or
# older, and when the archive offers a version with shell or sed syntax in
# it; and it refuses a malformed snapshot or an unreachable archive.
set -euo pipefail
script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/chromium-bump.sh"
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
fail() { echo "chromium-bump-test: $*" >&2; exit 1; }
snap=20261201T000000Z
old=156.0.8078.114-1~deb13u1
new=156.0.8078.129-1~deb13u1

reset() {
  rm -rf "$dir/img" "$dir/archive"
  mkdir -p "$dir/img"
  printf 'FROM x\nARG SNAPSHOT=20261128T060000Z\nARG CHROMIUM=%s\nRUN true\n' "$old" >"$dir/img/Dockerfile"
  cp "$dir/img/Dockerfile" "$dir/img/Dockerfile.headless-shell"
  printf 'ARG CHROMIUM=keep\n' >"$dir/img/Dockerfile.dockerignore"
  printf 'Ships Debian 13 Chromium `%s` (trixie-security, snapshot `20261128T060000Z`), Xvfb.\n[s](https://snapshot.debian.org/package/chromium/%s/)\nOn 2026-11-29 it was %s.\n' "$old" "$old" "$old" >"$dir/doc.md"
}
# packages ARCH "pkg version" ...: writes that architecture's Packages.xz.
packages() {
  local arch=$1 d="$dir/archive/$snap/dists/trixie-security/main/binary-$1"
  shift
  mkdir -p "$d"
  for entry in "$@"; do
    printf 'Package: %s\nSource: chromium\nVersion: %s\nArchitecture: %s\n\n' "${entry%% *}" "${entry#* }" "$arch"
  done | xz -c >"$d/Packages.xz"
}
all() { printf '%s\n' "chromium $1" "chromium-common $1" "chromium-headless-shell $1"; }
run() {
  CHROMIUM_DOCKERFILE="$dir/img/Dockerfile" CHROMIUM_DOC="$dir/doc.md" CHROMIUM_SNAPSHOT="${SNAP:-$snap}" \
    DEBIAN_SNAPSHOT_URL="file://$dir/archive" "$script" >"$dir/out" 2>&1
}
unchanged() {
  grep -qx "ARG CHROMIUM=$old" "$dir/img/Dockerfile" || fail "$1: Dockerfile changed: $(cat "$dir/img/Dockerfile")"
  grep -qx "ARG CHROMIUM=$old" "$dir/img/Dockerfile.headless-shell" || fail "$1: flavor changed"
  grep -qx "ARG SNAPSHOT=20261128T060000Z" "$dir/img/Dockerfile" || fail "$1: snapshot changed"
}
expect() { # expect CODE NAME: run, check the exit code
  local code=0
  run || code=$?
  [[ $code == "$1" ]] || fail "$2: exit $code, want $1: $(cat "$dir/out")"
}

# Both architectures have the new build of all three packages, next to the old one.
reset
mapfile -t a < <(all "$old"; all "$new")
packages amd64 "${a[@]}"
packages arm64 "${a[@]}"
expect 0 "bump"
for f in Dockerfile Dockerfile.headless-shell; do
  grep -qx "ARG CHROMIUM=$new" "$dir/img/$f" || fail "bump: $f has $(grep CHROMIUM "$dir/img/$f")"
  grep -qx "ARG SNAPSHOT=$snap" "$dir/img/$f" || fail "bump: $f snapshot not moved"
done
grep -qx 'ARG CHROMIUM=keep' "$dir/img/Dockerfile.dockerignore" || fail "bump: the .dockerignore was edited"
grep -qF "Chromium \`$new\` (trixie-security, snapshot \`$snap\`)" "$dir/doc.md" || fail "bump: doc pin line not moved: $(cat "$dir/doc.md")"
grep -qF "package/chromium/$new/" "$dir/doc.md" || fail "bump: doc link not moved"
grep -qF "On 2026-11-29 it was $old." "$dir/doc.md" || fail "bump: a dated sentence in the doc was rewritten"

# arm64 lags: no bump, and the message names arm64's newest.
reset
mapfile -t a < <(all "$old"; all "$new"); packages amd64 "${a[@]}"
mapfile -t a < <(all "$old"); packages arm64 "${a[@]}"
expect 3 "arm64 lags"
unchanged "arm64 lags"
grep -q "arm64: newest chromium $old" "$dir/out" || fail "arm64 lags: message does not name arm64's version: $(cat "$dir/out")"

# One package lags on one architecture.
reset
mapfile -t a < <(all "$new"); packages amd64 "${a[@]}"
packages arm64 "chromium $new" "chromium-common $new" "chromium-headless-shell $old"
expect 3 "headless-shell lags"
unchanged "headless-shell lags"

# The archive's newest is the pin, or older (never a downgrade).
for v in "$old" 155.0.7000.1-1~deb13u1; do
  reset
  mapfile -t a < <(all "$v"); packages amd64 "${a[@]}"; packages arm64 "${a[@]}"
  expect 3 "archive at $v"
  unchanged "archive at $v"
done

# Versions with shell, sed or Dockerfile syntax are never written.
for bad in '157.0.0.1-1;touch${IFS}pwned' '157.0.0.1-1/e' '157.0.0.1-1`id`' '157.0.0.1-1&x' '157.0.0.1-1~deb13u1 RUN' '157.0.0.1-1~deb13u1/'; do
  reset
  mapfile -t a < <(all "$bad"); packages amd64 "${a[@]}"; packages arm64 "${a[@]}"
  ( cd "$dir" && expect 3 "malformed version $bad" )
  unchanged "malformed version"
  [[ ! -e "$dir/pwned" ]] || fail "malformed version ran a command"
done

# Debian's version order, not text order: ~ sorts before anything, 10 after 9.
reset
mapfile -t a < <(all 156.0.8078.99-1~deb13u1; all 156.0.8078.129-1~deb13u1; all 156.0.8078.129-1); packages amd64 "${a[@]}"; packages arm64 "${a[@]}"
expect 0 "version order"
grep -qx "ARG CHROMIUM=156.0.8078.129-1" "$dir/img/Dockerfile" || fail "version order: picked $(grep CHROMIUM "$dir/img/Dockerfile")"

# A malformed snapshot or an archive that does not answer fails the check.
for s in '../../etc' '20261201' '20261201T000000Z;id'; do
  reset
  SNAP="$s" expect 2 "snapshot $s"
  unchanged "snapshot $s"
done
reset
expect 2 "missing archive"
unchanged "missing archive"
echo "chromium-bump-test: ok"
