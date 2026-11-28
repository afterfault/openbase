#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Gives a CI runner host what a job needs before it runs. Some runner hosts
# are recreated each night from a plain image, so jobs bring their own tools
# instead of relying on what was installed by hand.
#
# Usage: scripts/ci-host-prep.sh [sweep] [ffmpeg] [buildx] [compose] [searxng]
#   sweep    removes what completed CI runs left behind (see sweep below)
#   ffmpeg   ffmpeg, for the recording tests
#   buildx   docker buildx (BuildKit), for image builds that use --mount
#   compose  Docker Compose v2, for the conformance and bench stacks
#   searxng  pulls $OPENBASE_TEST_SEARXNG_IMAGE unless it is present
#
# A missing tool is installed with apt-get, as root or with sudo -n. When it
# cannot be installed, the script fails and says which tool and why.

set -euo pipefail

# sweep removes Docker resources that earlier CI runs left on this host: a
# run cancelled while its stack was starting can leave a Compose project
# running, holding the fixed ports the next run needs. Only OpenBase CI
# projects are touched, named after their run (openbase-[KIND-]ci-[KIND-]RUN_ID
# [-ATTEMPT], and their openbase-sessions-... networks), never the current
# run's, and only once GitHub says that run has completed. When the status
# cannot be read (no gh, no token, no network), nothing is removed.
# CI_SWEEP_DRY_RUN=1 prints what would be removed and removes nothing.
sweep_run_id() {
	local name="$1"
	name="${name#openbase-sessions-}"
	name="${name#openbase-}"
	if [[ "$name" =~ ^([a-z]+-)?ci-([a-z]+-)?([0-9]{6,})(-[0-9]+)?$ ]]; then
		echo "${BASH_REMATCH[3]}"
	fi
}

sweep() {
	local repo="${GITHUB_REPOSITORY:-}" current="${GITHUB_RUN_ID:-}" dry="${CI_SWEEP_DRY_RUN:-0}"
	if [[ -z "$repo" || -z "$current" ]]; then
		echo "ci-host-prep: sweep skipped (GITHUB_REPOSITORY or GITHUB_RUN_ID unset)"
		return 0
	fi
	local names name id status
	names="$(
		{
			docker ps -a --filter label=com.docker.compose.project --format '{{.Label "com.docker.compose.project"}}'
			docker volume ls --filter label=com.docker.compose.project --format '{{.Label "com.docker.compose.project"}}'
			docker network ls --filter label=com.docker.compose.project --format '{{.Label "com.docker.compose.project"}}'
			docker network ls --format '{{.Name}}' | grep '^openbase-sessions-' || true
		} | sort -u
	)" || { echo "ci-host-prep: sweep skipped (docker did not answer)"; return 0; }
	for name in $names; do
		[[ "$name" == openbase-* ]] || continue
		id="$(sweep_run_id "$name")"
		[[ -n "$id" ]] || continue
		[[ "$id" != "$current" ]] || continue
		status="$(gh api "repos/$repo/actions/runs/$id" --jq .status 2>/dev/null)" || {
			echo "ci-host-prep: kept $name: could not read the status of run $id"
			continue
		}
		if [[ "$status" != completed ]]; then
			echo "ci-host-prep: kept $name: run $id is $status"
			continue
		fi
		if [[ "$dry" == 1 ]]; then
			echo "ci-host-prep: would remove $name (run $id completed)"
			continue
		fi
		echo "ci-host-prep: removing $name (run $id completed)"
		if [[ "$name" == openbase-sessions-* ]]; then
			docker ps -aq --filter "label=openbase.network=$name" | xargs -r docker rm -f >/dev/null || true
			docker network rm "$name" >/dev/null 2>&1 || true
			continue
		fi
		local label="label=com.docker.compose.project=$name"
		docker ps -aq --filter "$label" | xargs -r docker rm -f >/dev/null || true
		docker volume ls -q --filter "$label" | xargs -r docker volume rm -f >/dev/null || true
		docker network ls -q --filter "$label" | xargs -r docker network rm >/dev/null 2>&1 || true
	done
}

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
do_sweep=0
for want in "$@"; do
	case "$want" in
	ffmpeg | buildx | compose) has "$want" || missing+=("$want") ;;
	searxng) pull_searxng=1 ;;
	sweep) do_sweep=1 ;;
	*)
		echo "ci-host-prep: unknown tool '$want' (want sweep, ffmpeg, buildx, compose or searxng)" >&2
		exit 2
		;;
	esac
done

if [ "$do_sweep" = 1 ]; then
	sweep
fi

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
