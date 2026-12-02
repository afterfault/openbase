#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# stack.sh up|down|env: a throwaway OpenBase stack for the demo captures.
#
# It runs the compose install from deploy/compose as project
# openbase-demos-$DEMOS_TAG with the images run.sh built, Functions on and the
# SearXNG search profile, publishes the API on 127.0.0.1:$DEMOS_PORT, and
# writes the URL, the admin key and an API key to $DEMOS_WORK/stack/demo.env
# (mode 600). Nothing here prints a key.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
: "${DEMOS_TAG:=demos}"
: "${DEMOS_WORK:=$PWD/.demos-work}"
: "${DEMOS_PORT:=18600}"
: "${DEMOS_SMTP_PORT:=18625}"
# Origins allowed to embed the live view (the hero's agent app).
: "${DEMOS_LIVE_ORIGINS:=http://localhost:18612}"
[[ "$DEMOS_TAG" =~ ^[a-z0-9][a-z0-9_-]{0,40}$ ]] || { echo "stack.sh: DEMOS_TAG must be lowercase letters, digits, - or _" >&2; exit 1; }
project="openbase-demos-$DEMOS_TAG"
dir="$DEMOS_WORK/stack"
compose=(docker compose --env-file "$dir/.env" -f deploy/compose/docker-compose.yml -f "$dir/images.yml" -p "$project" --profile search)

hex() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }

up() {
  mkdir -p "$dir"
  chmod 700 "$dir"
  umask 077
  if [[ ! -s "$dir/.env" ]]; then
    {
      printf 'OPENBASE_PORT=%s\nOPENBASE_SMTP_PORT=%s\n' "$DEMOS_PORT" "$DEMOS_SMTP_PORT"
      printf 'OPENBASE_SESSION_NETWORK=openbase-sessions-%s\n' "$DEMOS_TAG"
      printf 'OPENBASE_BROWSER_IMAGE=openbase/browser:%s\nOPENBASE_FUNCTION_IMAGE=openbase/functions:%s\n' "$DEMOS_TAG" "$DEMOS_TAG"
      printf 'OPENBASE_SECRET_KEY=%s\nOPENBASE_ADMIN_KEY=%s\nOPENBASE_BOOTSTRAP_API_KEY=ob_demo_%s\n' "$(hex)" "$(hex)" "$(hex)"
      printf 'OPENBASE_SEARCH_URL=http://searxng:8080\nOPENBASE_FUNCTIONS_ENABLED=true\nSEARXNG_SECRET=%s\n' "$(hex)"
      printf 'OPENBASE_LIVE_ALLOWED_ORIGINS=%s\n' "$DEMOS_LIVE_ORIGINS"
    } > "$dir/.env"
  fi
  printf 'services:\n  openbase:\n    image: openbase/openbase:%s\n' "$DEMOS_TAG" > "$dir/images.yml"
  "${compose[@]}" up -d --no-build --wait
  # shellcheck disable=SC1091
  set -a; . "$dir/.env"; set +a
  local url="http://127.0.0.1:$DEMOS_PORT" project_id
  project_id="$(curl -fsS "$url/v1/projects" -H "X-BB-API-Key: $OPENBASE_BOOTSTRAP_API_KEY" | node -e 'const p = JSON.parse(require("node:fs").readFileSync(0, "utf8")); process.stdout.write(p[0].id)')"
  printf 'OPENBASE_URL=%s\nOPENBASE_API_KEY=%s\nOPENBASE_ADMIN_KEY=%s\nOPENBASE_PROJECT=%s\nOPENBASE_SMTP=127.0.0.1:%s\n' \
    "$url" "$OPENBASE_BOOTSTRAP_API_KEY" "$OPENBASE_ADMIN_KEY" "$project_id" "$DEMOS_SMTP_PORT" > "$dir/demo.env"
  echo "stack.sh: $project is up on $url (project $project_id)"
}

down() {
  [[ -f "$dir/.env" ]] || { echo "stack.sh: no stack in $dir"; return 0; }
  "${compose[@]}" down -v --remove-orphans
  rm -f "$dir/.env" "$dir/demo.env" "$dir/images.yml"
}

case "${1:-}" in
up) up ;;
down) down ;;
*) echo "usage: stack.sh up|down" >&2; exit 2 ;;
esac
