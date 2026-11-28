#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Scale and failure gate for the kind reference cluster
# (scripts/k8s-reference-cluster.sh up): warm-pool create latency, a load
# ramp, and chaos cases against a multi-replica Helm install.
#
#   scripts/k8s-scale.sh latency   cold vs warm create latency, runc and gVisor
#   scripts/k8s-scale.sh load      ramp concurrent sessions until the memory guard
#   scripts/k8s-scale.sh chaos     replica, session Pod and node kills, a Postgres
#                                  partition, a drained pool; checks for leaks
#   scripts/k8s-scale.sh down      uninstall the release
#
# Settings (environment):
#   OPENBASE_K8S_CLUSTER, OPENBASE_K8S_STATE, OPENBASE_K8S_HOST_PORT as for
#     k8s-reference-cluster.sh; OPENBASE_K8S_IMAGE_TAG (k8s): images
#     openbase/openbase:<tag> and openbase/browser:<tag>, loaded into kind.
#   SCALE_SAMPLES        creates per latency configuration          (20)
#   SCALE_RUNTIMES       runtime classes for latency ("runc gvisor")
#   SCALE_POOL           warm pool size                             (2)
#   SCALE_REPLICAS       control-plane replicas for load and chaos  (2)
#   SCALE_SESSION_MEMORY memory per session                         (768m)
#   LOAD_MEM_FRACTION    stop the ramp once the run has used this share of
#                        the host memory that was available at start (0.7)
#   LOAD_MIN_AVAILABLE_MB stop when MemAvailable falls below this     (4096)
#   LOAD_STEPS           concurrency levels of the ramp (1 2 4 8 16 24 32 48)
#   LOAD_RUNTIME         RuntimeClass for the ramp ("" = runc; e.g. gvisor)
#   LOAD_MAX_ERROR_PCT   stop after a level whose error rate is above this (1)
#   LOAD_MAX_P95_MS      p95 create latency that marks saturation; recorded,
#                        and the ramp stops there if LOAD_STOP_ON_P95=1  (5000)
#   LOAD_STEP_SECONDS    duration of each level                     (60)
#   LOAD_HOLD_SECONDS    how long each session is held               (5)
#   OPENBASE_SCALE_OUT   raw samples and summaries         (./.k8s-scale)
# Results are printed as Markdown and saved under $OPENBASE_SCALE_OUT.
set +x
set -euo pipefail
umask 077
fail() { printf 'k8s-scale: %s\n' "$*" >&2; exit 1; }
log() { printf 'k8s-scale: %s\n' "$*" >&2; }
cd "$(dirname "${BASH_SOURCE[0]}")/.."
for tool in kind kubectl helm docker curl node awk; do
  command -v "$tool" >/dev/null || fail "required command '$tool' is missing"
done
cluster="${OPENBASE_K8S_CLUSTER:-openbase-k8s}"
state="${OPENBASE_K8S_STATE:-$PWD/.k8s-reference}"
export KUBECONFIG="${KUBECONFIG:-$state/kubeconfig}"
tag="${OPENBASE_K8S_IMAGE_TAG:-k8s}"
port="${OPENBASE_K8S_HOST_PORT:-18200}"
ns="${OPENBASE_K8S_RELEASE_NAMESPACE:-openbase-k8s}"
sns="$ns-sessions"
release=ob
fullname=ob-openbase
base="http://127.0.0.1:$port"
out="${OPENBASE_SCALE_OUT:-$PWD/.k8s-scale}"
samples="${SCALE_SAMPLES:-20}"
runtimes="${SCALE_RUNTIMES:-runc gvisor}"
pool="${SCALE_POOL:-2}"
replicas="${SCALE_REPLICAS:-2}"
session_memory="${SCALE_SESSION_MEMORY:-768m}"
mkdir -p "$out"
kind get clusters 2>/dev/null | grep -qx "$cluster" || fail "kind cluster $cluster is not running"

