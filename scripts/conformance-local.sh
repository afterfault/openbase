#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

set +x
set -euo pipefail
umask 077

fail() { printf 'conformance-local: %s\n' "$*" >&2; exit 1; }

cd "$(dirname "${BASH_SOURCE[0]}")/.."
for tool in docker bun bunx node make setsid timeout go; do
  command -v "$tool" >/dev/null || fail "required command '$tool' is missing"
done
compose_file="$PWD/deploy/compose/docker-compose.yml"
[[ -f "$compose_file" ]] || fail "compose file does not exist: deploy/compose/docker-compose.yml"
docker compose version >/dev/null 2>&1 || fail "Docker Compose v2 is required"
docker info >/dev/null 2>&1 || fail "cannot reach the Docker daemon"
node -e 'const [major, minor] = process.versions.node.split(".").map(Number); process.exit(major > 22 || (major === 22 && minor >= 18) ? 0 : 1)' ||
  fail "Node.js 22.18 or later is required"

random_hex() { node -e 'process.stdout.write(require("node:crypto").randomBytes(32).toString("hex"))'; }
tag="${OPENBASE_CI_TAG:-conformance-$(random_hex)}"
[[ "$tag" =~ ^[a-z0-9][a-z0-9_-]{0,95}$ ]] || fail "OPENBASE_CI_TAG must be 1–96 lowercase letters, digits, hyphens or underscores"
# Host ports (loopback only) for the API and the test inbox, so parallel runs
# on one Docker host do not collide; compose reads both.
for var in OPENBASE_PORT OPENBASE_SMTP_PORT; do
  value="${!var:-}"
  if [[ -n "$value" ]] && ! { [[ "$value" =~ ^[1-9][0-9]{0,4}$ ]] && (( value <= 65535 )); }; then
    fail "$var must be a TCP port number (1-65535)"
  fi
done
export OPENBASE_PORT="${OPENBASE_PORT:-8080}" OPENBASE_SMTP_PORT="${OPENBASE_SMTP_PORT:-2525}"
# Each run gets its own session network unless one is given, so teardown
# never touches another stack's sessions. Only a network the run named itself
# is swept on exit (with the session containers still attached to it).
owns_network=0
if [[ -z "${OPENBASE_SESSION_NETWORK:-}" ]]; then owns_network=1; fi
export OPENBASE_SESSION_NETWORK="${OPENBASE_SESSION_NETWORK:-openbase-sessions-$tag}"
# Whole-run deadline in seconds (builds, start-up and the suite), and the
# suite's worker cap: memory on shared CI hosts is tight.
timeout_s="${OPENBASE_CONFORMANCE_TIMEOUT:-5400}"
[[ "$timeout_s" =~ ^[1-9][0-9]{0,5}$ ]] || fail "OPENBASE_CONFORMANCE_TIMEOUT must be a number of seconds"
workers="${OPENBASE_CONFORMANCE_WORKERS:-2}"
[[ "$workers" =~ ^[1-9][0-9]?$ ]] || fail "OPENBASE_CONFORMANCE_WORKERS must be 1-99"
deadline=$((SECONDS + timeout_s))
project="openbase-conformance-$tag"
browser_image="openbase/browser:$tag"
function_image="openbase/functions:$tag"
server_image="openbase/openbase:$tag"
project_label="label=com.docker.compose.project=$project"

