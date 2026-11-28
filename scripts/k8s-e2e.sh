#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Failure-path checks for the Kubernetes runtime on a running install
# (OPENBASE_K8S_KEEP=1 scripts/k8s-conformance.sh first). Each case breaks a
# live session from outside, the way Kubernetes or the browser would, and
# checks the ending OpenBase records. Then runs the NetworkPolicy probes, the
# namespace refusals and, for an operator install, deletes the OpenBase with
# live sessions and checks that nothing is left behind (destructive: run it
# last).
#   OPENBASE_K8S_INSTALL  helm (default) or operator, as for the conformance run
set +x
set -euo pipefail
fail() { printf 'k8s-e2e: %s\n' "$*" >&2; exit 1; }
cd "$(dirname "${BASH_SOURCE[0]}")/.."
state="${OPENBASE_K8S_STATE:-$PWD/.k8s-reference}"
export KUBECONFIG="${KUBECONFIG:-$state/kubeconfig}"
ns="${OPENBASE_K8S_RELEASE_NAMESPACE:-openbase-k8s}"
sns="$ns-sessions"
fullname=ob-openbase
install="${OPENBASE_K8S_INSTALL:-helm}"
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
detail() { api "$base/v1/x/sessions/$1" | field failureDetail; }
release() { api -o /dev/null -d '{"status":"REQUEST_RELEASE"}' "$base/v1/sessions/$1" || true; }
has() { [[ "$2" == *"$1"* ]] && echo yes || echo "no: $2"; }
# until SECONDS CMD...: yes once CMD succeeds within SECONDS, else no.
until_ok() {
  local n="$1"; shift
  for _ in $(seq 1 "$n"); do "$@" >/dev/null 2>&1 && { echo yes; return; }; sleep 1; done
  echo no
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

# 5. The Pod is evicted (node pressure, a drain): session_lost with the reason.
id="$(create)"; pod="$(pod_of "$id")"
printf '{"apiVersion":"policy/v1","kind":"Eviction","metadata":{"name":"%s","namespace":"%s"}}' "$pod" "$sns" |
  kubectl create --raw "/api/v1/namespaces/$sns/pods/$pod/eviction" -f - >/dev/null
check "pod evicted -> session_lost" "ERROR session_lost" "$(ended "$id")"
check "eviction recorded in failureDetail" yes "$(has evicted "$(detail "$id")")"

# 6. A deleted session NetworkPolicy is restored before the next session
# starts, and by the periodic sweep.
policy="$(kubectl -n "$sns" get networkpolicy -o name | grep '/openbase-sessions-' | head -1)"
[[ -n "$policy" ]] || fail "no session NetworkPolicy in $sns"
kubectl -n "$sns" delete "$policy" >/dev/null
id="$(create)"
check "NetworkPolicy restored on session start" yes "$(until_ok 1 kubectl -n "$sns" get "$policy")"
release "$id"
kubectl -n "$sns" delete "$policy" >/dev/null
check "NetworkPolicy restored by the sweep" yes "$(until_ok 60 kubectl -n "$sns" get "$policy")"

# 7. Session isolation.
scripts/k8s-netpol-probe.sh || failed=1

# 8. Sessions namespaces that must be refused.
nopsa="$ns-nopsa"
kubectl create namespace "$nopsa" >/dev/null
if [[ "$install" == helm ]]; then
  out="$(helm upgrade ob deploy/helm/openbase -n "$ns" --reuse-values --dry-run=server --set sessions.namespace=kube-system 2>&1 || true)"
  check "helm: kube-system refused" yes "$(has "is not allowed" "$out")"
  out="$(helm upgrade ob deploy/helm/openbase -n "$ns" --reuse-values --dry-run=server \
    --set sessions.createNamespace=false --set sessions.namespace="$nopsa" 2>&1 || true)"
  check "helm: namespace without restricted PSA refused" yes "$(has "must enforce Pod Security restricted" "$out")"
else
  out="$(kubectl -n "$ns" patch openbase "$fullname" --type=merge -p '{"spec":{"sessions":{"namespace":"elsewhere"}}}' 2>&1 || true)"
  check "operator: sessions namespace cannot be added later" yes "$(has "cannot be added or removed" "$out")"
  spec() { printf 'apiVersion: openbase.afterfault.dev/v1alpha1\nkind: OpenBase\nmetadata: {name: %s, namespace: %s}\nspec:\n  image: %s\n  publicURL: http://127.0.0.1:1\n  database: {secretRef: {name: openbase-db-ci, key: url}}\n  browser: {image: %s}\n  sessions: {namespace: %s}\n' \
    "$1" "$ns" "$(kubectl -n "$ns" get openbase "$fullname" -o jsonpath='{.spec.image}')" "$(kubectl -n "$ns" get openbase "$fullname" -o jsonpath='{.spec.browser.image}')" "$2"; }
  out="$(spec refused kube-system | kubectl apply -f - 2>&1 || true)"
  check "operator: kube-system refused" yes "$(has "cannot be default or a kube-*" "$out")"
  # Handed over by an admin, but without Pod Security restricted.
  kubectl label namespace "$nopsa" "openbase.afterfault.dev/sessions-for=nopsa.$ns" >/dev/null
  spec nopsa "$nopsa" | kubectl apply -f - >/dev/null
  check "operator: namespace without restricted PSA refused" yes "$(until_ok 30 bash -c "[[ \$(kubectl -n $ns get openbase nopsa -o jsonpath='{.status.conditions[?(@.type==\"SessionsNamespace\")].reason}') == PodSecurityNotRestricted ]]")"
  check "operator: nothing created for the refused one" no "$(until_ok 1 kubectl -n "$ns" get deploy nopsa)"
  out="$(kubectl -n "$ns" patch openbase nopsa --type=merge -p '{"spec":{"sessions":{"namespace":"elsewhere"}}}' 2>&1 || true)"
  check "operator: sessions namespace is immutable" yes "$(has "immutable" "$out")"
  kubectl -n "$ns" delete openbase nopsa --wait=true --timeout=60s >/dev/null
  check "operator: handed-over namespace kept on delete" yes "$(until_ok 1 kubectl get namespace "$nopsa")"
fi
kubectl delete namespace "$nopsa" --wait=false >/dev/null

# 9. Operator: deleting the OpenBase with live sessions removes the control
# plane, every session Pod and Secret, the bindings and the namespace it made.
if [[ "$install" == operator ]]; then
  a="$(create)"; b="$(create)"
  [[ -n "$(pod_of "$a")" && -n "$(pod_of "$b")" ]] || fail "live sessions not running"
  crb="$(kubectl get clusterrolebinding -o name | grep "openbase-$ns-$fullname" || true)"
  [[ -n "$crb" ]] || fail "no discovery ClusterRoleBinding"
  kubectl -n "$ns" delete openbase "$fullname" --wait=false >/dev/null
  check "OpenBase deleted with live sessions" yes "$(until_ok 180 bash -c "! kubectl -n $ns get openbase $fullname")"
  check "session pods removed" 0 "$(kubectl -n "$sns" get pods -l openbase.io/managed=true --no-headers 2>/dev/null | wc -l | tr -d ' ')"
  check "session secrets removed" yes "$(until_ok 60 bash -c "[[ -z \$(kubectl -n $sns get secrets -l openbase.io/managed=true -o name 2>/dev/null) ]]")"
  check "control plane removed" no "$(until_ok 1 kubectl -n "$ns" get deploy "$fullname")"
  check "discovery ClusterRoleBinding removed" no "$(until_ok 1 kubectl get "$crb")"
  check "sessions namespace removed" yes "$(until_ok 120 bash -c "! kubectl get namespace $sns")"
fi
exit "$failed"