scratch="$(mktemp -d "${TMPDIR:-/tmp}/openbase-k8s-scale.XXXXXXXX")"
workers=()
cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  local w
  for w in "${workers[@]}"; do kill -TERM -- "-$w" 2>/dev/null; done
  heal_postgres 2>/dev/null
  rm -rf -- "$scratch"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

random_hex() { node -e 'process.stdout.write(require("node:crypto").randomBytes(32).toString("hex"))'; }
field() { node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{let v;try{v=JSON.parse(s)[process.argv[1]]}catch{v=""}process.stdout.write(v==null?"":String(v))})' "$1"; }
key=""
api() { curl -sS -H "X-BB-API-Key: $key" -H 'Content-Type: application/json' "$@"; }
psql() { kubectl -n "$ns" exec "$fullname-postgres-0" -- psql -U openbase -d openbase -tAc "$1" 2>/dev/null | tr -d ' \r'; }
now_ms() { date +%s%3N; }

# install RUNTIME_CLASS POOL_SIZE REPLICAS LEASE
install() {
  kind load docker-image "openbase/openbase:$tag" "openbase/browser:$tag" --name "$cluster" >/dev/null
  if ! kubectl -n "$ns" get secret "$fullname-ci" >/dev/null 2>&1; then
    printf 'secret-key=%s\nadmin-key=%s\nbootstrap-api-key=ob_ci_%s\n' "$(random_hex)" "$(random_hex)" "$(random_hex)" >"$scratch/secret.env"
    kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
    kubectl -n "$ns" create secret generic "$fullname-ci" --from-env-file="$scratch/secret.env" >/dev/null
  fi
  helm upgrade --install "$release" deploy/helm/openbase -n "$ns" -f deploy/helm/openbase/ci/kind-values.yaml \
    --set image.tag="$tag" --set browser.image.tag="$tag" --set secrets.existingSecret="$fullname-ci" \
    --set controlPlane.publicURL="$base" --set sessions.runtimeClassName="$1" \
    --set sessions.startTimeout=60s --set sessions.memory="$session_memory" --set sessions.cpuRequest=100m \
    --set controlPlane.defaultConcurrency=500 --set controlPlane.replicas="$3" --set controlPlane.replicaLease="$4" \
    --set sessions.warmPool.size="$2" --wait --timeout 6m >/dev/null
  kubectl -n "$ns" rollout status "deploy/$fullname" --timeout=4m >/dev/null
  kubectl -n "$ns" rollout status "ds/$fullname-node-setup" --timeout=6m >/dev/null
  key="$(kubectl -n "$ns" get secret "$fullname-ci" -o jsonpath='{.data.bootstrap-api-key}' | base64 -d)"
  wait_ready 120 || fail "control plane not reachable at $base"
}
wait_ready() {
  local i
  for ((i = 0; i < $1 * 2; i++)); do
    curl -fsS "$base/readyz" >/dev/null 2>&1 && return 0
    sleep 0.5
  done
  return 1
}
warm_ready() { psql "SELECT count(*) FROM warm_sandboxes WHERE state='ready'"; }
wait_pool() {
  local want="$1" limit="${2:-180}" i n
  for ((i = 0; i < limit; i++)); do
    n="$(warm_ready)"
    [[ -n "$n" && "$n" -ge "$want" ]] && return 0
    sleep 1
  done
  return 1
}
# create [BODY]: prints "ms httpStatus id startPath".
create() {
  local t0 t1 body id code req path=""
  req="${1:-}"
  [[ -n "$req" ]] || req='{"timeout":300}'
  t0="$(now_ms)"
  body="$(api -w '\n%{http_code}' -d "$req" "$base/v1/sessions" 2>/dev/null || true)"
  t1="$(now_ms)"
  code="${body##*$'\n'}"
  id="$(field id <<<"${body%$'\n'*}")"
  [[ -n "$id" ]] && path="$(api "$base/v1/x/sessions/$id" | field startPath)"
  printf '%s %s %s %s\n' "$((t1 - t0))" "${code:-000}" "${id:--}" "${path:--}"
}
release() { api -o /dev/null -d '{"status":"REQUEST_RELEASE"}' "$base/v1/sessions/$1" >/dev/null 2>&1 || true; }
status_of() { api "$base/v1/x/sessions/$1" | field status; }
reason_of() { api "$base/v1/x/sessions/$1" | field failureReason; }
# pct FILE P: the P-th percentile (nearest rank) of the numbers in FILE.
pct() { sort -n "$1" | awk -v p="$2" '{a[NR]=$1} END {if (NR==0) {print "-"; exit} r=int((p/100)*NR+0.999999); if (r<1) r=1; if (r>NR) r=NR; print a[r]}'; }

