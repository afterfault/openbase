#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Starts or stops an OpenBase stack for the bench: the compose deployment
# (Postgres + control plane) plus the fixture server container on the session
# network. Writes connection settings to $BENCH_STATE/env (mode 0600).
#
#   bench/scripts/stack.sh up      build images (unless BENCH_SKIP_BUILD=1) and start
#   bench/scripts/stack.sh down    stop the stack and remove what it created
#
# Settings (all optional): BENCH_TAG (default "evals"), BENCH_STATE,
# OPENBASE_PORT (default 18180), FIX_HTTP_PORT/FIX_HTTPS_PORT/FIX_PROXY_PORT
# (default 18110/18143/18112), BENCH_DOCKER_LOCK (a flock file for builds),
# BENCH_PROJECT and BENCH_NETWORK (override the compose project and session
# network names, for hosts where several stacks run side by side).
set +x
set -euo pipefail
umask 077

fail() { printf 'bench-stack: %s\n' "$*" >&2; exit 1; }
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
root="$PWD"
cmd="${1:-}"
tag="${BENCH_TAG:-evals}"
[[ "$tag" =~ ^[a-z0-9][a-z0-9_-]{0,60}$ ]] || fail "BENCH_TAG must be lowercase letters, digits, - or _"
project="openbase-evals-$tag"
[[ "$tag" == evals ]] && project="openbase-evals-bench"
state="${BENCH_STATE:-$root/bench/.state/$tag}"
network="openbase-sessions-evals"
[[ "$tag" == evals ]] || network="openbase-sessions-evals-$tag"
project="${BENCH_PROJECT:-$project}"
network="${BENCH_NETWORK:-$network}"
suffix="evals"
[[ "$tag" == evals ]] || suffix="evals-$tag"
browser_image="${BENCH_BROWSER_IMAGE:-openbase/browser:$suffix}"
server_image="${BENCH_SERVER_IMAGE:-openbase/openbase:$suffix}"
port="${OPENBASE_PORT:-18180}"
lock="${BENCH_DOCKER_LOCK:-}"
locked() { if [[ -n "$lock" ]]; then flock "$lock" "$@"; else "$@"; fi; }

export OPENBASE_PORT="$port" OPENBASE_SESSION_NETWORK="$network"
export FIX_HTTP_PORT="${FIX_HTTP_PORT:-18110}" FIX_HTTPS_PORT="${FIX_HTTPS_PORT:-18143}" FIX_PROXY_PORT="${FIX_PROXY_PORT:-18112}"
export BENCH_FIXTURE_DIR="$root/bench/fixtures" BENCH_CERT_DIR="$state/certs"
compose=(docker compose --env-file "$state/.env" -f deploy/compose/docker-compose.yml -f bench/compose.bench.yml -p "$project")
# A CI job's test-run label (OPENBASE_TEST_RUN) goes on every container of the
# stack, through an overlay written by up, and on the sessions its control
# plane starts, so the job's last step removes them by label
# (scripts/ci-test-run-cleanup.sh).
labels_file="$state/test-run.yml"
if [[ -n "${OPENBASE_TEST_RUN:-}" ]]; then
  [[ "$OPENBASE_TEST_RUN" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$ ]] || fail "OPENBASE_TEST_RUN must be letters, digits, '.', '_' or '-'"
  export OPENBASE_SESSION_LABELS="openbase.test-run=$OPENBASE_TEST_RUN"
fi
if [[ -f "$labels_file" ]]; then compose+=(-f "$labels_file"); fi

# test_run_labels writes the overlay that labels every service of the stack.
test_run_labels() {
  local services s
  services="$("${compose[@]}" config --services)" || fail "could not list the stack's services"
  printf 'services:\n'
  for s in $services; do
    printf '  %s:\n    labels:\n      openbase.test-run: "%s"\n' "$s" "$OPENBASE_TEST_RUN"
  done
}