# sweep_sessions removes the session, warm-pool and function-job containers
# OpenBase started on the run's own session network, the sandbox-debug log
# reader and the function volumes labelled with that network, then the
# network. They are not Compose's, so "compose down" leaves them (and then
# cannot remove the network they hold), and a control plane killed mid-run
# never removes them.
sweep_sessions() {
  local net="$OPENBASE_SESSION_NETWORK" ids
  # Sessions run on networks of their own, labelled with this one's name.
  ids="$( { docker ps -aq --filter "label=openbase.network=$net" --filter label=openbase.managed
            docker ps -aq --filter "network=$net" --filter label=openbase.managed
            docker ps -aq --filter "label=openbase.network=$net" --filter label=openbase.job
            docker ps -aq --filter label=openbase.seccomp_log --filter "label=openbase.network=$net"; } | sort -u)"
  if [[ -n "$ids" ]]; then
    # shellcheck disable=SC2086 # one container ID per word
    docker rm -fv $ids >/dev/null || printf 'conformance-local: could not remove session containers on %s\n' "$net" >&2
  fi
  ids="$(docker volume ls -q --filter "label=openbase.network=$net")"
  if [[ -n "$ids" ]]; then
    # shellcheck disable=SC2086 # one volume name per word
    docker volume rm $ids >/dev/null || printf 'conformance-local: could not remove function volumes on %s\n' "$net" >&2
  fi
  ids="$(docker network ls -q --filter "label=openbase.network=$net")"
  if [[ -n "$ids" ]]; then
    # shellcheck disable=SC2086 # one network ID per word
    docker network rm $ids >/dev/null || printf 'conformance-local: could not remove the session networks of %s\n' "$net" >&2
  fi
  docker network inspect "$net" >/dev/null 2>&1 || return 0
  docker network rm "$net" >/dev/null 2>&1 || {
    if docker network inspect "$net" >/dev/null 2>&1; then printf 'conformance-local: could not remove network %s\n' "$net" >&2; fi
  }
}

# --cleanup removes what a run with this OPENBASE_CI_TAG left behind after it
# was killed before its own teardown ran (CI calls it in an always() step).
if [[ "${1:-}" == --cleanup ]]; then
  [[ -n "${OPENBASE_CI_TAG:-}" ]] || fail "--cleanup needs OPENBASE_CI_TAG"
  docker compose -p "$project" -f "$compose_file" down -v --remove-orphans >/dev/null 2>&1 || true
  for kind in container network volume; do
    list_flags=(-q)
    if [[ "$kind" == container ]]; then list_flags+=(-a); fi
    ids="$(docker "$kind" ls "${list_flags[@]}" --filter "$project_label")" || fail "could not list ${kind}s of $project"
    if [[ -n "$ids" ]]; then
      if [[ "$kind" == container ]]; then
        # shellcheck disable=SC2086
        docker rm -fv $ids >/dev/null || true
      else
        # shellcheck disable=SC2086
        docker "$kind" rm $ids >/dev/null || true
      fi
    fi
  done
  if (( owns_network )); then sweep_sessions; fi
  for image in "$server_image" "$function_image" "$browser_image"; do
    docker image rm "$image" >/dev/null 2>&1 || true
  done
  exit 0
fi
for kind in container network volume; do
  list_flags=(-q)
  if [[ "$kind" == container ]]; then list_flags+=(-a); fi
  existing="$(docker "$kind" ls "${list_flags[@]}" --filter "$project_label")" ||
    fail "could not check for existing resources for Compose project $project"
  [[ -z "$existing" ]] || fail "Compose project resources already exist: $project"
done
if (( owns_network )) && docker network inspect "$OPENBASE_SESSION_NETWORK" >/dev/null 2>&1; then
  fail "session network already exists: $OPENBASE_SESSION_NETWORK"
fi
for image in "$browser_image" "$function_image" "$server_image"; do
  if docker image inspect "$image" >/dev/null 2>&1; then
    fail "test image tag already exists: $image"
  fi