latency() {
  local result="$out/latency.md" rt rc mode size f errors i ms code id path
  printf '| runtime | path | samples | p50 ms | p95 ms | p99 ms | max ms | errors |\n|---|---|---|---|---|---|---|---|\n' >"$result"
  for rt in $runtimes; do
    rc=""
    [[ "$rt" == runc ]] || rc="$rt"
    for mode in cold warm; do
      size=0
      [[ "$mode" == warm ]] && size="$pool"
      log "latency: runtime=$rt $mode"
      install "$rc" "$size" 1 10s
      f="$out/latency-$rt-$mode.txt"
      errors=0
      : >"$f"
      [[ "$mode" == warm ]] && { wait_pool "$size" 300 || log "pool did not fill"; }
      # One unmeasured create warms the image cache and the API path.
      read -r _ _ id _ < <(create)
      [[ "$id" != - ]] && release "$id"
      for ((i = 0; i < samples; i++)); do
        if [[ "$mode" == warm ]]; then wait_pool "$size" 240 || log "pool did not refill before sample $i"; fi
        read -r ms code id path < <(create)
        if [[ "$code" == 201 ]]; then
          printf '%s %s\n' "$ms" "$path" >>"$f"
        else
          errors=$((errors + 1))
        fi
        [[ "$id" != - ]] && release "$id"
        sleep 1
      done
      awk '{print $1}' "$f" >"$scratch/ms"
      printf '| %s | %s | %s | %s | %s | %s | %s | %s |\n' "$rt" "$mode ($(awk '{print $2}' "$f" | sort | uniq -c | awk '{printf "%s%s=%s", s, $2, $1; s=", "}'))" \
        "$(wc -l <"$f" | tr -d ' ')" "$(pct "$scratch/ms" 50)" "$(pct "$scratch/ms" 95)" "$(pct "$scratch/ms" 99)" "$(pct "$scratch/ms" 100)" "$errors" >>"$result"
    done
  done
  cat "$result"
}

mem_available_mb() { awk '/^MemAvailable:/ {print int($2/1024)}' /proc/meminfo; }

# load_worker END FILE HOLD: create, hold, release until END (bash SECONDS).
load_worker() {
  local r id
  while ((SECONDS < $1)); do
    r="$(create)"
    printf '%s\n' "$r" >>"$2"
    id="$(awk '{print $3}' <<<"$r")"
    sleep "$3"
    [[ "$id" != - ]] && release "$id"
  done
}

