#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Runs TestTunnelEndToEnd and TestReplicas with the race detector, at -cpu 1,
# 4 and 16, while one busy loop per CPU keeps the host loaded: scheduling
# delays are what turn a latent race or a too-tight wait into a failure.
#
# TUNNEL_COUNT (default 200) and REPLICAS_COUNT (default 20) are runs per -cpu
# setting; TestReplicas starts three replicas and five browsers per run, so
# its 200-run setting takes most of a night. Results go to $OPENBASE_GATE_OUT.
#
# The busy loops run at the lowest priority and session starts get
# OPENBASE_TEST_SESSION_START_TIMEOUT (default here 120s): the load is there
# to reorder goroutines, and a starved dockerd missing the usual 30 s start
# timeout would fail TestReplicas without telling anything about races.

set -euo pipefail

out="${OPENBASE_GATE_OUT:-gate-results}"
mkdir -p "$out"
tunnel="${TUNNEL_COUNT:-200}"
replicas="${REPLICAS_COUNT:-20}"
export OPENBASE_TEST_SESSION_START_TIMEOUT="${OPENBASE_TEST_SESSION_START_TIMEOUT:-120s}"

pids=()
cleanup() { [ ${#pids[@]} -eq 0 ] || kill "${pids[@]}" 2>/dev/null || true; }
trap cleanup EXIT
for _ in $(seq "$(nproc)"); do
	nice -n 19 bash -c 'while :; do :; done' &
	pids+=("$!")
done

status=0
run() {
	local name="$1" count="$2" pkg="$3" tags="$4" began rc=0
	began=$(date +%s)
	go test -race -count="$count" -cpu 1,4,16 -tags "$tags" -timeout 24h -run "^$name\$" "$pkg" >"$out/$name.log" 2>&1 || rc=$?
	local runs=$((count * 3)) failed
	failed=$(grep -cE -- "^--- FAIL: $name(-[0-9]+)? " "$out/$name.log" || true)
	races=$(grep -c '^WARNING: DATA RACE' "$out/$name.log" || true)
	printf '{"test":"%s","runs":%d,"failed":%d,"races":%d,"seconds":%d,"exit":%d}\n' \
		"$name" "$runs" "$failed" "$races" "$(($(date +%s) - began))" "$rc" >"$out/$name.json"
	cat "$out/$name.json"
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
		echo "- $name: $runs runs, $failed failed, $races data races" >>"$GITHUB_STEP_SUMMARY"
	fi
	[ "$rc" -eq 0 ] || status=1
}

run TestTunnelEndToEnd "$tunnel" ./internal/agent ""
run TestReplicas "$replicas" ./cmd/openbase integration
exit "$status"
