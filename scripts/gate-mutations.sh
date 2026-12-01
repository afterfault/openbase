#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Checks that every production-gate threshold can fail (docs/slo.md). Each
# patch in scripts/gate-mutations/ breaks one thing the gate guards; its header
# names the job that must catch it and the lines that job must print:
#
#   # job: slo | chaos | soak | admission | race-stress
#   # expect: GATE FAIL warm_p99
#
# The script first runs each job once unmutated, then applies each patch to a
# scratch worktree of HEAD and runs its job there. A mutation is caught when
# the job fails with every expected line; it survived when the job passes or
# fails without them; it is an error when the job fails before it measures
# anything (setup, not the gate); it is inconclusive when the unmutated job already
# prints an expected line (the host misses that threshold on its own). The
# script fails unless every mutation is caught.
#
# Usage: scripts/gate-mutations.sh [mutation ...]   (default: all)
# The jobs run shortened: MUT_SLO_CREATES (10), MUT_SOAK_DURATION (4m),
# MUT_SOAK_SESSIONS (6). MUT_NO_BASELINE=1 skips the unmutated runs.
# Results: $OPENBASE_GATE_OUT/mutations/ (default gate-results/mutations).

set -euo pipefail

root=$(git rev-parse --show-toplevel)
cd "$root"
out="${OPENBASE_GATE_OUT:-$root/gate-results}/mutations"
mkdir -p "$out"
dir="$root/scripts/gate-mutations"
names=("$@")
if [ ${#names[@]} -eq 0 ]; then
	for p in "$dir"/*.patch; do names+=("$(basename "$p" .patch)"); done
fi

# job runs one gate job in the current directory; its output goes to $1.
job() {
	local name="$1" log="$2"
	case "$name" in
	slo) OPENBASE_GATE_SLO_CREATES="${MUT_SLO_CREATES:-10}" go test -tags 'integration gate' -count=1 -timeout 40m -v -run '^TestGateSLO$' ./cmd/openbase ;;
	chaos) go test -tags 'integration gate' -count=1 -timeout 30m -v -run '^TestGateChaos$' ./cmd/openbase ;;
	soak) OPENBASE_GATE_SOAK_DURATION="${MUT_SOAK_DURATION:-4m}" OPENBASE_GATE_SOAK_SESSIONS="${MUT_SOAK_SESSIONS:-6}" \
		go test -tags 'integration gate' -count=1 -timeout 40m -v -run '^TestGateSoak$' ./cmd/openbase ;;
	admission) go test -tags integration -count=1 -timeout 20m -v -run '^TestAdmissionOverCapacity$' ./cmd/openbase ;;
	race-stress)
		# The race detector's reports are in the per-test logs; print them
		# here so the verdict sees them.
		local runs rc=0
		runs=$(mktemp -d "${TMPDIR:-/tmp}/gate-race.XXXXXX")
		OPENBASE_GATE_OUT="$runs" TUNNEL_COUNT=1 REPLICAS_COUNT=1 scripts/gate-race-stress.sh || rc=$?
		grep -h -A3 'WARNING: DATA RACE' "$runs"/*.log || true
		rm -rf "$runs"
		return "$rc" ;;
	*) echo "unknown job $name" >&2; return 2 ;;
	esac >"$log" 2>&1
}

header() { sed -n "s/^# $1: //p" "$dir/$2.patch"; }

declare -A baseline
if [ -z "${MUT_NO_BASELINE:-}" ]; then
	for j in $(for n in "${names[@]}"; do header job "$n"; done | sort -u); do
		echo "baseline: $j"
		rc=0
		job "$j" "$out/baseline-$j.log" || rc=$?
		baseline[$j]=$rc
	done
fi

tree=$(mktemp -d "${TMPDIR:-/tmp}/gate-mutation.XXXXXX")
rmdir "$tree"
cleanup() { git worktree remove --force "$tree" 2>/dev/null || true; }
trap cleanup EXIT

failed=0
results=()
for n in "${names[@]}"; do
	j=$(header job "$n")
	mapfile -t expect < <(header expect "$n")
	cleanup
	git worktree add --quiet --detach "$tree" HEAD
	git -C "$tree" apply "$dir/$n.patch"
	rc=0
	(cd "$tree" && job "$j" "$out/$n.log") || rc=$?
	verdict=caught
	if [ "$rc" -eq 0 ]; then
		verdict=survived
	elif ! grep -qE -- '(GATE (PASS|FAIL)|^--- FAIL: |WARNING: DATA RACE)' "$out/$n.log"; then
		# The job failed before it measured anything: setup, not the gate.
		verdict=error
	else
		for e in "${expect[@]}"; do
			grep -qF -- "$e" "$out/$n.log" || verdict=survived
		done
	fi
	if [ "$verdict" = caught ] && [ -f "$out/baseline-$j.log" ]; then
		for e in "${expect[@]}"; do
			if grep -qF -- "$e" "$out/baseline-$j.log"; then verdict=inconclusive; fi
		done
	fi
	[ "$verdict" = caught ] || failed=1
	echo "$n ($j): $verdict"
	results+=("{\"mutation\":\"$n\",\"job\":\"$j\",\"exit\":$rc,\"verdict\":\"$verdict\"}")
done
(IFS=,; echo "[${results[*]}]") >"$out/mutations.json"
exit "$failed"