load() {
  local runtime="${LOAD_RUNTIME:-}"
  local result="$out/load${runtime:+-$runtime}.md" steps="${LOAD_STEPS:-1 2 4 8 16 24 32 48}" step_s="${LOAD_STEP_SECONDS:-60}" hold="${LOAD_HOLD_SECONDS:-5}"
  local fraction="${LOAD_MEM_FRACTION:-0.7}" floor="${LOAD_MIN_AVAILABLE_MB:-4096}"
  local max_err="${LOAD_MAX_ERROR_PCT:-1}" max_p95="${LOAD_MAX_P95_MS:-5000}" stop_p95="${LOAD_STOP_ON_P95:-0}"
  local p95 err_pct cpu0 cpu1 saturated="" pending
  install "$runtime" "$pool" "$replicas" 10s
  wait_pool "$pool" 300 || log "pool not full at start"
  local start_avail guard_used
  start_avail="$(mem_available_mb)"
  guard_used="$(awk -v a="$start_avail" -v f="$fraction" 'BEGIN {print int(a*f)}')"
  log "load: MemAvailable at start $start_avail MB; stop when the run uses $guard_used MB or MemAvailable < $floor MB"
  printf 'RuntimeClass: %s, warm pool %s, %s replicas\n\n' "${runtime:-runc}" "$pool" "$replicas" >"$result"
  printf '| concurrency | creates | creates/s | p50 ms | p95 ms | p99 ms | errors | error rate | warm share | min MemAvailable MB | host CPU busy | max Pending Pods |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n' >>"$result"
  export -f create api field now_ms load_worker release
  export key base
  local level stop_reason="" f t_end min_avail w a total ok errs
  for level in $steps; do
    f="$scratch/load-$level"
    : >"$f"
    t_end=$((SECONDS + step_s))
    workers=()
    for ((w = 0; w < level; w++)); do
      setsid bash -c 'SECONDS='"$SECONDS"'; load_worker "$@"' _ "$t_end" "$f" "$hold" >/dev/null 2>&1 &
      workers+=("$!")
    done
    min_avail="$(mem_available_mb)"
    cpu0="$(cpu_ticks)" pending=0
    while ((SECONDS < t_end + hold + 5)); do
      a="$(mem_available_mb)"
      ((a < min_avail)) && min_avail="$a"
      w="$(kubectl -n "$sns" get pods --field-selector=status.phase=Pending --no-headers 2>/dev/null | wc -l | tr -d ' ')"
      ((w > pending)) && pending="$w"
      if ((start_avail - a > guard_used || a < floor)); then
        stop_reason="memory guard at concurrency $level: MemAvailable $a MB (start $start_avail MB)"
        break
      fi
      sleep 2
    done
    cpu1="$(cpu_ticks)"
    for w in "${workers[@]}"; do kill -TERM -- "-$w" 2>/dev/null || true; done
    workers=()
    wait 2>/dev/null || true
    total="$(wc -l <"$f" | tr -d ' ')"
    awk '$2==201 {print $1}' "$f" >"$scratch/ms"
    ok="$(wc -l <"$scratch/ms" | tr -d ' ')"
    errs=$((total - ok))
    p95="$(pct "$scratch/ms" 95)"
    err_pct="$(awk -v e="$errs" -v t="$total" 'BEGIN {if (t==0) print 0; else printf "%.1f", 100*e/t}')"
    printf '| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n' "$level" "$total" \
      "$(awk -v n="$ok" -v s="$step_s" 'BEGIN {printf "%.2f", n/s}')" \
      "$(pct "$scratch/ms" 50)" "$p95" "$(pct "$scratch/ms" 99)" "$errs" \
      "$(awk -v e="$errs" -v t="$total" 'BEGIN {if (t==0) print "-"; else printf "%.1f%%", 100*e/t}')" \
      "$(awk '$2==201 {n++; if ($4=="warm") w++} END {if (n==0) print "-"; else printf "%.0f%%", 100*w/n}' "$f")" "$min_avail" \
      "$(awk -v a="$cpu0" -v b="$cpu1" 'BEGIN {split(a, x, " "); split(b, y, " "); t=y[1]-x[1]; if (t<=0) print "-"; else printf "%.0f%%", 100*(1-(y[2]-x[2])/t)}')" "$pending" >>"$result"
    cp "$f" "$out/load-$level.txt"
    # Let ended sessions drain before the next level.
    drain 180 || log "sessions still live after level $level"
    if [[ -z "$saturated" && "$p95" =~ ^[0-9]+$ ]] && ((p95 > max_p95)); then
      saturated="p95 create latency passed ${max_p95} ms at concurrency $level"
      [[ "$stop_p95" == 1 ]] && stop_reason="$saturated"
    fi
    if awk -v e="$err_pct" -v m="$max_err" 'BEGIN {exit !(e > m)}'; then
      stop_reason="error rate ${err_pct}% above ${max_err}% at concurrency $level"
    fi
    [[ -n "$stop_reason" ]] && break
  done
  [[ -n "$saturated" ]] && printf '\nSaturation: %s\n' "$saturated" >>"$result"
  [[ -n "$stop_reason" ]] && printf '\nStopped: %s\n' "$stop_reason" >>"$result"
  printf '\nLeaks after the ramp: %s\n' "$(leak_free 90)" >>"$result"
  cat "$result"
}

