#!/bin/sh
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# End-to-end check of openbase connect with the real Claude Code, Codex and
# Gemini CLIs: starts a stack with openbase up, connects each tool, asks the
# tool itself to list (and, where it can, health-check) its MCP servers, opens
# and releases a session through each config with openbase connect --check,
# removes the entries again and stops the stack. No model is called: the tools
# only read their config and start the server.
#
# Everything runs under a temporary HOME, so your own tool configs are never
# touched. Needs Docker, the claude, codex and gemini CLIs on PATH, and images
# built by make image and make image-server.
#
#   scripts/connect-e2e.sh API_PORT SMTP_PORT [SERVER_IMAGE] [BROWSER_IMAGE]
set -eu
api_port=${1:?usage: connect-e2e.sh API_PORT SMTP_PORT [SERVER_IMAGE] [BROWSER_IMAGE]}
smtp_port=${2:?usage: connect-e2e.sh API_PORT SMTP_PORT [SERVER_IMAGE] [BROWSER_IMAGE]}
server_image=${3:-openbase/openbase:dev}
browser_image=${4:-openbase/browser:dev}
stack=${CONNECT_E2E_STACK:-connect-e2e}
root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/connect-e2e.XXXXXX")
bin="$tmp/openbase"
# The CLIs keep their config under HOME; a fresh one keeps this run apart.
export HOME="$tmp/home" OPENBASE_HOME="$tmp/openbase-home"
unset CODEX_HOME CLAUDE_CONFIG_DIR XDG_CONFIG_HOME OPENBASE_API_KEY OPENBASE_URL \
  ANTHROPIC_API_KEY OPENAI_API_KEY GEMINI_API_KEY GOOGLE_API_KEY 2>/dev/null || true
mkdir -p "$HOME"

cleanup() {
  "$bin" down --name "$stack" --volumes >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT INT TERM

(cd "$root" && go build -o "$bin" ./cmd/openbase)
echo "== openbase up ($stack on 127.0.0.1:$api_port)"
"$bin" up --name "$stack" --port "$api_port" --smtp-port "$smtp_port" --image "$server_image" --browser-image "$browser_image" >"$tmp/up.txt"

fail() { echo "FAIL: $*"; exit 1; }
for client in claude-code codex gemini-cli; do
  echo "== openbase connect $client"
  "$bin" connect "$client" --command "$bin"
  "$bin" connect "$client" --command "$bin" | grep -q "already connected" || fail "$client: second run changed the file"
  "$bin" connect --check "$client" | tee "$tmp/check.txt"
  grep -q "opened and released a browser session" "$tmp/check.txt" || fail "$client: --check"
done

echo "== claude mcp list"
timeout 120 claude mcp list 2>&1 | tee "$tmp/claude.txt"
grep -q "^openbase: $bin mcp" "$tmp/claude.txt" || fail "claude does not list openbase"
grep "^openbase:" "$tmp/claude.txt" | grep -q "Connected" || fail "claude could not connect to openbase"

echo "== codex mcp list / get"
timeout 60 codex mcp list 2>&1 | tee "$tmp/codex.txt"
grep -q "^openbase" "$tmp/codex.txt" || fail "codex does not list openbase"
timeout 60 codex mcp get openbase 2>&1 | tee "$tmp/codex-get.txt"
grep -q "$bin" "$tmp/codex-get.txt" || fail "codex shows another command"

echo "== gemini mcp list"
# Gemini CLI's folder trust is off by default (security.folderTrust.enabled).
# When a user turns it on, Gemini connects to no MCP server in an untrusted
# folder, so trust the folder the check runs in; with it off this is a no-op.
mkdir -p "$tmp/work" "$HOME/.gemini"
printf '{"%s": "TRUST_FOLDER"}\n' "$tmp/work" >"$HOME/.gemini/trustedFolders.json"
cd "$tmp/work"
timeout 120 gemini mcp list 2>&1 | tee "$tmp/gemini.txt"
grep -q "openbase" "$tmp/gemini.txt" || fail "gemini does not list openbase"
grep "openbase" "$tmp/gemini.txt" | grep -qi "connected" || fail "gemini could not connect to openbase"

for client in claude-code codex gemini-cli; do
  "$bin" connect "$client" --remove >/dev/null
done
timeout 120 claude mcp list 2>&1 | grep -q "^openbase:" && fail "claude still lists openbase after --remove"
timeout 60 codex mcp list 2>&1 | grep -q "^openbase" && fail "codex still lists openbase after --remove"
timeout 120 gemini mcp list 2>&1 | grep -q "openbase" && fail "gemini still lists openbase after --remove"
echo "ok: claude, codex and gemini list and reach openbase; --check opened a session through each; --remove undid it"
