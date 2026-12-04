#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Splits `make test-integration` across parallel CI jobs (the integration job
# in .github/workflows/ci.yml). cmd/openbase's tests take nearly all of the
# time (1576 s of a 27-minute job on 2026-12-03) and run one after another, so
# they are split by name into TOTAL parts; every other package runs in one
# more job.
#
#   scripts/ci-integration-shard.sh list N TOTAL   names the cmd/openbase tests part N runs
#   scripts/ci-integration-shard.sh run N TOTAL    runs them
#   scripts/ci-integration-shard.sh run other      runs every package but cmd/openbase
#   scripts/ci-integration-shard.sh check TOTAL    fails unless the TOTAL parts and
#                                                  "other" together run every test
#                                                  go test -list ./... finds, each once
#
#   go test -v ... | scripts/ci-integration-shard.sh times
#                                                  prints "<seconds> <test>" from go test -v
#                                                  output, for scripts/ci-integration-times.txt
#
# The split is deterministic and balanced by time: each test weighs its
# seconds in scripts/ci-integration-times.txt (a test not in it weighs
# default_secs below); the tests, heaviest first (ties by name), each go to
# the part with the least time so far (ties to the lowest part). A part runs
# its tests with -run '^(A|B|...)$', which matches whole top-level names, so a
# test's subtests run with it. The times file only balances the parts: a
# stale or missing entry never drops a test.
set -euo pipefail

cd "$(dirname "$0")/.."

die() {
	printf 'ci-integration-shard: %s\n' "$*" >&2
	exit 2
}

times_file=scripts/ci-integration-times.txt
default_secs=20
split_pkg="$(go list ./cmd/openbase)"

# list_tests PKG...: one "<import path> <name>" line for each top-level test,
# example and fuzz test (its seed corpus runs as a test) go test runs in PKG.
list_tests() {
	go test -tags integration -list '.*' "$@" | awk '
		/^(Test|Example|Fuzz)/ { names[n++] = $1; next }
		/^ok[ \t]/ { for (i = 0; i < n; i++) print $2, names[i]; n = 0; next }
		/^\?[ \t]/ { n = 0 }
	'
}

# part_tests N TOTAL: the names of the cmd/openbase tests part N of TOTAL runs.
part_tests() {
	list_tests ./cmd/openbase | awk '{ print $2 }' | LC_ALL=C sort -u |
		LC_ALL=C awk -v n="$1" -v total="$2" -v dflt="$default_secs" '
			FNR == NR { if ($0 !~ /^#/ && NF == 2) secs[$2] = $1 + 0; next }
			{ name[++count] = $1; w[count] = ($1 in secs) ? secs[$1] : dflt }
			END {
				for (p = 1; p <= total; p++) load[p] = 0
				for (k = 1; k <= count; k++) {
					best = 0
					for (i = 1; i <= count; i++) {
						if (done[i]) continue
						if (!best || w[i] > w[best] || (w[i] == w[best] && name[i] < name[best])) best = i
					}
					done[best] = 1
					to = 1
					for (p = 2; p <= total; p++) if (load[p] < load[to]) to = p
					load[to] += w[best]
					if (to == n) print name[best]
				}
			}
		' "$times_file" - | LC_ALL=C sort
}

# other_pkgs: every package of the module but cmd/openbase. With the tag, so a
# package whose files are all integration-only (internal/store/storetest) counts.
other_pkgs() {
	go list -tags integration ./... | grep -vxF "$split_pkg"
}

part_args() {
	[[ "${1:-}" =~ ^[1-9][0-9]*$ && "${2:-}" =~ ^[1-9][0-9]*$ ]] && (($1 <= $2)) ||
		die "a part is N TOTAL with 1 <= N <= TOTAL, got '${1:-}' '${2:-}'"
}

case "${1:-}" in
list)
	part_args "${2:-}" "${3:-}"
	part_tests "$2" "$3"
	;;
run)
	if [[ "${2:-}" == other ]]; then
		pkgs="$(other_pkgs | tr '\n' ' ')"
		echo "ci-integration-shard: running every package but $split_pkg"
		make test-integration INTEGRATION_PKGS="$pkgs"
		exit 0
	fi
	part_args "${2:-}" "${3:-}"
	names="$(part_tests "$2" "$3")"
	[[ -n "$names" ]] || die "part $2 of $3 has no tests"
	echo "ci-integration-shard: part $2 of $3 runs $(wc -l <<<"$names") tests of $split_pkg:"
	sed 's/^/  /' <<<"$names"
	# -v prints each test's time, which is what a better split would use.
	INTEGRATION_RUN="^($(paste -sd'|' <<<"$names"))\$" \
		make test-integration INTEGRATION_PKGS=./cmd/openbase INTEGRATION_FLAGS=-v
	;;
check)
	[[ "${2:-}" =~ ^[1-9][0-9]*$ ]] || die "check needs TOTAL, the number of cmd/openbase parts"
	total="$2"
	want="$(list_tests ./... | LC_ALL=C sort)"
	parts=""
	counts=""
	for ((i = 1; i <= total; i++)); do
		part="$(part_tests "$i" "$total")"
		counts+=" $(grep -c . <<<"$part" || true)"
		parts+="$(sed "s|^|$split_pkg |" <<<"$part")"$'\n'
	done
	# shellcheck disable=SC2046 # one package a word
	other="$(list_tests $(other_pkgs))"
	got="$(printf '%s\n%s\n' "$parts" "$other" | grep . | LC_ALL=C sort)"
	dups="$(uniq -d <<<"$got")"
	missing="$(LC_ALL=C comm -23 <(printf '%s\n' "$want") <(uniq <<<"$got"))"
	extra="$(LC_ALL=C comm -13 <(printf '%s\n' "$want") <(uniq <<<"$got"))"
	echo "ci-integration-shard: go test -list ./... finds $(grep -c . <<<"$want") tests;" \
		"the $total cmd/openbase parts run$counts and \"other\" runs $(grep -c . <<<"$other")"
	ok=1
	[[ -z "$dups" ]] || { printf 'run by more than one part:\n%s\n' "$dups" >&2; ok=0; }
	[[ -z "$missing" ]] || { printf 'run by no part:\n%s\n' "$missing" >&2; ok=0; }
	[[ -z "$extra" ]] || { printf 'in a part but not in go test -list ./...:\n%s\n' "$extra" >&2; ok=0; }
	((ok)) || exit 1
	echo "ci-integration-shard: every test runs in exactly one part"
	;;
times)
	# "--- PASS: TestName (12.34s)" lines, top-level tests only.
	LC_ALL=C awk '/^--- (PASS|FAIL|SKIP): Test[A-Za-z0-9_]* \(/ { gsub(/[()s]/, "", $4); print $4, $3 }' |
		LC_ALL=C sort -k1,1nr -k2,2
	;;
*)
	die "usage: $0 list N TOTAL | run N TOTAL | run other | check TOTAL | times"
	;;
esac
