#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

# Reference Kubernetes cluster for OpenBase: kind with one control-plane node
# and one or two workers, gVisor (runsc) installed inside the node containers.
# Nothing is installed on the host: runsc, its shim and the containerd runtime
# entry live only in the kind node containers, on their own Docker network.
#
#   scripts/k8s-reference-cluster.sh up      create (or reuse) the cluster
#   scripts/k8s-reference-cluster.sh down    delete it and its data
#   scripts/k8s-reference-cluster.sh status  show nodes and runtime classes
#
# Settings (environment):
#   OPENBASE_K8S_CLUSTER      cluster name               (openbase-k8s)
#   OPENBASE_K8S_WORKERS      worker nodes, 1 or 2       (1)
#   OPENBASE_K8S_HOST_PORT    127.0.0.1 port for the API NodePort 30080 (18200)
#   OPENBASE_K8S_API_PORT     127.0.0.1 port for kube-apiserver (18201)
#   OPENBASE_K8S_NODE_MEMORY  memory cap per worker node  (6g)
#   OPENBASE_K8S_CP_MEMORY    memory cap of the control-plane node (3g)
#   OPENBASE_K8S_STATE        kubeconfig, node data and gVisor downloads
#                             (${XDG_CACHE_HOME:-$HOME/.cache}/openbase-k8s)
#   GVISOR_RELEASE            gVisor release directory    (20261116)
#   OPENBASE_K8S_GVISOR_PLATFORM  runsc platform: systrap or kvm (systrap).
#                             kvm needs /dev/kvm on the host; on the reference
#                             VPS it made no measurable difference to Chromium start.
#   KIND_NODE_IMAGE           kind node image             (kind's default)
#
# The kubeconfig is written to $OPENBASE_K8S_STATE/kubeconfig, never to ~/.kube.
set -euo pipefail

fail() { printf 'k8s-reference-cluster: %s\n' "$*" >&2; exit 1; }
log() { printf 'k8s-reference-cluster: %s\n' "$*" >&2; }

cluster="${OPENBASE_K8S_CLUSTER:-openbase-k8s}"
workers="${OPENBASE_K8S_WORKERS:-1}"
host_port="${OPENBASE_K8S_HOST_PORT:-18200}"
api_port="${OPENBASE_K8S_API_PORT:-18201}"
node_memory="${OPENBASE_K8S_NODE_MEMORY:-6g}"
cp_memory="${OPENBASE_K8S_CP_MEMORY:-3g}"
state="${OPENBASE_K8S_STATE:-${XDG_CACHE_HOME:-$HOME/.cache}/openbase-k8s}"
gvisor_release="${GVISOR_RELEASE:-20261116}"
gvisor_platform="${OPENBASE_K8S_GVISOR_PLATFORM:-systrap}"
network="$cluster-kind"
kubeconfig="$state/kubeconfig"

[[ "$cluster" =~ ^[a-z0-9][a-z0-9-]{0,40}$ ]] || fail "OPENBASE_K8S_CLUSTER must be a short DNS label"
[[ "$workers" =~ ^[12]$ ]] || fail "OPENBASE_K8S_WORKERS must be 1 or 2"
[[ "$gvisor_platform" =~ ^(systrap|kvm)$ ]] || fail "OPENBASE_K8S_GVISOR_PLATFORM must be systrap or kvm"
for tool in docker kind kubectl curl sha512sum tar; do
  command -v "$tool" >/dev/null || fail "required command '$tool' is missing"
done
# kind creates its node network under this name instead of the shared "kind".
export KIND_EXPERIMENTAL_DOCKER_NETWORK="$network"

nodes() { kind get nodes --name "$cluster" 2>/dev/null; }

fetch_gvisor() {
  local dir="$state/gvisor/$gvisor_release" url
  url="https://storage.googleapis.com/gvisor/releases/release/$gvisor_release/x86_64/gvisor.tar.bz2"
  if [[ ! -x "$dir/runsc" || ! -x "$dir/containerd-shim-runsc-v1" ]]; then
    log "downloading gVisor $gvisor_release"
    mkdir -p "$dir"
    curl -sSfL --retry 3 -o "$dir/gvisor.tar.bz2" "$url"
    curl -sSfL --retry 3 -o "$dir/gvisor.tar.bz2.sha512" "$url.sha512"
    (cd "$dir" && sha512sum -c --quiet gvisor.tar.bz2.sha512) || fail "gVisor checksum mismatch"
    tar -xjf "$dir/gvisor.tar.bz2" -C "$dir"
    rm -f "$dir/gvisor.tar.bz2"
  fi
  printf '%s' "$dir"
}

