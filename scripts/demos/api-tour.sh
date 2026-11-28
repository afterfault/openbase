#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# api-tour.sh: the Fetch and Search API calls, typed out and run in a terminal.
# Needs OPENBASE_URL and OPENBASE_API_KEY; the key shows only as a variable.
set -eu
printf '\e[?25l'
type_out() { # print a command as if typed, run it, pause
  printf '\e[90m$\e[0m '
  local s="$1" i
  for ((i = 0; i < ${#s}; i++)); do printf '%s' "${s:i:1}"; sleep 0.016; done
  printf '\n'
  sleep 0.5
  eval "$1" || true
  printf '\n'
  sleep "${2:-3}"
}
note() { printf '\e[90m# %s\e[0m\n' "$1"; sleep 0.8; }
post() { curl -s -X POST "$OPENBASE_URL$1" -H "x-bb-api-key: $OPENBASE_API_KEY" -H 'content-type: application/json' -d "$2"; }
note 'a helper: POST JSON with the project key'
type_out "post() { curl -s -X POST \"\$OPENBASE_URL\$1\" -H \"x-bb-api-key: \$OPENBASE_API_KEY\" -H 'content-type: application/json' -d \"\$2\"; }" 0.8
note 'Fetch: any page as clean markdown, no session to manage'
type_out "post /v1/fetch '{\"url\":\"https://www.rfc-editor.org/rfc/rfc9110.html\",\"format\":\"markdown\"}' | jq -r .content | head -5"
note 'engine "browser" renders the page in a real browser first'
type_out "post /v1/fetch '{\"url\":\"https://books.toscrape.com/\",\"format\":\"markdown\",\"engine\":\"browser\"}' | jq -r .content | grep -oE '^### \\[[^]]+|^£[0-9.]+' | sed 's/^### .//' | paste - - | head -4"
note 'Search: ranked results an agent can read'
type_out "post /v1/search '{\"query\":\"Chromium web browser\",\"numResults\":4}' | jq -r '.results[] | \"\\(.rank). \\(.title)\\n   \\(.url)\"'" 3.5
