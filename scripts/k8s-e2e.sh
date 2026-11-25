#!/usr/bin/env bash
# Failure-path checks for the Kubernetes runtime on a running install
# (OPENBASE_K8S_KEEP=1 scripts/k8s-conformance.sh first). Each case breaks a
# live session from outside, the way Kubernetes or the browser would, and
# checks the ending OpenBase records. Then runs the NetworkPolicy probes.
set +x
set -euo pipefail
fail() { printf 'k8s-e2e: %s\n' "$*" >&2; exit 1; }
cd "$(dirname "${BASH_SOURCE[0]}")/.."
state="${OPENBASE_K8S_STATE:-$PWD/.k8s-reference}"
export KUBECONFIG="${KUBECONFIG:-$state/kubeconfig}"
ns="${OPENBASE_K8S_RELEASE_NAMESPACE:-openbase-k8s}"
sns="$ns-sessions"
fullname=ob-openbase
base="http://127.0.0.1:${OPENBASE_K8S_HOST_PORT:-18200}"
key="$(kubectl -n "$ns" get secret "$fullname-ci" -o jsonpath='{.data.bootstrap-api-key}' | base64 -d)"
[[ -n "$key" ]] || fail "no bootstrap key in secret $fullname-ci"
api() { curl -fsS -H "X-BB-API-Key: $key" -H 'Content-Type: application/json' "$@"; }
field() { node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const v=JSON.parse(s)[process.argv[1]];process.stdout.write(v==null?"":String(v))})' "$1"; }
# create: a new session's ID. Under gVisor on a loaded host a start can pass
# OPENBASE_SESSION_START_TIMEOUT (503), so it tries three times.
create() {
  local out
  for attempt in 1 2 3; do
    if out="$(api -d '{"timeout":180}' "$base/v1/sessions")"; then field id <<<"$out"; return; fi
    printf 'k8s-e2e: session create failed (attempt %s)\n' "$attempt" >&2
  done
  fail "could not create a session"
}
pod_of() { kubectl -n "$sns" get pods -l "openbase.io/session-id=$1" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null; }
# ended ID: waits up to 60 s for the session to leave RUNNING; prints "STATUS reason".
ended() {
  local out status
  for _ in $(seq 1 120); do
    out="$(api "$base/v1/x/sessions/$1")"
    status="$(field status <<<"$out")"
    if [[ "$status" != RUNNING && "$status" != PENDING ]]; then
      printf '%s %s' "$status" "$(field failureReason <<<"$out")"
      return
    fi
    sleep 0.5
  done
  printf 'RUNNING timeout'
}
failed=0
check() {
  local name="$1" want="$2" got="$3"
  if [[ "$got" == "$want" ]]; then printf 'ok    %-42s %s\n' "$name" "$got"; else printf 'FAIL  %-42s %s (want %s)\n' "$name" "$got" "$want"; failed=1; fi
}
gone() {
  for _ in $(seq 1 60); do
    [[ -z "$(pod_of "$1")" ]] && { echo yes; return; }
    sleep 0.5
  done
  echo no
}

# 1. The Pod disappears (evicted, deleted by an operator, node lost).
id="$(create)"; pod="$(pod_of "$id")"
kubectl -n "$sns" delete pod "$pod" --wait=false >/dev/null
check "pod deleted -> session_lost" "ERROR session_lost" "$(ended "$id")"

# 2. Chromium crashes: the agent exits 70.
id="$(create)"; pod="$(pod_of "$id")"
kubectl -n "$sns" exec "$pod" -c browser -- bash -c 'kill -9 $(ps -eo pid,args | awk "\$2 ~ /chromium\$/ && !/--type=/ {print \$1; exit}")' >/dev/null 2>&1 || true
check "chromium killed -> browser_crashed" "ERROR browser_crashed" "$(ended "$id")"
check "crashed session pod removed" yes "$(gone "$id")"

# 3. The session exceeds its memory limit.
id="$(create)"; pod="$(pod_of "$id")"
kubectl -n "$sns" exec "$pod" -c browser -- bash -c 'tail /dev/zero' >/dev/null 2>&1 || true
check "memory exhausted -> out_of_memory" "ERROR out_of_memory" "$(ended "$id")"

# 4. The control plane restarts: running sessions are re-attached.
id="$(create)"
kubectl -n "$ns" delete pod -l app.kubernetes.io/component=control-plane --wait=true >/dev/null
kubectl -n "$ns" rollout status "deploy/$fullname" --timeout=2m >/dev/null
for _ in $(seq 1 30); do curl -fsS "$base/readyz" >/dev/null 2>&1 && break; sleep 1; done
check "control plane restart keeps session" RUNNING "$(api "$base/v1/sessions/$id" | field status)"
check "re-attached agent answers debug" 200 "$(curl -s -o /dev/null -w '%{http_code}' -H "X-BB-API-Key: $key" "$base/v1/sessions/$id/debug")"
api -o /dev/null -d '{"status":"REQUEST_RELEASE"}' "$base/v1/sessions/$id"
check "released session -> COMPLETED" "COMPLETED " "$(ended "$id")"
check "released session pod removed" yes "$(gone "$id")"

# 5. Session isolation.
scripts/k8s-netpol-probe.sh || failed=1
exit "$failed"