# cpu_ticks prints the host's total and idle (idle+iowait) CPU ticks.
cpu_ticks() { awk '/^cpu / {t=0; for (i=2; i<=NF; i++) t+=$i; print t, $5+$6; exit}' /proc/stat; }

live_count() { psql "SELECT count(*) FROM sessions WHERE status IN ('PENDING','RUNNING')"; }
drain() {
  local i
  for ((i = 0; i < $1; i++)); do
    [[ "$(live_count)" == 0 ]] && return 0
    sleep 1
  done
  return 1
}

# leaks: session Pods and Secrets must match live sessions, warm Pods must
# match pool rows. Prints "ok" or the counts.
leaks() {
  local live pods warm_rows warm_pods secrets
  live="$(live_count)"
  pods="$(kubectl -n "$sns" get pods -l 'openbase.io/managed=true,!openbase.io/warm' --no-headers 2>/dev/null | wc -l | tr -d ' ')"
  warm_pods="$(kubectl -n "$sns" get pods -l openbase.io/warm --no-headers 2>/dev/null | wc -l | tr -d ' ')"
  warm_rows="$(psql "SELECT count(*) FROM warm_sandboxes")"
  secrets="$(kubectl -n "$sns" get secrets -l openbase.io/managed=true --no-headers 2>/dev/null | wc -l | tr -d ' ')"
  if [[ "$pods" == "$live" && "$warm_pods" == "$warm_rows" && "$secrets" == $((live + warm_pods)) ]]; then
    echo ok
  else
    echo "live=$live sessionPods=$pods warmPods=$warm_pods warmRows=$warm_rows secrets=$secrets"
  fi
}
leak_free() {
  local i r
  for ((i = 0; i < $1; i++)); do
    r="$(leaks)"
    [[ "$r" == ok ]] && { echo ok; return; }
    sleep 2
  done
  echo "$r"
}

failed=0
results=()
check() {
  local name="$1" want="$2" got="$3"
  if [[ "$got" == "$want" ]]; then
    results+=("| $name | ok | $got |")
    printf 'ok    %-50s %s\n' "$name" "$got"
  else
    results+=("| $name | FAIL | $got (want $want) |")
    printf 'FAIL  %-50s %s (want %s)\n' "$name" "$got" "$want"
    failed=1
  fi
}
measure() { results+=("| $1 | measured | $2 |"); printf 'time  %-50s %s\n' "$1" "$2"; }
owner_of() { psql "SELECT coalesce(owner,'') FROM sessions WHERE id='$1'"; }
# wait_until SECONDS FUNCTION ARGS...: polls every 250 ms.
wait_until() {
  local limit_s="$1" i
  shift
  for ((i = 0; i < limit_s * 4; i++)); do
    "$@" >/dev/null 2>&1 && return 0
    sleep 0.25
  done
  return 1
}
cdp_ok() { [[ "$(curl -s -o /dev/null -w '%{http_code}' -H "X-BB-API-Key: $key" "$base/v1/sessions/$1/debug")" == 200 ]]; }
is_status() { [[ "$(status_of "$1")" == "$2" ]]; }
not_running() { local s; s="$(status_of "$1")"; [[ -n "$s" && "$s" != RUNNING && "$s" != PENDING ]]; }
owner_is_not() { local o; o="$(owner_of "$1")"; [[ -n "$o" && "$o" != "$2" ]]; }
owned() { [[ -n "$(owner_of "$1")" ]]; }
ready() { curl -fsS "$base/readyz" >/dev/null; }
api_up() { ready && [[ "$(curl -s -o /dev/null -w '%{http_code}' -H "X-BB-API-Key: $key" "$base/v1/sessions/$1")" == 200 ]]; }

