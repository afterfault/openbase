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
#   kind     kind, for the Kubernetes e2e (pinned release, checksum checked)
#   kubectl  kubectl, likewise
#
# A missing tool is installed with apt-get, as root or with sudo -n. kind and
# kubectl are not Debian packages: a pinned release binary is downloaded,
# its SHA-256 checked, and put in $CI_TOOLS_DIR (default $RUNNER_TEMP/ci-tools),
# which is added to $GITHUB_PATH for the job's later steps. When a tool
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
			# The per-session networks of that installation carry its name.
			docker network ls -q --filter "label=openbase.network=$name" | xargs -r docker network rm >/dev/null 2>&1 || true
			docker network rm "$name" >/dev/null 2>&1 || true
			continue
		fi
		local label="label=com.docker.compose.project=$name"
		docker ps -aq --filter "$label" | xargs -r docker rm -f >/dev/null || true
		docker volume ls -q --filter "$label" | xargs -r docker volume rm -f >/dev/null || true
		docker network ls -q --filter "$label" | xargs -r docker network rm >/dev/null 2>&1 || true
	done
	sweep_session_networks
	sweep_test_networks
	# When the daemon runs out of address pools, this says what holds them.
	echo "ci-host-prep: $(docker network ls -q | wc -l) Docker networks on this host;" \
		"OpenBase: $(docker network ls -q --filter label=openbase.managed=true | wc -l) session," \
		"$(docker network ls -q --filter label=openbase.test | wc -l) test;" \
		"$(docker ps -q --filter label=openbase.managed=true | wc -l) OpenBase sandboxes running" || true
}

# sweep_session_networks removes OpenBase session networks that no container
# uses and that were made more than CI_SWEEP_NETWORK_AGE seconds ago (600 by
# default). Each session runs on a network of its own, which the control plane
# makes just before the sandbox starts and removes with it, so an old one with
# nothing on it was left by a job that ended in between (killed, timed out).
# Each holds one of the Docker daemon's address pools; without this, a host
# whose jobs keep leaving them runs out and every later job fails to create a
# network. The control plane removes such networks itself (after two minutes),
# but only its own installation's, and test stacks are gone by then.
sweep_session_networks() {
	local dry="${CI_SWEEP_DRY_RUN:-0}" age="${CI_SWEEP_NETWORK_AGE:-600}" now ids name made containers parent
	now="$(date +%s)"
	ids="$(docker network ls -q --filter label=openbase.managed=true)" || return 0
	[[ -n "$ids" ]] || return 0
	# shellcheck disable=SC2086 # one argument per network ID
	docker network inspect --format '{{.Name}} {{.Created.Unix}} {{len .Containers}} {{index .Labels "openbase.network"}}' $ids 2>/dev/null |
		while read -r name made containers parent; do
			# A session's network is named after the installation's.
			[[ -n "$parent" && "$name" == "$parent"-* ]] || continue
			[[ "$containers" == 0 ]] || continue
			[[ "$made" =~ ^[0-9]+$ ]] && ((now - made > age)) || continue
			if [[ "$dry" == 1 ]]; then
				echo "ci-host-prep: would remove session network $name (unused)"
				continue
			fi
			echo "ci-host-prep: removing session network $name (unused)"
			docker network rm "$name" >/dev/null 2>&1 || true
		done || true
}

# sweep_test_networks removes the networks integration tests make
# (openbase.test) when no container, running or not, is on them and they are
# more than CI_SWEEP_TEST_NETWORK_AGE seconds old (7200 by default). A test
# removes its network when it ends, so such a network was left by a test that
# was killed or whose cleanup failed.
sweep_test_networks() {
	local dry="${CI_SWEEP_DRY_RUN:-0}" age="${CI_SWEEP_TEST_NETWORK_AGE:-7200}" now ids name made
	now="$(date +%s)"
	ids="$(docker network ls -q --filter label=openbase.test)" || return 0
	[[ -n "$ids" ]] || return 0
	# shellcheck disable=SC2086 # one argument per network ID
	docker network inspect --format '{{.Name}} {{.Created.Unix}}' $ids 2>/dev/null |
		while read -r name made; do
			[[ "$made" =~ ^[0-9]+$ ]] && ((now - made > age)) || continue
			[[ -z "$(docker ps -aq --filter "network=$name")" ]] || continue
			if [[ "$dry" == 1 ]]; then
				echo "ci-host-prep: would remove test network $name (unused)"
				continue
			fi
			echo "ci-host-prep: removing test network $name (unused)"
			docker network rm "$name" >/dev/null 2>&1 || true
		done || true
}

# Pinned release binaries. Bump the version and the checksum together, from
# the project's published .sha256 files.
KIND_VERSION=v0.33.0
KIND_SHA256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
KUBECTL_VERSION=v1.37.3
KUBECTL_SHA256=9a1b55af2795b25dd288dbef62387db9b5530087ab918d28c6ad067f2e3cb07c

# binary downloads one pinned tool into the tools directory unless the
# version already there is the pinned one, and puts the directory on PATH.
binary() {
	local name="$1" url sum dir="${CI_TOOLS_DIR:-${RUNNER_TEMP:-/tmp}/ci-tools}"
	case "$name" in
	kind) url="https://github.com/kubernetes-sigs/kind/releases/download/$KIND_VERSION/kind-linux-amd64" sum="$KIND_SHA256" ;;
	kubectl) url="https://dl.k8s.io/release/$KUBECTL_VERSION/bin/linux/amd64/kubectl" sum="$KUBECTL_SHA256" ;;
	esac
	if [ "$(uname -m)" != x86_64 ]; then
		echo "::error::$name: only linux/amd64 binaries are pinned here"
		exit 1
	fi
	mkdir -p "$dir"
	if ! echo "$sum  $dir/$name" | sha256sum -c --quiet - >/dev/null 2>&1; then
		echo "downloading $name from $url"
		curl -sSfL --retry 3 -o "$dir/$name.part" "$url" || { echo "::error::could not download $name"; exit 1; }
		if ! echo "$sum  $dir/$name.part" | sha256sum -c --quiet -; then
			rm -f "$dir/$name.part"
			echo "::error::$name checksum mismatch"
			exit 1
		fi
		chmod 0755 "$dir/$name.part"
		mv "$dir/$name.part" "$dir/$name"
	fi
	export PATH="$dir:$PATH"
	if [ -n "${GITHUB_PATH:-}" ]; then
		echo "$dir" >>"$GITHUB_PATH"
	fi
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
	kind | kubectl) ;;
	*)
		echo "ci-host-prep: unknown tool '$want' (want sweep, ffmpeg, buildx, compose, searxng, kind or kubectl)" >&2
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
	kind | kubectl) binary "$want" ;;
	esac
done

for want in "$@"; do
	case "$want" in
	kind) kind version ;;
	kubectl) kubectl version --client ;;
	ffmpeg) ffmpeg -version | head -1 ;;
	buildx) docker buildx version ;;
	compose) docker compose version ;;
	esac
done

if [ "$pull_searxng" = 1 ]; then
	: "${OPENBASE_TEST_SEARXNG_IMAGE:?set OPENBASE_TEST_SEARXNG_IMAGE to the pinned SearXNG image}"
	docker image inspect "$OPENBASE_TEST_SEARXNG_IMAGE" >/dev/null 2>&1 || docker pull "$OPENBASE_TEST_SEARXNG_IMAGE"
fi
