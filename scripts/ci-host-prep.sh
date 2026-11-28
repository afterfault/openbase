#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Gives a CI runner host what a job needs before it runs. Some runner hosts
# are recreated each night from a plain image, so jobs bring their own tools
# instead of relying on what was installed by hand.
#
# Usage: scripts/ci-host-prep.sh [ffmpeg] [buildx] [compose] [searxng]
#   ffmpeg   ffmpeg, for the recording tests
#   buildx   docker buildx (BuildKit), for image builds that use --mount
#   compose  Docker Compose v2, for the conformance and bench stacks
#   searxng  pulls $OPENBASE_TEST_SEARXNG_IMAGE unless it is present
#
# A missing tool is installed with apt-get, as root or with sudo -n. When it
# cannot be installed, the script fails and says which tool and why.

set -euo pipefail

has() {
	case "$1" in
	ffmpeg) command -v ffmpeg >/dev/null 2>&1 ;;
	buildx) docker buildx version >/dev/null 2>&1 ;;
	compose) docker compose version >/dev/null 2>&1 ;;
	esac
}

package() {
	case "$1" in
	ffmpeg) echo ffmpeg ;;
	buildx) echo docker-buildx ;;
	compose) echo docker-compose-v2 ;;
	esac
}

missing=()
pull_searxng=0
for want in "$@"; do
	case "$want" in
	ffmpeg | buildx | compose) has "$want" || missing+=("$want") ;;
	searxng) pull_searxng=1 ;;
	*)
		echo "ci-host-prep: unknown tool '$want' (want ffmpeg, buildx, compose or searxng)" >&2
		exit 2
		;;
	esac
done

if [ "${#missing[@]}" -gt 0 ]; then
	if [ "$(id -u)" = 0 ]; then
		apt=(apt-get)
	elif sudo -n true 2>/dev/null; then
		apt=(sudo -n apt-get)
	else
		echo "::error::missing on this runner host: ${missing[*]}; cannot install them (not root and no passwordless sudo)"
		exit 1
	fi
	pkgs=()
	for t in "${missing[@]}"; do pkgs+=("$(package "$t")"); done
	echo "installing ${pkgs[*]} for: ${missing[*]}"
	if ! { "${apt[@]}" update -q && DEBIAN_FRONTEND=noninteractive "${apt[@]}" install -y --no-install-recommends "${pkgs[@]}"; }; then
		echo "::error::apt-get could not install ${pkgs[*]} (needed for: ${missing[*]})"
		exit 1
	fi
	for t in "${missing[@]}"; do
		if ! has "$t"; then
			echo "::error::$t is still unavailable after installing $(package "$t")"
			exit 1
		fi
	done
fi

for want in "$@"; do
	case "$want" in
	ffmpeg) ffmpeg -version | head -1 ;;
	buildx) docker buildx version ;;
	compose) docker compose version ;;
	esac
done

if [ "$pull_searxng" = 1 ]; then
	: "${OPENBASE_TEST_SEARXNG_IMAGE:?set OPENBASE_TEST_SEARXNG_IMAGE to the pinned SearXNG image}"
	docker image inspect "$OPENBASE_TEST_SEARXNG_IMAGE" >/dev/null 2>&1 || docker pull "$OPENBASE_TEST_SEARXNG_IMAGE"
fi