down() {
  if [[ -f "$state/.env" ]]; then
    "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || printf 'bench-stack: compose teardown failed\n' >&2
  fi
  # Then by the project's label, without the state file: a run cancelled while
  # up was starting may have no .env yet, or compose may still have created
  # containers after the teardown above (CI run 46121373479 left its stack
  # holding 127.0.0.1:18190 that way).
  local label="label=com.docker.compose.project=$project" ids
  ids="$(docker ps -aq --filter "$label" 2>/dev/null || true)"
  if [[ -n "$ids" ]]; then docker rm -f $ids >/dev/null 2>&1 || true; fi
  ids="$(docker volume ls -q --filter "$label" 2>/dev/null || true)"
  if [[ -n "$ids" ]]; then docker volume rm -f $ids >/dev/null 2>&1 || true; fi
  ids="$(docker network ls -q --filter "$label" 2>/dev/null || true)"
  if [[ -n "$ids" ]]; then docker network rm $ids >/dev/null 2>&1 || true; fi
  # Session containers belong to the control plane; remove any left on our network.
  local left
  left="$(docker ps -aq --filter "label=openbase.network=$network" 2>/dev/null || true)"
  if [[ -n "$left" ]]; then docker rm -f $left >/dev/null 2>&1 || true; fi
  # The per-session networks carry the installation's network name.
  ids="$(docker network ls -q --filter "label=openbase.network=$network" 2>/dev/null || true)"
  if [[ -n "$ids" ]]; then docker network rm $ids >/dev/null 2>&1 || true; fi
  docker network rm "$network" >/dev/null 2>&1 || true
  if [[ "${BENCH_KEEP_IMAGES:-0}" != 1 && "${BENCH_SKIP_BUILD:-0}" != 1 ]]; then
    # make image also builds the functions image, named as the Makefile names it.
    docker image rm "$browser_image" "${browser_image/\/browser:/\/functions:}" "$server_image" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$state"
}

