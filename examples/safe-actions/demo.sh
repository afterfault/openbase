#!/bin/sh
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: Apache-2.0

# Safe-action mode, end to end, with real Chromium: starts an OpenBase stack, the
# fixture shop and mail app (fixture.js), and a scripted "agent" that places an
# order and sends an email, first with safe-action mode off and then in hold
# mode, deciding each held request from the openbase CLI. Prints the
# transcript shown in docs/safe-actions.md#demo-transcript.
#
# Needs Docker, Go and node, and the browser image (make image). No model API
# is called: the agent is scripted.
#
#   examples/safe-actions/demo.sh
#   OPENBASE_TEST_BROWSER_IMAGE=openbase/browser:dev examples/safe-actions/demo.sh
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
out=$(mktemp)
trap 'rm -f "$out"' EXIT
unset ANTHROPIC_API_KEY OPENAI_API_KEY GOOGLE_API_KEY GEMINI_API_KEY
cd "$root"
OPENBASE_SAFE_DEMO_OUT="$out" go test -count=1 -tags integration -timeout 10m \
  -run '^TestSafeActionsDemo$' ./cmd/openbase >/dev/null
cat "$out"
