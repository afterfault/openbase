#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Runs the conformance suite against OpenBase installed by the Helm chart on
# the kind reference cluster (scripts/k8s-reference-cluster.sh up).
#
#   OPENBASE_K8S_RUNTIME_CLASS  ""  (runc) or "gvisor"
#   OPENBASE_K8S_IMAGE_TAG      tag of openbase/openbase and openbase/browser (k8s)
#   OPENBASE_K8S_BUILD          1 builds both images first (default 0)
#   OPENBASE_K8S_KEEP           1 leaves the release installed afterwards
#   OPENBASE_K8S_HOST_PORT      host port mapped to the NodePort (18200)
#   OPENBASE_K8S_INSTALL        helm (default) or operator: how OpenBase is installed
#   OPENBASE_K8S_START_TIMEOUT  session start timeout (30s, 60s with a runtime class)
set +x
set -euo pipefail
umask 077

fail() { printf 'k8s-conformance: %s\n' "$*" >&2; exit 1; }
cd "$(dirname "${BASH_SOURCE[0]}")/.."
for tool in kind kubectl helm docker bun bunx node; do
  command -v "$tool" >/dev/null || fail "required command '$tool' is missing"
done

cluster="${OPENBASE_K8S_CLUSTER:-openbase-k8s}"
state="${OPENBASE_K8S_STATE:-$PWD/.k8s-reference}"
export KUBECONFIG="${KUBECONFIG:-$state/kubeconfig}"
tag="${OPENBASE_K8S_IMAGE_TAG:-k8s}"
runtime_class="${OPENBASE_K8S_RUNTIME_CLASS:-}"
port="${OPENBASE_K8S_HOST_PORT:-18200}"
ns="${OPENBASE_K8S_RELEASE_NAMESPACE:-openbase-k8s}"
release=ob
fullname=ob-openbase
install="${OPENBASE_K8S_INSTALL:-helm}"
start_timeout="${OPENBASE_K8S_START_TIMEOUT:-$([[ -n "${OPENBASE_K8S_RUNTIME_CLASS:-}" ]] && echo 60s || echo 30s)}"
[[ "$start_timeout" =~ ^[0-9]+(ms|s|m)$ ]] || fail "OPENBASE_K8S_START_TIMEOUT must be a duration such as 60s"
[[ "$runtime_class" =~ ^[a-z0-9-]*$ ]] || fail "OPENBASE_K8S_RUNTIME_CLASS is not a valid name"
[[ "$install" =~ ^(helm|operator)$ ]] || fail "OPENBASE_K8S_INSTALL must be helm or operator"
kind get clusters 2>/dev/null | grep -qx "$cluster" || fail "kind cluster $cluster is not running; run scripts/k8s-reference-cluster.sh up"

if [[ "${OPENBASE_K8S_BUILD:-0}" == 1 ]]; then
  make image BROWSER_IMAGE="openbase/browser:$tag"
  make image-server SERVER_IMAGE="openbase/openbase:$tag"
fi
kind load docker-image "openbase/openbase:$tag" "openbase/browser:$tag" --name "$cluster"

suite_pid=""
scratch="$(mktemp -d "${TMPDIR:-/tmp}/openbase-k8s-conformance.XXXXXXXX")"
cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  if [[ -n "$suite_pid" ]]; then
    kill -TERM -- "-$suite_pid" 2>/dev/null
    sleep 2
    kill -KILL -- "-$suite_pid" 2>/dev/null
  fi
  # What the cluster looked like, so a failed run can be explained: a control
  # plane that restarted has its reason in the pod and its last words in the
  # previous container's log.
  if [[ "$rc" != 0 ]]; then
    {
      printf 'k8s-conformance: failed (exit %s); the cluster:\n' "$rc"
      kubectl get pods -A -o wide
      kubectl -n "$ns" describe pods
      kubectl -n "$ns" get events --sort-by=.lastTimestamp | tail -n 40
      kubectl -n "$ns" logs "deploy/$fullname" --previous --tail=200
      kubectl -n "$ns" logs "deploy/$fullname" --tail=200
    } >&2
  fi
  if [[ "${OPENBASE_K8S_KEEP:-0}" != 1 ]]; then
    helm uninstall "$release" -n "$ns" --wait >/dev/null 2>&1
    kubectl -n "$ns" delete openbase "$fullname" --wait=true --ignore-not-found >/dev/null 2>&1
    kubectl delete namespace "$ns" "$ns-sessions" --wait=true --ignore-not-found >/dev/null 2>&1
  fi
  rm -r -- "$scratch"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

random_hex() { node -e 'process.stdout.write(require("node:crypto").randomBytes(32).toString("hex"))'; }
bootstrap="ob_ci_$(random_hex)"
# Secrets go through a file, never a command line.
printf 'secret-key=%s\nadmin-key=%s\nbootstrap-api-key=%s\n' "$(random_hex)" "$(random_hex)" "$bootstrap" > "$scratch/secret.env"
kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$ns" delete secret "$fullname-ci" --ignore-not-found >/dev/null
kubectl -n "$ns" create secret generic "$fullname-ci" --from-env-file="$scratch/secret.env" >/dev/null

