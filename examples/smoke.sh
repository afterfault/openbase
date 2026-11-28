#!/bin/sh
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

# Runs every example against a running OpenBase and checks each one read the
# page title. Needs BROWSERBASE_API_KEY, BROWSERBASE_BASE_URL and
# OPENBASE_API_KEY (openbase up prints them), uv, bun and node, and the key
# saved by openbase up (the MCP stdio bridge uses it). No LLM key is used:
# every example drives its framework with a scripted stand-in model.
#
# EXAMPLE_URL picks the page (default https://example.com) and EXPECT_TITLE
# its title; CI serves a page of its own so no run depends on the internet.
#
#   examples/smoke.sh            # all examples
#   examples/smoke.sh langgraph  # some of them
set -u
here=$(cd "$(dirname "$0")" && pwd)
expect=${EXPECT_TITLE:-Example Domain}
all="langgraph crewai openai-agents anthropic browser-use playwright puppeteer stagehand mcp cdp"
: "${BROWSERBASE_API_KEY:?export it (openbase up prints it)}" "${BROWSERBASE_BASE_URL:?export it (openbase up prints it)}"
export OPENBASE_API_KEY="${OPENBASE_API_KEY:-$BROWSERBASE_API_KEY}"
# A stray provider key must never turn a smoke run into a paid model call.
unset ANTHROPIC_API_KEY OPENAI_API_KEY GOOGLE_API_KEY GEMINI_API_KEY BROWSER_USE_API_KEY

if [ $# -eq 0 ]; then set -- $all; fi
case " $* " in *" playwright "*|*" puppeteer "*|*" stagehand "*|*" mcp "*|*" cdp "*) (cd "$here/node" && bun install --frozen-lockfile >/dev/null) || exit 1 ;; esac

failed=0
for name in "$@"; do
  log=$(mktemp)
  start=$(date +%s)
  case $name in
    playwright) (cd "$here/node" && timeout 180 node playwright.mjs) >"$log" 2>&1 ;;
    puppeteer|stagehand|mcp|cdp) (cd "$here/node" && timeout 180 bun "$name.ts") >"$log" 2>&1 ;;
    *) (cd "$here/$name" && timeout 300 uv run --frozen --quiet main.py) >"$log" 2>&1 ;;
  esac
  code=$?
  if [ $code -eq 0 ] && { [ "$name" = mcp ] && grep -q "stdio bridge (saved key):" "$log" || grep -q "$expect" "$log"; }; then
    echo "ok   $name ($(( $(date +%s) - start )) s): $(tail -n 1 "$log")"
  else
    echo "FAIL $name (exit $code)"; tail -n 40 "$log" | sed 's/^/     /'
    failed=1
  fi
  rm -f "$log"
done
exit $failed