done
scratch="$(mktemp -d "${TMPDIR:-/tmp}/openbase-conformance.XXXXXXXX")"
started=0
suite_pid=
built_browser=0
built_server=0
compose=(docker compose --env-file "$scratch/.env" -f "$compose_file" -f "$scratch/images.yml" -p "$project")
cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  # The suite runs in its own process group (setsid): stop all of it, so no
  # vitest worker or Chromium outlives the run.
  if [[ -n "$suite_pid" ]]; then
    kill -TERM -- "-$suite_pid" 2>/dev/null
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      kill -0 -- "-$suite_pid" 2>/dev/null || break
      sleep 1
    done
    kill -KILL -- "-$suite_pid" 2>/dev/null
  fi
  if (( started )); then
    # Stop the control plane first so it starts no session while its
    # sessions are swept.
    "${compose[@]}" stop -t 20 openbase >/dev/null 2>&1
    if (( owns_network )); then sweep_sessions; fi
    "${compose[@]}" down -v --remove-orphans || printf 'conformance-local: compose teardown failed\n' >&2
    if (( owns_network )); then sweep_sessions; fi
  fi
  if (( built_server )); then
    docker image rm "$server_image" >/dev/null 2>&1 || {
      if docker image inspect "$server_image" >/dev/null 2>&1; then printf 'conformance-local: could not remove %s\n' "$server_image" >&2; fi
    }
  fi
  if (( built_browser )); then
    docker image rm "$function_image" >/dev/null 2>&1 || {
      if docker image inspect "$function_image" >/dev/null 2>&1; then printf 'conformance-local: could not remove %s\n' "$function_image" >&2; fi
    }
    docker image rm "$browser_image" >/dev/null 2>&1 || {
      if docker image inspect "$browser_image" >/dev/null 2>&1; then printf 'conformance-local: could not remove %s\n' "$browser_image" >&2; fi
    }
  fi
  rm -r -- "$scratch"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# bounded runs a step with the time left before the overall deadline.
bounded() {
  local left=$((deadline - SECONDS)) rc=0
  (( left > 0 )) || fail "overall timeout of ${timeout_s}s reached before: $*"
  timeout --kill-after=30 "$left" "$@" || rc=$?
  if (( rc == 124 )); then fail "overall timeout of ${timeout_s}s reached during: $*"; fi
  return "$rc"
}

OPENBASE_SECRET_KEY="$(random_hex)"
OPENBASE_BOOTSTRAP_API_KEY="ob_ci_$(random_hex)"
export OPENBASE_SECRET_KEY OPENBASE_BOOTSTRAP_API_KEY
export OPENBASE_BROWSER_IMAGE="$browser_image" OPENBASE_FUNCTION_IMAGE="$function_image" OPENBASE_SERVER_IMAGE="$server_image"
export BROWSER_IMAGE="$browser_image" SERVER_IMAGE="$server_image"
printf 'OPENBASE_SECRET_KEY=%s\nOPENBASE_BOOTSTRAP_API_KEY=%s\nOPENBASE_BROWSER_IMAGE=%s\nOPENBASE_FUNCTION_IMAGE=%s\nOPENBASE_SERVER_IMAGE=%s\nBROWSER_IMAGE=%s\nSERVER_IMAGE=%s\n' \
  "$OPENBASE_SECRET_KEY" "$OPENBASE_BOOTSTRAP_API_KEY" "$browser_image" "$function_image" "$server_image" "$browser_image" "$server_image" > "$scratch/.env"
printf 'services:\n  openbase:\n    image: %s\n    environment:\n      OPENBASE_SECRET_KEY: ${OPENBASE_SECRET_KEY}\n      OPENBASE_BOOTSTRAP_API_KEY: ${OPENBASE_BOOTSTRAP_API_KEY}\n      OPENBASE_BROWSER_IMAGE: ${OPENBASE_BROWSER_IMAGE}\n      OPENBASE_FUNCTION_IMAGE: ${OPENBASE_FUNCTION_IMAGE}\n      OPENBASE_FUNCTIONS_ENABLED: "true"\n' "$server_image" > "$scratch/images.yml"

# A CI job's test-run label (OPENBASE_TEST_RUN) goes on every container of the
# stack and on the sessions its control plane starts, so the job's last step
# removes them by label (scripts/ci-test-run-cleanup.sh).
if [[ -n "${OPENBASE_TEST_RUN:-}" ]]; then
  [[ "$OPENBASE_TEST_RUN" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$ ]] || fail "OPENBASE_TEST_RUN must be letters, digits, '.', '_' or '-'"
  export OPENBASE_SESSION_LABELS="openbase.test-run=$OPENBASE_TEST_RUN"
  services="$("${compose[@]}" config --services)" || fail "could not list the stack's services"
  {
    printf 'services:\n'
    for service in $services; do
      printf '  %s:\n    labels:\n      openbase.test-run: "%s"\n' "$service" "$OPENBASE_TEST_RUN"
    done
  } > "$scratch/test-run.yml"
  compose+=(-f "$scratch/test-run.yml")
