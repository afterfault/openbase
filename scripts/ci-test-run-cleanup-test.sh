#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Checks that scripts/ci-test-run-cleanup.sh removes only what carries its own
# openbase.test-run value: not a value it is a prefix of, not one that ends in
# it, not another run's, and nothing unlabelled. Creates (never starts) a few
# containers and networks and removes them by name on exit. Needs Docker and an
# image to create the containers from (CLEANUP_TEST_IMAGE, default postgres:17).
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

image="${CLEANUP_TEST_IMAGE:-postgres:17}"
id="$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"
mine="cleanup-check-$id"
others=("$mine-1" "x$mine" "cleanup-check-other-$id")
names=()
cleanup() {
  for n in "${names[@]}"; do
    docker rm -fv "$n" >/dev/null 2>&1 || true
    docker network rm "$n" >/dev/null 2>&1 || true
  done
}
trap cleanup EXIT

for run in "$mine" "${others[@]}" ""; do
  n="openbase-cleanup-check-$id-${#names[@]}"
  names+=("$n")
  label=()
  if [[ -n "$run" ]]; then label=(--label "openbase.test-run=$run"); fi
  docker create "${label[@]}" --name "$n" "$image" >/dev/null
  docker network create "${label[@]}" "$n" >/dev/null
done

fail=0
want="$(printf 'container %s\nnetwork %s' "${names[0]}" "${names[0]}")"
got="$(OPENBASE_TEST_RUN="$mine" scripts/ci-test-run-cleanup.sh --dry-run)"
if [[ "$got" != "$want" ]]; then
  printf 'FAIL dry run listed:\n%s\nwant:\n%s\n' "$got" "$want"
  fail=1
fi
if OPENBASE_TEST_RUN="bad value" scripts/ci-test-run-cleanup.sh --dry-run >/dev/null 2>&1; then
  echo "FAIL an invalid OPENBASE_TEST_RUN was accepted"
  fail=1
fi
OPENBASE_TEST_RUN="$mine" scripts/ci-test-run-cleanup.sh
for i in "${!names[@]}"; do
  n="${names[$i]}"
  for kind in container network; do
    if docker "$kind" inspect "$n" >/dev/null 2>&1; then present=1; else present=0; fi
    if (( i == 0 && present )); then echo "FAIL $kind $n (own label) was not removed"; fail=1; fi
    if (( i > 0 && !present )); then echo "FAIL $kind $n (another label or none) was removed"; fail=1; fi
  done
done
(( fail == 0 )) && echo "ok   ci-test-run-cleanup.sh removed only openbase.test-run=$mine"
exit "$fail"