# install_gvisor copies runsc into one node container and writes the runsc
# config the containerd handler points at. The shim reads both when a sandbox
# starts, so containerd needs no restart.
install_gvisor() {
  local node="$1" dir="$2"
  docker cp "$dir/runsc" "$node:/usr/local/bin/runsc"
  docker cp "$dir/containerd-shim-runsc-v1" "$node:/usr/local/bin/containerd-shim-runsc-v1"
  if [[ -d "$dir/gvisor-bin" ]]; then
    docker exec "$node" rm -rf /usr/local/bin/gvisor-bin
    docker cp "$dir/gvisor-bin" "$node:/usr/local/bin/gvisor-bin"
  fi
  docker exec "$node" sh -c 'chmod 0755 /usr/local/bin/runsc /usr/local/bin/containerd-shim-runsc-v1 && /usr/local/bin/runsc --version >/dev/null'
  printf '[runsc_config]\n  platform = "%s"\n' "$gvisor_platform" | docker exec -i "$node" sh -c 'cat > /etc/containerd/runsc.toml'
}

up() {
  # Every kubelet needs inotify instances; hosts that run many containers
  # exhaust the default 128 per user and the worker's kubelet then exits.
  local inotify
  inotify="$(cat /proc/sys/fs/inotify/max_user_instances 2>/dev/null || echo 0)"
  if (( inotify < 512 )); then
    fail "fs.inotify.max_user_instances is $inotify; kind workers need 512 or more (as root: sysctl -w fs.inotify.max_user_instances=512)"
  fi
  mkdir -p "$state"
  chmod 0700 "$state"
  local dir
  dir="$(fetch_gvisor)"
  if nodes | grep -q .; then
    log "cluster $cluster exists; reusing it"
    kind export kubeconfig --name "$cluster" --kubeconfig "$kubeconfig" >/dev/null
  else
    local config="$state/kind.yaml" i
    mkdir -p "$state/nodes/control-plane"
    {
      printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\n'
      printf 'networking:\n  apiServerAddress: 127.0.0.1\n  apiServerPort: %s\n' "$api_port"
      # Per-pod PID limit: Kubernetes has no per-container PID field, so the
      # kubelet enforces the same 1024 default the Docker driver sets.
      printf 'kubeadmConfigPatches:\n- |\n  kind: KubeletConfiguration\n  podPidsLimit: 1024\n'
      printf 'containerdConfigPatches:\n- |-\n  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runsc]\n    runtime_type = "io.containerd.runsc.v1"\n  [plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runsc.options]\n    TypeUrl = "io.containerd.runsc.v1.options"\n    ConfigPath = "/etc/containerd/runsc.toml"\n'
      printf 'nodes:\n- role: control-plane\n'
      printf '  extraPortMappings:\n  - {containerPort: 30080, hostPort: %s, listenAddress: 127.0.0.1}\n' "$host_port"
      printf '  extraMounts:\n  - {hostPath: %s, containerPath: /var/lib/containerd}\n' "$state/nodes/control-plane"
      for ((i = 1; i <= workers; i++)); do
        mkdir -p "$state/nodes/worker$i"
        printf -- '- role: worker\n  extraMounts:\n  - {hostPath: %s, containerPath: /var/lib/containerd}\n' "$state/nodes/worker$i"
      done
    } >"$config"
    local args=(create cluster --name "$cluster" --config "$config" --kubeconfig "$kubeconfig" --wait 180s)
    if [[ -n "${KIND_NODE_IMAGE:-}" ]]; then args+=(--image "$KIND_NODE_IMAGE"); fi
    kind "${args[@]}"
  fi
  local node
  for node in $(nodes); do
    if [[ "$node" == *control-plane ]]; then
      docker update --memory "$cp_memory" --memory-swap "$cp_memory" "$node" >/dev/null
    else
      docker update --memory "$node_memory" --memory-swap "$node_memory" "$node" >/dev/null
    fi
    install_gvisor "$node" "$dir"
  done
  local want=$((workers + 1)) deadline=$((SECONDS + 180))
  until [[ "$(KUBECONFIG="$kubeconfig" kubectl get nodes --no-headers 2>/dev/null | grep -c ' Ready ')" == "$want" ]]; do
    (( SECONDS < deadline )) || fail "nodes did not all become Ready; see: docker exec $cluster-worker journalctl -u kubelet"
    sleep 3
  done
  log "ready: export KUBECONFIG=$kubeconfig"
  status
}

status() {
  KUBECONFIG="$kubeconfig" kubectl get nodes -o wide
  local node
  for node in $(nodes); do
    printf '%s: memory cap %s, runsc %s\n' "$node" \
      "$(docker inspect -f '{{.HostConfig.Memory}}' "$node")" \
      "$(docker exec "$node" /usr/local/bin/runsc --version 2>/dev/null | head -1 || echo missing)"
  done
}

down() {
  if nodes | grep -q .; then
    kind delete cluster --name "$cluster" --kubeconfig "$kubeconfig"
  fi
  if docker network inspect "$network" >/dev/null 2>&1; then
    docker network rm "$network" >/dev/null || log "network $network still in use; left in place"
  fi
  rm -rf -- "$state/nodes" "$state/kind.yaml" "$kubeconfig"
}

case "${1:-}" in
up) up ;;
down) down ;;
status) status ;;
*) fail "usage: $0 up|down|status" ;;
esac