fi

# Preflight the resolved stack without emitting any interpolated secret values.
base_url="$("${compose[@]}" config --format json 2>/dev/null | node -e '
  try {
    const { services } = JSON.parse(require("node:fs").readFileSync(0, "utf8"));
    for (const service of Object.values(services)) {
      if (service.network_mode === "host") process.exit(1);
      for (const port of service.ports ?? []) {
        if (port.host_ip !== "127.0.0.1") process.exit(1);
        // The internal (agent) listener is never published.
        if (String(port.target) === "8081") process.exit(1);
      }
    }
    const ports = services.openbase?.ports ?? [];
    const api = ports.find(port => String(port.published) === "8080")
      ?? ports.find(port => String(port.target) === "8080")
      ?? (ports.length === 1 ? ports[0] : undefined);
    if (!api || !/^\d+$/.test(String(api.published)) || Number(api.published) < 1) process.exit(1);
    process.stdout.write("http://127.0.0.1:" + api.published);
  } catch { process.exit(1); }
')" || fail "compose must publish the OpenBase API and any other host ports on 127.0.0.1, and never the internal port 8081"
(
  cd conformance
  bounded bun install --frozen-lockfile
)
built_browser=1
bounded make image BROWSER_IMAGE="$browser_image"
built_server=1
bounded make image-server SERVER_IMAGE="$server_image"
started=1
bounded "${compose[@]}" up -d --build --wait
second_project="$("${compose[@]}" exec -T openbase openbase projects create --name second 2>/dev/null)" ||
  fail "could not create the second project"
[[ "$second_project" =~ ^[a-zA-Z0-9_-]+$ ]] || fail "second project command did not return an ID"
second_key="$("${compose[@]}" exec -T openbase openbase keys create --project "$second_project" --name second 2>/dev/null)" ||
  fail "could not create the second API key"
[[ -n "$second_key" && "$second_key" != *[[:space:]]* ]] || fail "second key command did not return a key"

# The isolation checks of docs/security-model.md against this stack, where
# the control plane runs in a container: one session against another of the
# second project, from inside its sandbox and its browser.
OPENBASE_HOSTILE_URL="$base_url" OPENBASE_HOSTILE_KEY="$OPENBASE_BOOTSTRAP_API_KEY" OPENBASE_HOSTILE_KEY_B="$second_key" \
  OPENBASE_HOSTILE_PROJECT="$project" OPENBASE_TEST_BROWSER_IMAGE="$browser_image" \
  bounded go test -tags integration -count=1 -run '^TestHostileNeighbourStack$' -v ./cmd/openbase ||
  fail "a session reached another session, the control plane, the database or the host (TestHostileNeighbourStack)"

cd conformance
left=$((deadline - SECONDS))
(( left > 0 )) || fail "overall timeout of ${timeout_s}s reached before the suite"
export CONFORMANCE_TARGET=openbase CONFORMANCE_BASE_URL="$base_url" \
  CONFORMANCE_API_KEY="$OPENBASE_BOOTSTRAP_API_KEY" CONFORMANCE_API_KEY_B="$second_key"
# Own session and process group (killed as a whole by cleanup), at most
# $workers forked workers, and the time left before the deadline.
setsid timeout --kill-after=30 "$left" bunx vitest run --pool=forks --maxWorkers="$workers" --minWorkers=1 &
suite_pid=$!
suite_rc=0
wait "$suite_pid" || suite_rc=$?
if (( suite_rc == 124 )); then fail "overall timeout of ${timeout_s}s reached during the suite"; fi
exit "$suite_rc"