if [[ "$install" == helm ]]; then
  helm upgrade --install "$release" deploy/helm/openbase -n "$ns" \
    -f deploy/helm/openbase/ci/kind-values.yaml \
    --set image.tag="$tag" --set browser.image.tag="$tag" \
    --set secrets.existingSecret="$fullname-ci" \
    --set controlPlane.publicURL="http://127.0.0.1:$port" \
    --set sessions.runtimeClassName="$runtime_class" \
    --set sessions.startTimeout="$start_timeout" \
    --wait --timeout 5m >/dev/null
else
  # The operator in openbase-system, a throwaway Postgres, then one OpenBase.
  kubectl apply -f deploy/operator/crd/ >/dev/null
  kubectl apply -f deploy/operator/operator.yaml -f deploy/operator/admission-policy.yaml >/dev/null
  # The manifest pins a release image; kind has the locally built one, so
  # point at it and never pull.
  kubectl -n openbase-system patch deploy/openbase-operator --type=json -p "[
    {\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/image\",\"value\":\"openbase/openbase:$tag\"},
    {\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/imagePullPolicy\",\"value\":\"IfNotPresent\"}]" >/dev/null
  kubectl -n openbase-system rollout status deploy/openbase-operator --timeout=3m >/dev/null
  printf 'password=%s\n' "$(random_hex)" > "$scratch/pg.env"
  kubectl -n "$ns" delete secret postgres-ci --ignore-not-found >/dev/null
  kubectl -n "$ns" create secret generic postgres-ci --from-env-file="$scratch/pg.env" >/dev/null
  pg_password="$(sed -n 's/^password=//p' "$scratch/pg.env")"
  printf 'url=postgres://openbase:%s@postgres.%s.svc:5432/openbase?sslmode=disable\n' "$pg_password" "$ns" > "$scratch/db.env"
  kubectl -n "$ns" delete secret openbase-db-ci --ignore-not-found >/dev/null
  kubectl -n "$ns" create secret generic openbase-db-ci --from-env-file="$scratch/db.env" >/dev/null
  kubectl -n "$ns" apply -f deploy/operator/ci/postgres.yaml >/dev/null
  kubectl -n "$ns" rollout status deploy/postgres --timeout=3m >/dev/null
  if [[ -n "$runtime_class" ]] && ! kubectl get runtimeclass "$runtime_class" >/dev/null 2>&1; then
    printf 'apiVersion: node.k8s.io/v1\nkind: RuntimeClass\nmetadata: {name: %s}\nhandler: runsc\n' "$runtime_class" | kubectl apply -f - >/dev/null
  fi
  cat > "$scratch/openbase.yaml" <<EOF
apiVersion: openbase.afterfault.dev/v1alpha1
kind: OpenBase
metadata: {name: $fullname, namespace: $ns}
spec:
  image: openbase/openbase:$tag
  publicURL: http://127.0.0.1:$port
  database: {secretRef: {name: openbase-db-ci, key: url}}
  secrets: {existingSecret: $fullname-ci}
  browser: {image: openbase/browser:$tag}
  service: {type: NodePort, nodePort: 30080}
  storage: {size: 2Gi}
  sessions: {runtimeClassName: "$runtime_class"}
  env: [{name: OPENBASE_SESSION_START_TIMEOUT, value: "$start_timeout"}]
EOF
  kubectl apply -f "$scratch/openbase.yaml" >/dev/null
  kubectl -n "$ns" wait "openbase/$fullname" --for=condition=Ready --timeout=5m >/dev/null ||
    { kubectl -n "$ns" get openbase "$fullname" -o yaml >&2; fail "operator installation did not become Ready"; }
fi
kubectl -n "$ns" rollout status "deploy/$fullname" --timeout=2m >/dev/null
kubectl -n "$ns" rollout status "ds/$fullname-node-setup" --timeout=5m >/dev/null

base_url="http://127.0.0.1:$port"
for _ in $(seq 1 30); do
  curl -fsS "$base_url/readyz" >/dev/null 2>&1 && break
  sleep 2
done
curl -fsS "$base_url/readyz" >/dev/null || fail "control plane is not reachable at $base_url"

exec_cp=(kubectl -n "$ns" exec "deploy/$fullname" --)
second_project="$("${exec_cp[@]}" openbase projects create --name second 2>/dev/null)" || fail "could not create the second project"
[[ "$second_project" =~ ^[a-zA-Z0-9_-]+$ ]] || fail "second project command did not return an ID"
second_key="$("${exec_cp[@]}" openbase keys create --project "$second_project" --name second 2>/dev/null)" || fail "could not create the second API key"
[[ -n "$second_key" && "$second_key" != *[[:space:]]* ]] || fail "second key command did not return a key"

printf 'k8s-conformance: running against %s (install: %s, runtime class: %s)\n' "$base_url" "$install" "${runtime_class:-default}"
(cd conformance && bun install --frozen-lockfile >/dev/null)
# The suite runs in its own process group with at most two workers and a time
# limit; cleanup kills the whole group, so no worker outlives this script.
(
  cd conformance
  export CONFORMANCE_TARGET=openbase CONFORMANCE_BASE_URL="$base_url" \
    CONFORMANCE_API_KEY="$bootstrap" CONFORMANCE_API_KEY_B="$second_key"
  exec setsid timeout --kill-after=30s "${OPENBASE_K8S_SUITE_TIMEOUT:-30m}" \
    bunx vitest run --pool=forks --maxWorkers=2
) &
suite_pid=$!
suite_rc=0
wait "$suite_pid" || suite_rc=$?
suite_pid=""
exit "$suite_rc"