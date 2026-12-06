#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Runs the T3 Code preview vs OpenBase comparison and prints the summary.
#   T3CODE=/path/to/t3code  (a checkout with `pnpm install --filter "t3..." --ignore-scripts` done)
#   OPENBASE_BIN=openbase   (the binary under test)
#   CHROME=/path/to/chrome  (optional; the same Chromium for both arms)
#   RUNS=5
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
: "${T3CODE:?set T3CODE to a t3code checkout}"
RUNS="${RUNS:-5}"
export OUT="$here/results"
mkdir -p "$OUT"
cd "$here"
[ -d node_modules ] || npm install --silent
node server.mjs > "$OUT/server.log" 2>&1 &
server=$!
trap 'kill $server' EXIT
sleep 1
cp bench-t3.ts t3-tools.ts "$T3CODE/apps/server/"
(cd "$T3CODE/apps/server" && node t3-tools.ts >/dev/null)
node ob-list.mjs full >/dev/null
node ob-list.mjs browse >/dev/null
for i in $(seq 1 "$RUNS"); do
  (cd "$T3CODE/apps/server" && node bench-t3.ts >/dev/null 2>&1)
  mv "$OUT/t3-run.json" "$OUT/t3-run-$i.json"
  for m in default interactive compact; do
    node ob-run.mjs "$m" >/dev/null
    mv "$OUT/ob-run-$m.json" "$OUT/ob-run-$m-$i.json"
  done
done
rm -f "$T3CODE/apps/server/bench-t3.ts" "$T3CODE/apps/server/t3-tools.ts"
node report.mjs | tee "$OUT/report.json"
