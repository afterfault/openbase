#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Removes every container and network labelled openbase.test-run=$OPENBASE_TEST_RUN:
# what one CI job's tests and test stacks created, including what a test binary
# killed by go test's -timeout left behind (its t.Cleanup never ran). Docker's
# label filter matches the value exactly, so jobs sharing the Docker daemon,
# whose values differ, are never touched. CI runs it as each heavy job's last
# step (.github/workflows/ci.yml).
#
#   OPENBASE_TEST_RUN=<run id>-<attempt>-<job> scripts/ci-test-run-cleanup.sh [--dry-run]
#
# --dry-run lists what would be removed and removes nothing.
set -euo pipefail

run="${OPENBASE_TEST_RUN:-}"
if ! [[ "$run" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$ ]]; then
  printf 'ci-test-run-cleanup: OPENBASE_TEST_RUN must be 1-128 letters, digits, ".", "_" or "-"\n' >&2
  exit 2
fi
filter="label=openbase.test-run=$run"

if [[ "${1:-}" == --dry-run ]]; then
  docker ps -a --filter "$filter" --format 'container {{.Names}}'
  docker network ls --filter "$filter" --format 'network {{.Name}}'
  exit 0
fi

# Two passes: a container the test binary was still removing, or a network
# whose endpoints are going, may need a moment.
for _ in 1 2; do
  containers="$(docker ps -aq --filter "$filter")"
  if [[ -n "$containers" ]]; then
    printf 'ci-test-run-cleanup: removing %s container(s) with %s\n' "$(wc -w <<<"$containers")" "$filter"
    # shellcheck disable=SC2086 # one ID per word
    docker rm -fv $containers >/dev/null 2>&1 || true
  fi
  for net in $(docker network ls -q --filter "$filter"); do
    docker network rm "$net" >/dev/null 2>&1 || true
  done
  left="$(docker ps -aq --filter "$filter")$(docker network ls -q --filter "$filter")"
  [[ -n "$left" ]] || exit 0
  sleep 3
done
# Left behind: say so on the run's page, but don't fail a job whose tests passed.
printf '::warning::ci-test-run-cleanup: could not remove everything with %s\n' "$filter"
docker ps -a --filter "$filter" --format 'container {{.Names}} {{.Status}}'
docker network ls --filter "$filter" --format 'network {{.Name}}'