pg_ip=""
partition_postgres() {
  local node
  pg_ip="$(kubectl -n "$ns" get pod "$fullname-postgres-0" -o jsonpath='{.status.podIP}')"
  node="$(kubectl -n "$ns" get pod "$fullname-postgres-0" -o jsonpath='{.spec.nodeName}')"
  # Drop every packet to and from Postgres on its node, established
  # connections included: a partition, not a refused connection.
  docker exec "$node" iptables -I FORWARD 1 -d "$pg_ip" -j DROP
  docker exec "$node" iptables -I FORWARD 1 -s "$pg_ip" -j DROP
  printf '%s' "$node" >"$scratch/pg-node"
}
heal_postgres() {
  [[ -n "$pg_ip" && -f "$scratch/pg-node" ]] || return 0
  local node
  node="$(cat "$scratch/pg-node")"
  docker exec "$node" iptables -D FORWARD -d "$pg_ip" -j DROP || true
  docker exec "$node" iptables -D FORWARD -s "$pg_ip" -j DROP || true
  rm -f "$scratch/pg-node"
}

chaos() {
  local lease=5 id id2 t0 owner pod code ms path node i burst warm cold errs cid pid
  install "" "$pool" "$replicas" "${lease}s"
  wait_pool "$pool" 300 || fail "warm pool did not fill"

  # 1. The replica that owns a live session is killed without a graceful stop.
  read -r _ code id _ < <(create '{"keepAlive":true,"timeout":600}')
  [[ "$code" == 201 ]] || fail "create failed: HTTP $code"
  owner="$(owner_of "$id")"
  # SIGKILL the process inside the node first: deleting the Pod, even with
  # --force, lets the kubelet send SIGTERM, and the replica would then hand
  # its sessions over cleanly instead of letting its lease lapse.
  # jsonpath prints no trailing newline, so read returns 1 at EOF.
  read -r node cid < <(kubectl -n "$ns" get pod "$owner" -o jsonpath='{.spec.nodeName} {.status.containerStatuses[0].containerID}') || true
  [[ -n "$node" && -n "$cid" ]] || fail "no node or container for replica $owner"
  pid="$(docker exec "$node" crictl inspect -o go-template --template '{{.info.pid}}' "${cid#containerd://}")"
  t0="$(now_ms)"
  docker exec "$node" kill -9 "$pid"
  kubectl -n "$ns" delete pod "$owner" --grace-period=0 --force >/dev/null 2>&1
  if wait_until 90 owner_is_not "$id" "$owner"; then
    ms=$(($(now_ms) - t0))
    measure "replica killed: session adopted after" "$ms ms (lease ${lease}s)"
    check "replica killed: adopted only once the lease lapsed" yes "$( ((ms >= lease * 1000)) && echo yes || echo "no: $ms ms")"
  else
    check "replica killed: session adopted" yes no
  fi
  check "replica killed: session still RUNNING" RUNNING "$(status_of "$id")"
  check "replica killed: CDP debug answers" yes "$(wait_until 30 cdp_ok "$id" && echo yes || echo no)"
  kubectl -n "$ns" rollout status "deploy/$fullname" --timeout=3m >/dev/null
  release "$id"
  check "replica killed: released -> COMPLETED" COMPLETED "$(wait_until 30 is_status "$id" COMPLETED && echo COMPLETED || status_of "$id")"

  # 2. A session Pod is deleted.
  read -r _ code id _ < <(create)
  pod="$(kubectl -n "$sns" get pods -l "openbase.io/session-id=$id" -o jsonpath='{.items[0].metadata.name}')"
  t0="$(now_ms)"
  kubectl -n "$sns" delete pod "$pod" --wait=false >/dev/null
  wait_until 60 not_running "$id" && measure "session Pod deleted: ended after" "$(($(now_ms) - t0)) ms"
  check "session Pod deleted -> ERROR session_lost" "ERROR session_lost" "$(status_of "$id") $(reason_of "$id")"

  # 3. A burst larger than the pool drains it.
  wait_pool "$pool" 300 || log "pool not full before the burst"
  burst=$((pool + 3))
  for ((i = 0; i < burst; i++)); do create >"$scratch/burst-$i" & done
  wait
  warm=0 cold=0 errs=0
  for ((i = 0; i < burst; i++)); do
    read -r ms code id path <"$scratch/burst-$i"
    if [[ "$code" != 201 ]]; then errs=$((errs + 1)); continue; fi
    [[ "$path" == warm ]] && warm=$((warm + 1))
    [[ "$path" == cold:pool_empty ]] && cold=$((cold + 1))
    release "$id"
  done
  check "pool drained: every create succeeded" 0 "$errs"
  check "pool drained: 1..pool warm claims" yes "$( ((warm >= 1 && warm <= pool)) && echo yes || echo "no: $warm")"
  check "pool drained: the rest started cold:pool_empty" "$((burst - warm))" "$cold"
  t0="$(now_ms)"
  if wait_pool "$pool" 300; then measure "pool drained: refilled after" "$(($(now_ms) - t0)) ms"; else check "pool refilled" yes no; fi

  # 4. Postgres is partitioned from everything for two leases plus.
  read -r _ code id _ < <(create '{"keepAlive":true,"timeout":600}')
  partition_postgres
  sleep $((lease * 2 + 3))
  code="$(create | awk '{print $2}')"
  check "partition: API refuses creates" yes "$([[ "$code" != 201 ]] && echo yes || echo "no: $code")"
  heal_postgres
  t0="$(now_ms)"
  wait_until 120 api_up "$id" && measure "partition healed: API answers after" "$(($(now_ms) - t0)) ms"
  wait_until 60 owned "$id" && measure "partition healed: session owned again after" "$(($(now_ms) - t0)) ms"
  read -r _ code id2 _ < <(create)
  check "partition healed: creates work" 201 "$code"
  [[ "$id2" != - ]] && release "$id2"
  check "partition: keepAlive session survived" RUNNING "$(status_of "$id")"
  check "partition: CDP debug answers" yes "$(wait_until 30 cdp_ok "$id" && echo yes || echo no)"
  release "$id"

  # 5. The worker node container is killed and restarted: every Pod on it
  # (control plane, Postgres, sessions, warm sandboxes) dies with it.
  read -r _ code id _ < <(create '{"keepAlive":true,"timeout":600}')
  node="$(kubectl -n "$sns" get pods -l "openbase.io/session-id=$id" -o jsonpath='{.items[0].spec.nodeName}')"
  t0="$(now_ms)"
  docker kill "$node" >/dev/null
  sleep 5
  docker start "$node" >/dev/null
  if wait_until 400 api_up "$id"; then
    measure "node restarted: API ready after" "$(($(now_ms) - t0)) ms"
  else
    check "node restarted: API ready" yes no
  fi
  wait_until 180 not_running "$id" && measure "node restarted: lost session ended after" "$(($(now_ms) - t0)) ms"
  check "node restarted: session -> ERROR session_lost" "ERROR session_lost" "$(status_of "$id") $(reason_of "$id")"
  t0="$(now_ms)"
  if wait_pool "$pool" 300; then measure "node restarted: pool refilled after" "$(($(now_ms) - t0)) ms"; else check "node restarted: pool refilled" yes no; fi
  read -r _ code id _ < <(create)
  check "node restarted: creates work" 201 "$code"
  [[ "$id" != - ]] && release "$id"

  drain 120 || true
  check "no leaked Pods, Secrets or pool rows" ok "$(leak_free 90)"
  check "leader lease held" 1 "$(psql "SELECT count(*) FROM leader_leases WHERE name='leader' AND expires_at > now()")"
  {
    printf '| case | result | detail |\n|---|---|---|\n'
    printf '%s\n' "${results[@]}"
  } >"$out/chaos.md"
  cat "$out/chaos.md"
  exit "$failed"
}

case "${1:-}" in
latency) latency ;;
load) load ;;
chaos) chaos ;;
down)
  helm uninstall "$release" -n "$ns" --wait >/dev/null 2>&1 || true
  kubectl delete namespace "$ns" "$sns" --wait=true --ignore-not-found >/dev/null 2>&1 || true
  ;;
*) fail "usage: $0 latency|load|chaos|down" ;;
esac
