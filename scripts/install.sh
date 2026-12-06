#!/bin/sh
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Installs the openbase CLI from GitHub Releases:
#
#   curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
#
# It downloads the archive for this OS and CPU over HTTPS, checks its SHA-256
# against the release's SHA256SUMS, and refuses to install on a mismatch. It installs to
# /usr/local/bin when run as root and to ~/.local/bin otherwise, and never runs
# sudo. Settings (environment variables):
#
#   OPENBASE_VERSION        release tag, such as v0.3.0 (default: the latest release)
#   OPENBASE_INSTALL_DIR    where to put the binary
#   OPENBASE_DOWNLOAD_BASE  release download URL for mirrors and tests: https://,
#                           or http:// only on 127.0.0.1 or localhost
set -eu

repo="afterfault/openbase"

fail() {
	echo "openbase install: $*" >&2
	exit 1
}

os=$(uname -s)
case "$os" in
Linux) os=linux ;;
Darwin) os=darwin ;;
*) fail "unsupported OS $os; on Windows download openbase_windows_amd64.zip from https://github.com/$repo/releases" ;;
esac
arch=$(uname -m)
case "$arch" in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) fail "unsupported CPU $arch (amd64 and arm64 are published)" ;;
esac
# A shell running under Rosetta 2 on an Apple Silicon Mac reports x86_64; the
# Mac's own arm64 build is the one to install there.
if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ]; then
	arch=arm64
fi

version=${OPENBASE_VERSION:-latest}
# A tag only: anything else (such as ../ segments) could point the archive and
# its checksums at another repository.
if [ "$version" != latest ] &&
	! printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$'; then
	fail "OPENBASE_VERSION must be a release tag such as v1.2.3 (got '$version')"
fi
if [ -n "${OPENBASE_DOWNLOAD_BASE:-}" ]; then
	base=${OPENBASE_DOWNLOAD_BASE%/}
	case "$base" in
	https://*) ;;
	http://127.0.0.1/* | http://127.0.0.1:* | http://127.0.0.1 | http://localhost/* | http://localhost:* | http://localhost) ;;
	*) fail "OPENBASE_DOWNLOAD_BASE must be an https:// URL (http:// is allowed only on 127.0.0.1 or localhost)" ;;
	esac
elif [ "$version" = latest ]; then
	base="https://github.com/$repo/releases/latest/download"
else
	base="https://github.com/$repo/releases/download/$version"
fi

# Plain HTTP is allowed only for a loopback test server; otherwise the tools are
# kept on HTTPS (TLS 1.2 or later), redirects included.
case "$base" in https://*) secure=1 ;; *) secure=0 ;; esac
if command -v curl >/dev/null 2>&1; then
	if [ "$secure" = 1 ]; then
		fetch() { curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$2" "$1"; }
	else
		fetch() { curl -fsSL --retry 3 -o "$2" "$1"; }
	fi
elif command -v wget >/dev/null 2>&1; then
	# GNU wget can refuse redirects to http; busybox wget (alpine) has no such
	# option but verifies certificates and follows only what the server sends.
	if [ "$secure" = 1 ] && wget --help 2>&1 | grep -q -- --https-only; then
		fetch() { wget -q --https-only --secure-protocol=TLSv1_2 -O "$2" "$1"; }
	else
		fetch() { wget -q -O "$2" "$1"; }
	fi
else
	fail "curl or wget is required"
fi
if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
	fail "sha256sum or shasum is required to verify the download"
fi

if [ -n "${OPENBASE_INSTALL_DIR:-}" ]; then
	dir=$OPENBASE_INSTALL_DIR
elif [ "$(id -u)" = 0 ]; then
	dir=/usr/local/bin
else
	dir="$HOME/.local/bin"
fi

asset="openbase_${os}_${arch}.tar.gz"
tmp=""
trap 'if [ -n "$tmp" ]; then rm -rf "$tmp"; fi' EXIT INT TERM
tmp=$(mktemp -d 2>/dev/null || mktemp -d -t openbase)

echo "Downloading $asset ($version)"
fetch "$base/$asset" "$tmp/$asset" || fail "could not download $base/$asset"
fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS" || fail "could not download $base/SHA256SUMS"
want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "$tmp/SHA256SUMS")
[ -n "$want" ] || fail "SHA256SUMS has no entry for $asset"
got=$(sha256 "$tmp/$asset")
[ "$got" = "$want" ] || fail "checksum mismatch for $asset (expected $want, got $got); nothing was installed"

# -o: the binary belongs to whoever installs it, not to the uid that built
# the archive (tar run as root otherwise keeps the archive's owner).
tar -xozf "$tmp/$asset" -C "$tmp" openbase || fail "the archive has no openbase binary"
if ! mkdir -p "$dir" 2>/dev/null || [ ! -w "$dir" ]; then
	fail "cannot write to $dir. Run as a user who can, or set OPENBASE_INSTALL_DIR (this script never uses sudo)"
fi
chmod 0755 "$tmp/openbase"
mv -f "$tmp/openbase" "$dir/openbase"
echo "Installed $("$dir/openbase" version) to $dir/openbase"

case ":$PATH:" in
*":$dir:"*) ;;
*) echo "Add $dir to your PATH:  export PATH=\"$dir:\$PATH\"" ;;
esac
echo "Next: openbase connect claude-code --local (zero Docker, uses a browser on this machine), or openbase up (full stack with Docker)"
