#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Model-checks SafeAction.tla (docs/safe-actions.md, "What is formally
# checked") and MandateBudget.tla (docs/mandates.md) with TLC. Every
# SafeAction*.cfg, MandateBudget.cfg and MandateCount.cfg must pass. Each Bug*.cfg (the
# code before a fix) and GapCrashRelease.cfg (a documented gap) must fail
# on its named invariant, which shows the model still catches what it
# found. TLC, and a JRE when there is no java on PATH or TLA_PINNED_JRE=1,
# are downloaded at pinned versions into TLA_CACHE and checked by SHA-256.
set -euo pipefail
cd "$(dirname "$0")"

# A stable release: tlaplus rebuilds the jar of its rolling pre-release (v1.8.0)
# in place, which breaks a SHA-256 pin.
TLC_VERSION=1.7.4
TLC_SHA256=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
JRE_NAME=OpenJDK21U-jre_x64_linux_hotspot_21.0.13.1_2
JRE_URL=https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/$JRE_NAME.tar.gz
JRE_SHA256=18f44fab9065217f3ba61d0eef8a7b5f3c3713aa7293001b0d4ac10ede3850f0

cache=${TLA_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/openbase-tla}
out=${TLA_OUT:-$cache/out}
mkdir -p "$cache" "$out"

# fetch URL FILE SHA256 downloads FILE unless it is there with that hash.
fetch() {
  if [ -f "$2" ] && echo "$3  $2" | sha256sum -c --quiet - >/dev/null 2>&1; then
    return
  fi
  curl -fsSL --retry 3 -o "$2.part" "$1"
  echo "$3  $2.part" | sha256sum -c --quiet -
  mv "$2.part" "$2"
}

jar=$cache/tla2tools-$TLC_VERSION.jar
fetch "https://github.com/tlaplus/tlaplus/releases/download/v$TLC_VERSION/tla2tools.jar" "$jar" "$TLC_SHA256"

java=java
if [ "${TLA_PINNED_JRE:-}" = 1 ] || ! command -v java >/dev/null; then
  fetch "$JRE_URL" "$cache/$JRE_NAME.tar.gz" "$JRE_SHA256"
  if [ ! -x "$cache/$JRE_NAME/bin/java" ]; then
    rm -rf "$cache/$JRE_NAME"
    mkdir -p "$cache/$JRE_NAME"
    tar xzf "$cache/$JRE_NAME.tar.gz" -C "$cache/$JRE_NAME" --strip-components=1
  fi
  java=$cache/$JRE_NAME/bin/java
fi
"$java" -version 2>&1 | head -1

failed=0
# check CFG INVARIANT [MODULE] runs one model (of SafeAction.tla unless
# MODULE says); INVARIANT empty means it must pass.
# A model that must fail runs on one worker, so TLC's breadth-first search
# reports the same shortest counterexample, and so the same invariant, each
# time.
check() {
  local cfg=$1 want=$2 module=${3:-SafeAction.tla} start rc states workers=auto
  [ -n "$want" ] && workers=1
  start=$(date +%s)
  set +e
  "$java" -XX:+UseParallelGC -Xmx"${TLA_HEAP:-4g}" -cp "$jar" tlc2.TLC -workers "$workers" \
    -metadir "$out/meta-${cfg%.cfg}" -config "$cfg" "$module" >"$out/${cfg%.cfg}.log" 2>&1
  rc=$?
  set -e
  rm -rf "$out/meta-${cfg%.cfg}"
  states=$(grep -Eo '[0-9,]+ distinct states found' "$out/${cfg%.cfg}.log" | tail -1 || true)
  if [ -z "$want" ] && [ "$rc" = 0 ]; then
    echo "pass  $cfg: $states, $(($(date +%s) - start)) s"
  elif [ -n "$want" ] && [ "$rc" = 12 ] && grep -q "Invariant $want is violated" "$out/${cfg%.cfg}.log"; then
    echo "pass  $cfg: $want violated as expected, $(($(date +%s) - start)) s"
  else
    echo "FAIL  $cfg: TLC exit $rc, want ${want:-no violation}"
    tail -n 80 "$out/${cfg%.cfg}.log"
    failed=1
  fi
}

check SafeAction.cfg ""
check SafeActionLive.cfg ""
check SafeActionReject.cfg ""
check SafeActionTickets.cfg ""
check SafeActionExpiry.cfg ""
check BugForkTimer.cfg NoSendAfterSessionEnd
check BugEndTimer.cfg NoSendAfterSessionEnd
check BugDroppedReport.cfg StoredTrue
check BugReportIdentity.cfg NoCrossRelease
check BugCheckpointReports.cfg StoredTrue
check BugForkCopy.cfg NoCrossRelease
check GapCrashRelease.cfg NoSendWithoutApproval
check MandateBudget.cfg "" MandateBudget.tla
check MandateCount.cfg "" MandateBudget.tla
check BugMandateRace.cfg NoOverspend MandateBudget.tla
check BugMandateReplay.cfg OneChargePerAction MandateBudget.tla
check BugMandateLateCharge.cfg NoChargeAfterEnd MandateBudget.tla
exit $failed
