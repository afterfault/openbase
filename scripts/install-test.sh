#!/bin/sh
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Tests scripts/install.sh in clean ubuntu, debian and alpine containers
# against a release served from this machine: root and non-root installs, a
# tampered archive that must be refused, and download settings it must reject. Needs Go, Docker and python3.
#
# Usage: scripts/install-test.sh [PORT]   (serves the fake release on 127.0.0.1:PORT)
set -eu

port=${1:-18871}
tag=${INSTALL_TEST_TAG:-local}
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
server=""
images=""
cleanup() {
	if [ -n "$server" ]; then kill "$server" 2>/dev/null || true; fi
	for i in $images; do docker image rm -f "$i" >/dev/null 2>&1 || true; done
	rm -rf "$work"
}
trap cleanup EXIT INT TERM

arch=$(uname -m)
case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
mkdir -p "$work/good" "$work/bad" "$work/build"
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
	-ldflags "-s -w -X github.com/afterfault/openbase/internal/version.Version=v0.0.0-installtest" \
	-o "$work/build/openbase" "$root/cmd/openbase"
# A foreign owner, as a release built elsewhere has: root must not keep it.
tar -C "$work/build" --owner=1234 --group=1234 -czf "$work/good/openbase_linux_$arch.tar.gz" openbase
(cd "$work/good" && sha256sum "openbase_linux_$arch.tar.gz" >SHA256SUMS)
# The tampered release keeps the published checksums but serves another archive.
cp "$work/good/SHA256SUMS" "$work/bad/"
printf '#!/bin/sh\necho tampered\n' >"$work/build/openbase"
tar -C "$work/build" -czf "$work/bad/openbase_linux_$arch.tar.gz" openbase

python3 -m http.server "$port" --bind 127.0.0.1 --directory "$work" >"$work/server.log" 2>&1 &
server=$!

# Each distro as a user gets it, plus the one download tool the script needs:
# curl on ubuntu, wget on debian, busybox wget (built in) on alpine.
build() {
	printf 'FROM %s\nRUN %s\nRUN useradd -m user 2>/dev/null || adduser -D user\n' "$2" "$3" |
		docker build -q -t "openbase-installtest:$tag-$1" - >/dev/null
	images="$images openbase-installtest:$tag-$1"
}
build ubuntu ubuntu:24.04 "apt-get update -qq && apt-get install -y -qq --no-install-recommends curl ca-certificates >/dev/null"
build debian debian:bookworm-slim "apt-get update -qq && apt-get install -y -qq --no-install-recommends wget ca-certificates >/dev/null"
build alpine alpine:3.20 "true"

for _ in 1 2 3 4 5 6 7 8 9 10; do
	if wget -q -O /dev/null "http://127.0.0.1:$port/good/SHA256SUMS" 2>/dev/null || curl -fsS -o /dev/null "http://127.0.0.1:$port/good/SHA256SUMS" 2>/dev/null; then break; fi
	sleep 0.5
done

failed=0
pass() { echo "ok   $*"; }
fail() {
	echo "FAIL $*"
	failed=1
}
in_box() {
	distro=$1 user=$2 release=$3
	shift 3
	docker run --rm --network host --user "$user" -e "OPENBASE_DOWNLOAD_BASE=http://127.0.0.1:$port/$release" \
		-v "$root/scripts/install.sh:/install.sh:ro" "openbase-installtest:$tag-$distro" sh -c "$*" 2>&1
}

for d in ubuntu debian alpine; do
	if out=$(in_box "$d" root good 'sh /install.sh && openbase version && echo "owner=$(stat -c %u:%g /usr/local/bin/openbase)"'); then
		case "$out" in *"Installed v0.0.0-installtest to /usr/local/bin/openbase"*"owner=0:0"*) pass "$d: root installs to /usr/local/bin, owned by root" ;; *) fail "$d root: $out" ;; esac
	else
		fail "$d root: $out"
	fi
	if out=$(in_box "$d" user good 'sh /install.sh && "$HOME/.local/bin/openbase" version'); then
		case "$out" in *"/.local/bin/openbase"*"export PATH"*v0.0.0-installtest*) pass "$d: a user installs to ~/.local/bin and is told to add it to PATH" ;; *) fail "$d user: $out" ;; esac
	else
		fail "$d user: $out"
	fi
	if out=$(in_box "$d" root bad 'sh /install.sh; s=$?; if [ -e /usr/local/bin/openbase ]; then echo LEFT-A-BINARY; fi; exit $s'); then
		fail "$d accepted a tampered archive: $out"
	else
		case "$out" in *LEFT-A-BINARY*) fail "$d installed a tampered archive: $out" ;; *"checksum mismatch"*) pass "$d: refuses a checksum mismatch" ;; *) fail "$d tampered: $out" ;; esac
	fi
done
# macOS, with uname and sysctl stubbed: a shell under Rosetta 2 (uname -m says
# x86_64, hw.optional.arm64 is 1) gets the arm64 build, an Intel Mac (no such
# key) the amd64 one. The fake release has no macOS archives, so the download
# fails after the script has named the archive.
for mac in "rosetta:echo 1:darwin_arm64" "intel:exit 1:darwin_amd64"; do
	name=${mac%%:*} rest=${mac#*:}
	answer=${rest%%:*} want=${rest#*:}
	mkdir -p "$work/stub-$name"
	printf '#!/bin/sh\ncase "$1" in -s) echo Darwin ;; *) echo x86_64 ;; esac\n' >"$work/stub-$name/uname"
	printf '#!/bin/sh\n[ "$*" = "-n hw.optional.arm64" ] || exit 1\n%s\n' "$answer" >"$work/stub-$name/sysctl"
	chmod 0755 "$work/stub-$name/uname" "$work/stub-$name/sysctl"
	out=$(docker run --rm --network host -e "OPENBASE_DOWNLOAD_BASE=http://127.0.0.1:$port/good" -v "$root/scripts/install.sh:/install.sh:ro" \
		-v "$work/stub-$name:/stub:ro" "openbase-installtest:$tag-alpine" sh -c 'PATH=/stub:$PATH sh /install.sh' 2>&1 || true)
	case "$out" in *"Downloading openbase_$want.tar.gz"*) pass "macOS $name: picks openbase_$want" ;; *) fail "macOS $name: $out" ;; esac
done
if out=$(in_box alpine root good 'OPENBASE_VERSION=../../../../evil/repo/releases/download/v1 sh /install.sh'); then
	fail "accepted a version that is not a tag: $out"
else
	case "$out" in *"must be a release tag"*) pass "alpine: refuses a version that is not a tag" ;; *) fail "bad version: $out" ;; esac
fi
if out=$(in_box ubuntu root good 'OPENBASE_DOWNLOAD_BASE=http://example.invalid/r sh /install.sh'); then
	fail "accepted a plain-http download base: $out"
else
	case "$out" in *"must be an https:// URL"*) pass "ubuntu: refuses a plain-http download base that is not loopback" ;; *) fail "http base: $out" ;; esac
fi
if out=$(in_box alpine root good 'OPENBASE_INSTALL_DIR=/proc/nope sh /install.sh'); then
	fail "installed into an unwritable directory: $out"
else
	case "$out" in *"never uses sudo"*) pass "alpine: an unwritable directory fails without sudo" ;; *) fail "unwritable dir: $out" ;; esac
fi
exit "$failed"