certs() {
  mkdir -p "$state/certs"
  local d="$state/certs"
  openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=OpenBase bench CA" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -keyout "$d/ca.key" -out "$d/ca.pem" >/dev/null 2>&1
  openssl req -newkey rsa:2048 -nodes -subj "/CN=fixa.test" -keyout "$d/leaf.key" -out "$d/leaf.csr" >/dev/null 2>&1
  printf 'subjectAltName=DNS:fixa.test,DNS:fixb.test,DNS:proxy.test\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' > "$d/ext.cnf"
  openssl x509 -req -in "$d/leaf.csr" -CA "$d/ca.pem" -CAkey "$d/ca.key" -CAcreateserial -days 30 -extfile "$d/ext.cnf" -out "$d/leaf.pem" >/dev/null 2>&1
  rm -f "$d/leaf.csr" "$d/ext.cnf" "$d/ca.key" "$d/ca.srl"
  chmod 0644 "$d"/*.pem "$d/leaf.key"
  chmod 0755 "$state" "$d"
}

up() {
  for tool in docker openssl node; do command -v "$tool" >/dev/null || fail "required command '$tool' is missing"; done
  [[ ! -e "$state/.env" ]] || fail "stack state already exists at $state; run 'down' first"
  mkdir -p "$state"
  trap 'rc=$?; if (( rc )); then down; fi' EXIT
  certs
  local secret key admin grader
  secret="$(node -e 'process.stdout.write(require("node:crypto").randomBytes(32).toString("hex"))')"
  key="ob_bench_$(node -e 'process.stdout.write(require("node:crypto").randomBytes(24).toString("hex"))')"
  admin="$(node -e 'process.stdout.write(require("node:crypto").randomBytes(32).toString("hex"))')"
  # Graders read task state with this token; pages on the fixture origins never see it.
  grader="$(node -e 'process.stdout.write(require("node:crypto").randomBytes(24).toString("hex"))')"
  {
    printf 'OPENBASE_SECRET_KEY=%s\nOPENBASE_BOOTSTRAP_API_KEY=%s\nOPENBASE_ADMIN_KEY=%s\n' "$secret" "$key" "$admin"
    printf 'OPENBASE_BROWSER_IMAGE=%s\nOPENBASE_SERVER_IMAGE=%s\n' "$browser_image" "$server_image"
    printf 'OPENBASE_DEFAULT_CONCURRENCY=%s\nBENCH_EGRESS_ALLOW=\nBENCH_WARM_POOL_SIZE=%s\n' "${BENCH_CONCURRENCY:-40}" "${BENCH_WARM_POOL_SIZE:-}"
    printf 'FIX_GRADER_TOKEN=%s\n' "$grader"
  } > "$state/.env"
  if [[ "${BENCH_SKIP_BUILD:-0}" != 1 ]]; then
    local old_browser old_server
    old_browser="$(docker image inspect -f '{{.Id}}' "$browser_image" 2>/dev/null || true)"
    old_server="$(docker image inspect -f '{{.Id}}' "$server_image" 2>/dev/null || true)"
    locked make image BROWSER_IMAGE="$browser_image"
    locked make image-server SERVER_IMAGE="$server_image"
    # A rebuild over a kept tag leaves the image it replaced untagged; remove it
    # (it fails harmlessly while a container still uses it).
    local id
    for pair in "$browser_image=$old_browser" "$server_image=$old_server"; do
      id="${pair#*=}"
      if [[ -n "$id" && "$id" != "$(docker image inspect -f '{{.Id}}' "${pair%%=*}" 2>/dev/null || true)" ]]; then
        docker image rm "$id" >/dev/null 2>&1 || true
      fi
    done
  fi
  if [[ -n "${OPENBASE_TEST_RUN:-}" ]]; then
    test_run_labels > "$labels_file"
    compose+=(-f "$labels_file")
  fi
  "${compose[@]}" up -d --wait fixture
  local fixture ip
  fixture="$("${compose[@]}" ps -q fixture)"
  ip="$(docker inspect -f "{{with index .NetworkSettings.Networks \"$network\"}}{{.IPAddress}}{{end}}" "$fixture")"
  [[ "$ip" =~ ^[0-9.]+$ ]] || fail "could not read the fixture container address"
  sed -i "s|^BENCH_EGRESS_ALLOW=.*|BENCH_EGRESS_ALLOW=$ip/32|" "$state/.env"
  "${compose[@]}" up -d --wait
  {
    printf 'OPENBASE_BASE_URL=http://127.0.0.1:%s\nOPENBASE_API_KEY=%s\nOPENBASE_ADMIN_KEY=%s\n' "$port" "$key" "$admin"
    printf 'BENCH_FIXTURE_HTTP_PORT=%s\nBENCH_FIXTURE_HTTPS_PORT=%s\nBENCH_FIXTURE_PROXY_PORT=%s\n' "$FIX_HTTP_PORT" "$FIX_HTTPS_PORT" "$FIX_PROXY_PORT"
    printf 'BENCH_FIXTURE_CA=%s\nBENCH_FIXTURE_LEAF=%s\nBENCH_SESSION_NETWORK=%s\nBENCH_COMPOSE_PROJECT=%s\n' "$state/certs/ca.pem" "$state/certs/leaf.pem" "$network" "$project"
    printf 'BENCH_BROWSER_IMAGE=%s\nBENCH_SERVER_IMAGE=%s\n' "$browser_image" "$server_image"
    printf 'BENCH_FIXTURE_GRADER_TOKEN=%s\n' "$grader"
  } > "$state/env"
  trap - EXIT
  printf 'bench-stack: up (%s); settings in %s/env\n' "$project" "$state"
}

case "$cmd" in
  up) up ;;
  down) down; printf 'bench-stack: down (%s)\n' "$project" ;;
  *) fail "usage: stack.sh up|down" ;;
esac
