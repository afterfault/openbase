#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Checks the session NetworkPolicy on a running install: from inside a live
# session Pod, only the control plane's internal port, DNS and the public
# internet are reachable (not the API server or any node address, even
# public ones); nothing else in the cluster can reach the Pod's agent.
# Usage: scripts/k8s-netpol-probe.sh  (after OPENBASE_K8S_KEEP=1 scripts/k8s-conformance.sh)
set +x
set -euo pipefail
fail() { printf 'k8s-netpol-probe: %s\n' "$*" >&2; exit 1; }
cd "$(dirname "${BASH_SOURCE[0]}")/.."
state="${OPENBASE_K8S_STATE:-$PWD/.k8s-reference}"
export KUBECONFIG="${KUBECONFIG:-$state/kubeconfig}"
ns="${OPENBASE_K8S_RELEASE_NAMESPACE:-openbase-k8s}"
sns="$ns-sessions"
image="openbase/browser:${OPENBASE_K8S_IMAGE_TAG:-k8s}"
fullname=ob-openbase
base="http://127.0.0.1:${OPENBASE_K8S_HOST_PORT:-18200}"
key="$(kubectl -n "$ns" get secret "$fullname-ci" -o jsonpath='{.data.bootstrap-api-key}' | base64 -d)"
[[ -n "$key" ]] || fail "no bootstrap key in secret $fullname-ci"

create() { curl -fsS -H "X-BB-API-Key: $key" -H 'Content-Type: application/json' -d '{}' "$base/v1/sessions" | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>process.stdout.write(JSON.parse(s).id))'; }
release() { curl -fsS -o /dev/null -H "X-BB-API-Key: $key" -H 'Content-Type: application/json' -d '{"status":"REQUEST_RELEASE"}' "$base/v1/sessions/$1" || true; }
a="$(create)"; b="$(create)"
trap 'release "$a"; release "$b"' EXIT
pod_of() { kubectl -n "$sns" get pods -l "openbase.io/session-id=$1" -o jsonpath='{.items[0].metadata.name}'; }
ip_of() { kubectl -n "$sns" get pods -l "openbase.io/session-id=$1" -o jsonpath='{.items[0].status.podIP}'; }
pa="$(pod_of "$a")"; ipb="$(ip_of "$b")"
[[ -n "$pa" && -n "$ipb" ]] || fail "session pods not found"

# TCP connect from inside session A, bounded to 4 s. Prints open or closed.
tcp() {
  kubectl -n "$sns" exec "$pa" -c browser -- bash -c '
    (exec 3<>"/dev/tcp/$0/$1") 2>/dev/null & p=$!
    for _ in $(seq 1 40); do
      if ! kill -0 $p 2>/dev/null; then wait $p && echo open || echo closed; exit; fi
      read -r -t 0.1 <> <(:) || true
    done
    kill $p 2>/dev/null; echo closed' "$1" "$2"
}
expect() {
  local want="$1" what="$2" host="$3" p="$4" got
  got="$(tcp "$host" "$p")"
  if [[ "$got" == "$want" ]]; then printf 'ok    %-44s %s\n' "$what" "$got"; else printf 'FAIL  %-44s %s (want %s)\n' "$what" "$got" "$want"; failed=1; fi
}
failed=0
svc() { kubectl -n "$ns" get svc "$1" -o jsonpath='{.spec.clusterIP}'; }
cp_ip="$(kubectl -n "$ns" get pods -l app.kubernetes.io/component=control-plane -o jsonpath='{.items[0].status.podIP}')"
expect open   "control plane internal service :8081"   "$(svc "$fullname-internal")" 8081
expect closed "control plane public port :8080 (pod)"   "$cp_ip" 8080
pg="$fullname-postgres"; kubectl -n "$ns" get svc "$pg" >/dev/null 2>&1 || pg=postgres # operator CI Postgres
expect closed "postgres :5432"                          "$(svc "$pg")" 5432
expect closed "kube API (kubernetes.default) :443"      "$(kubectl get svc kubernetes -n default -o jsonpath='{.spec.clusterIP}')" 443
expect closed "other session agent :9223"               "$ipb" 9223
expect closed "other session CDP :9222"                 "$ipb" 9222
# Every node address (InternalIP and ExternalIP) and every API server
# endpoint, which the control plane adds to the deny list itself.
nodes="$(kubectl get nodes -o jsonpath='{range .items[*]}{range .status.addresses[*]}{.type}={.address}{"\n"}{end}{end}' | sed -n 's/^\(InternalIP\|ExternalIP\)=//p')"
[[ -n "$nodes" ]] || fail "no node addresses found"
for addr in $nodes; do
  [[ "$addr" == *:* ]] && { echo "skip  node $addr (IPv6: bash /dev/tcp probe is IPv4 only here)"; continue; }
  expect closed "node $addr kubelet :10250" "$addr" 10250
done
api_port="$(kubectl -n default get endpointslice kubernetes -o jsonpath='{.ports[0].port}')"
for addr in $(kubectl -n default get endpointslice kubernetes -o jsonpath='{range .endpoints[*]}{.addresses[0]}{" "}{end}'); do
  [[ "$addr" == *:* ]] && continue
  expect closed "API server endpoint $addr:$api_port" "$addr" "$api_port"
done
expect open   "internet 1.1.1.1:443"                    1.1.1.1 443
expect closed "cloud metadata 169.254.169.254:80"       169.254.169.254 80
dns="$(kubectl -n "$sns" exec "$pa" -c browser -- bash -c 'getent hosts example.com >/dev/null && echo open || echo closed' 2>/dev/null || echo closed)"
[[ "$dns" == open ]] && echo "ok    DNS lookup of example.com                    open" || { echo "FAIL  DNS lookup closed"; failed=1; }

# Ingress: a pod outside the control plane cannot reach a session agent.
out="$(kubectl -n "$ns" run "netpol-probe-$RANDOM" --rm -i --restart=Never --quiet --image="$image" --image-pull-policy=IfNotPresent \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":10001,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"p","image":"'"$image"'","command":["bash","-c","(exec 3<>/dev/tcp/'"$ipb"'/9223) 2>/dev/null & p=$!; for _ in $(seq 1 40); do if ! kill -0 $p 2>/dev/null; then wait $p && echo open || echo closed; exit; fi; read -r -t 0.1 <> <(:) || true; done; kill $p; echo closed"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' 2>&1 | tail -1)" || true
[[ "$out" == closed ]] && echo "ok    other namespace pod -> session agent :9223   closed" || { echo "FAIL  other pod -> session agent: $out"; failed=1; }
exit "$failed"