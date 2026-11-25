#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

fail() { printf 'conformance-local: %s\n' "$*" >&2; exit 1; }

cd "$(dirname "${BASH_SOURCE[0]}")/.."
for tool in docker bun bunx node make; do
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
project="openbase-conformance-$tag"
browser_image="openbase/browser:$tag"
function_image="openbase/functions:$tag"
server_image="openbase/openbase:$tag"
project_label="label=com.docker.compose.project=$project"
for kind in container network volume; do
  list_flags=(-q)
  if [[ "$kind" == container ]]; then list_flags+=(-a); fi
  existing="$(docker "$kind" ls "${list_flags[@]}" --filter "$project_label")" ||
    fail "could not check for existing resources for Compose project $project"
  [[ -z "$existing" ]] || fail "Compose project resources already exist: $project"
done
for image in "$browser_image" "$function_image" "$server_image"; do
  if docker image inspect "$image" >/dev/null 2>&1; then
    fail "test image tag already exists: $image"
  fi
done
scratch="$(mktemp -d "${TMPDIR:-/tmp}/openbase-conformance.XXXXXXXX")"
started=0
built_browser=0
built_server=0
compose=(docker compose --env-file "$scratch/.env" -f "$compose_file" -f "$scratch/images.yml" -p "$project")
cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  if (( started )); then
    "${compose[@]}" down -v --remove-orphans || printf 'conformance-local: compose teardown failed\n' >&2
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

OPENBASE_SECRET_KEY="$(random_hex)"
OPENBASE_BOOTSTRAP_API_KEY="ob_ci_$(random_hex)"
export OPENBASE_SECRET_KEY OPENBASE_BOOTSTRAP_API_KEY
export OPENBASE_BROWSER_IMAGE="$browser_image" OPENBASE_FUNCTION_IMAGE="$function_image" OPENBASE_SERVER_IMAGE="$server_image"
export BROWSER_IMAGE="$browser_image" SERVER_IMAGE="$server_image"
printf 'OPENBASE_SECRET_KEY=%s\nOPENBASE_BOOTSTRAP_API_KEY=%s\nOPENBASE_BROWSER_IMAGE=%s\nOPENBASE_FUNCTION_IMAGE=%s\nOPENBASE_SERVER_IMAGE=%s\nBROWSER_IMAGE=%s\nSERVER_IMAGE=%s\n' \
  "$OPENBASE_SECRET_KEY" "$OPENBASE_BOOTSTRAP_API_KEY" "$browser_image" "$function_image" "$server_image" "$browser_image" "$server_image" > "$scratch/.env"
printf 'services:\n  openbase:\n    image: %s\n    environment:\n      OPENBASE_SECRET_KEY: ${OPENBASE_SECRET_KEY}\n      OPENBASE_BOOTSTRAP_API_KEY: ${OPENBASE_BOOTSTRAP_API_KEY}\n      OPENBASE_BROWSER_IMAGE: ${OPENBASE_BROWSER_IMAGE}\n      OPENBASE_FUNCTION_IMAGE: ${OPENBASE_FUNCTION_IMAGE}\n      OPENBASE_FUNCTIONS_ENABLED: "true"\n' "$server_image" > "$scratch/images.yml"

# Preflight the resolved stack without emitting any interpolated secret values.
base_url="$("${compose[@]}" config --format json 2>/dev/null | node -e '
  try {
    const { services } = JSON.parse(require("node:fs").readFileSync(0, "utf8"));
    for (const service of Object.values(services)) {
      if (service.network_mode === "host") process.exit(1);
      for (const port of service.ports ?? []) {
        if (port.host_ip !== "127.0.0.1") process.exit(1);
      }
    }
    const ports = services.openbase?.ports ?? [];
    const api = ports.find(port => String(port.published) === "8080")
      ?? ports.find(port => String(port.target) === "8080")
      ?? (ports.length === 1 ? ports[0] : undefined);
    if (!api || !/^\d+$/.test(String(api.published)) || Number(api.published) < 1) process.exit(1);
    process.stdout.write("http://127.0.0.1:" + api.published);
  } catch { process.exit(1); }
')" || fail "compose must publish the OpenBase API and any other host ports on 127.0.0.1"
(
  cd conformance
  bun install --frozen-lockfile
)
built_browser=1
make image BROWSER_IMAGE="$browser_image"
built_server=1
make image-server SERVER_IMAGE="$server_image"
started=1
"${compose[@]}" up -d --build --wait
second_project="$("${compose[@]}" exec -T openbase openbase projects create --name second 2>/dev/null)" ||
  fail "could not create the second project"
[[ "$second_project" =~ ^[a-zA-Z0-9_-]+$ ]] || fail "second project command did not return an ID"
second_key="$("${compose[@]}" exec -T openbase openbase keys create --project "$second_project" --name second 2>/dev/null)" ||
  fail "could not create the second API key"
[[ -n "$second_key" && "$second_key" != *[[:space:]]* ]] || fail "second key command did not return a key"

cd conformance
CONFORMANCE_TARGET=openbase CONFORMANCE_BASE_URL="$base_url" \
  CONFORMANCE_API_KEY="$OPENBASE_BOOTSTRAP_API_KEY" CONFORMANCE_API_KEY_B="$second_key" \
  bunx vitest run
