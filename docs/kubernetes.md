# Kubernetes

OpenBase runs on Kubernetes with the same control plane and session agent as
on Docker. Each session is a Pod; the control plane talks to the Kubernetes API
through client-go. There are two ways to install it:

- **Helm chart** (`deploy/helm/openbase`): the usual route.
- **Operator** (`cmd/openbase-operator`, CRD `openbase.afterfault.dev/v1alpha1`
  kind `OpenBase`): reconciles the same objects from one custom resource.

Both install the same pieces: the control-plane Deployment and Services, a
sessions namespace with least-privilege RBAC, NetworkPolicies, a node-setup
DaemonSet that installs the Chromium seccomp profile and pre-pulls the browser
image, and optionally a gVisor RuntimeClass.

## Runtime driver

`OPENBASE_RUNTIME=kubernetes` selects `internal/runtime/kubernetes`
(`docker` is the default). It implements the same `runtime.Runtime`
interface as the Docker driver, so the session lifecycle, failure reasons and
reconciliation after a restart are unchanged.

| Setting | Default | Meaning |
| --- | --- | --- |
| `OPENBASE_K8S_NAMESPACE` | `openbase-sessions` | Namespace session Pods run in. The control plane's Role is scoped to it. |
| `OPENBASE_K8S_KUBECONFIG` | in-cluster | Kubeconfig path, for running the control plane outside the cluster. |
| `OPENBASE_K8S_INSTALLATION` | `openbase` | Label value that marks this installation's Pods, so two installs can share a namespace. |
| `OPENBASE_K8S_RUNTIME_CLASS` | none | RuntimeClass for session Pods, e.g. `gvisor`. |
| `OPENBASE_K8S_SECCOMP` | `localhost/openbase/seccomp-chromium.json` | Seccomp profile: `localhost/<path>`, `RuntimeDefault` or `Unconfined`. |
| `OPENBASE_K8S_CPU_REQUEST` | `500m` | CPU request; the limit is `OPENBASE_SESSION_CPUS`. Memory request and limit are both `OPENBASE_SESSION_MEMORY`. |
| `OPENBASE_K8S_IMAGE_PULL_POLICY` | `IfNotPresent` | Pull policy for the browser image. |
| `OPENBASE_K8S_SERVICE_ACCOUNT` | namespace default | Service account for session Pods (its token is never mounted). |
| `OPENBASE_K8S_NETWORK_POLICY` | `on` | Create the session NetworkPolicy. |
| `OPENBASE_K8S_CONTROL_NAMESPACE` | required with policy on | Namespace of the control plane, which the policy lets sessions reach. |
| `OPENBASE_K8S_CONTROL_SELECTOR` | `app.kubernetes.io/name=openbase,app.kubernetes.io/component=control-plane` | Labels of the control-plane Pods. |
| `OPENBASE_INTERNAL_URL` | required | The control plane's internal Service URL, e.g. `http://ob-openbase-internal.openbase.svc:8081`. |
| `OPENBASE_K8S_EGRESS_DENY` | none | Extra CIDRs (comma-separated) sessions may never reach, even when public. The API server's addresses and every node's InternalIP and ExternalIP are added at startup. |

A session Pod has one container, the browser image running the agent:

- requests and limits from the session settings; `/dev/shm` is a memory
  `emptyDir` of `OPENBASE_SESSION_SHM`; scratch directories are `emptyDir`;
- `runAsNonRoot`, all capabilities dropped, no privilege escalation, a
  read-only root filesystem, the seccomp profile above, no service-account
  token, `enableServiceLinks: false`, `restartPolicy: Never`;
- the per-session agent token and proxy credentials in a per-session Secret
  (`openbase-session-<id>`, owned by the Pod, so Kubernetes deletes it with
  the Pod), referenced with `secretKeyRef`. They are not in the Pod spec;
  only the control plane's service account can read Secrets in the sessions
  namespace;
- tolerations for `node.kubernetes.io/not-ready` and `unreachable` of 30 s,
  so a Pod on a failed node is not kept for the default 5 minutes;
- the Pod name is `openbase-<session id>`. The runtime ID is
  `<name>/<uid>`, so a Pod recreated with the same name never counts as the
  old sandbox.

The PID limit comes from the kubelet (`podPidsLimit`), not the Pod spec;
the reference cluster sets 1024.

### Reachability

Clients never talk to session Pods. The control plane dials the agent at the
Pod IP (port 9223) for the CDP gateway, the agent API, the live view, uploads,
downloads, recordings and rendered videos, exactly as it dials a container on Docker.
Agents reach the control plane's internal listener (`0.0.0.0:8081`) through
the `<release>-internal` Service, which only session Pods may reach.

### Isolation

The driver writes one NetworkPolicy per installation
(`openbase-sessions-<installation>`) selecting its session Pods:

- ingress only from the control-plane Pods, on the agent port;
- egress to DNS in `kube-system`, to the control plane's internal port, and
  to public addresses. Private ranges (RFC 1918, CGNAT, link-local and cloud
  metadata, loopback, and the IPv6 ULA, link-local and loopback ranges) are
  excluded, unless `OPENBASE_EGRESS_ALLOW` opens them. The API server's
  endpoints and every node address are always excluded, as is
  `OPENBASE_K8S_EGRESS_DENY`. If the control plane cannot list them at
  startup it refuses to start rather than run with a partial list.

The policy is checked before every session starts and on the periodic sweep;
if it was deleted it is recreated, so a session never starts without it.

The chart and operator add policies that let only session Pods reach port
8081 and only the control plane reach Postgres. The agent's egress proxy still
checks every address, so a cluster whose CNI ignores NetworkPolicy keeps the
Phase 1 guarantees, but loses Pod-to-Pod isolation. Use a CNI that enforces
policy (Calico, Cilium, kindnet 0.24+). `scripts/k8s-netpol-probe.sh`
proves it on a live cluster: from inside a session it checks that the internal
Service, public HTTPS and DNS are open and that the control-plane's public
port, Postgres, every API server endpoint, another session, every node's
InternalIP and ExternalIP on the kubelet port and the metadata address are
closed, and that a Pod in another namespace cannot reach a session.

### Failure handling

| Failure | What Kubernetes shows | Session ends as |
| --- | --- | --- |
| Pod deleted | Pod gone | `ERROR` / `session_lost` |
| Pod evicted (node pressure, drain, preemption) | `status.reason: Evicted` or a `DisruptionTarget` condition | `ERROR` / `session_lost`, with the eviction message in `failureDetail` |
| Node lost | node `NotReady` or unreachable for 10 s (sweep) | `ERROR` / `session_lost` |
| Chromium crash | container exit 70 | `ERROR` / `browser_crashed` |
| Chromium fails to start | exit 69, or not ready in `OPENBASE_SESSION_START_TIMEOUT` | `ERROR` / `browser_start_failed` |
| Memory limit | `OOMKilled` | `ERROR` / `out_of_memory` |
| Image pull or scheduling failure | `ErrImagePull`, `Unschedulable` past the start timeout | `ERROR` / `browser_start_failed` |
| Control plane restart | Pods keep running | re-attached; orphan Pods removed |

Finished Pods are deleted. `scripts/k8s-e2e.sh` breaks live sessions (Pod
deleted, Chromium killed, OOM, eviction, control-plane restart) on a running
install and checks the recorded ending. It also deletes the session
NetworkPolicy and checks it comes back, checks that forbidden sessions
namespaces are refused and, for the operator, deletes the OpenBase with live
sessions and checks nothing is left.

## Helm chart

```sh
helm install ob deploy/helm/openbase -n openbase --create-namespace \
  --set controlPlane.publicURL=https://browsers.example.com \
  --set ingress.enabled=true --set ingress.host=browsers.example.com
```

Every value is documented in `deploy/helm/openbase/values.yaml`. The main ones:

| Value | Default | Meaning |
| --- | --- | --- |
| `image`, `browser.image` | ghcr.io images, `appVersion` tag | Server and browser images. `appVersion` is the release tag (`vX.Y.Z`), never `:latest`. |
| `postgres.image`, `nodeSetup.image`, `nodeSetup.pauseImage` | pinned by version and digest | Helper images (Postgres 17.12, busybox 1.37.0, pause 3.10). Override with your own mirror, pinned the same way. |
| `browser.prepull` | `true` | Pull the browser image on every node ahead of time. |
| `sessions.namespace` | `<release namespace>-sessions` | Sessions namespace (Pod Security `restricted`). Never `default`, `kube-*` or the release namespace. |
| `sessions.createNamespace` | `true` | With `false`, the namespace must exist and enforce Pod Security `restricted`; the install fails otherwise. |
| `sessions.egressDeny` | `[]` | Extra CIDRs sessions may never reach (`OPENBASE_K8S_EGRESS_DENY`). |
| `sessions.admissionPolicy.enabled` | `true` | ValidatingAdmissionPolicy (Kubernetes 1.30+, skipped on older clusters) limiting what the control plane can create in the sessions namespace. |
| `sessions.memory`, `cpus`, `cpuRequest`, `shm` | `2g`, `2`, `500m`, `1g` | Per-session resources. |
| `sessions.runtimeClassName` | `gvisor` | RuntimeClass of session Pods; `""` uses the node's default runtime (runc). |
| `sessions.seccomp.install` | `true` | Install the profile on each node through the DaemonSet. |
| `gvisor.runtimeClass.create` | `false` | Create the `gvisor` RuntimeClass (handler `runsc`). |
| `postgres.bundled` | `true` | Run a single Postgres StatefulSet; set `false` and `postgres.external.existingSecret` for your own. |
| `secrets.existingSecret` | generated | Secret with `secret-key`, `admin-key` and optionally `bootstrap-api-key`. |
| `secrets.secretKey`, `secrets.adminKeyValue`, `postgres.password` | generated | Explicit values instead of generated ones. |
| `ingress.enabled` | `false` | Ingress for the public port; WebSockets must pass through. |
| `networkPolicy.enabled` | `true` | Policies for the control plane and Postgres. |
| `controlPlane.replicas`, `controlPlane.replicaLease` | `1`, `10s` | Control-plane replicas and their hand-off lease; see [Replicas and warm pools](#replicas-and-warm-pools). |
| `controlPlane.autoscaling.*` | off | HorizontalPodAutoscaler on CPU, or a KEDA ScaledObject (`keda.enabled`). |
| `sessions.warmPool.size`, `pools`, `parallel` | `2`, `[]`, `2` | Pre-started browsers. `size` is a shorthand for one pool named `default`; `pools`, when set, replaces it. |
| `service.sessionAffinity` | `None` | `ClientIP` keeps a client on one replica (developer tunnels, MCP). |

Generated keys and the bundled Postgres password are read back from the live
Secret on every upgrade (Helm `lookup`) and the Secrets carry
`helm.sh/resource-policy: keep`, so an uninstall does not lose them. Tools
that render without cluster access (ArgoCD, Flux, `helm template`) cannot do
that lookup; the chart then fails with an error instead of generating new keys
on every sync. For GitOps, set `secrets.existingSecret` (and
`postgres.external.existingSecret` or `postgres.password`), or the explicit
values above from your secret store.

RBAC: a Role in the sessions namespace (Pods `get/list/watch/create/delete/patch`;
`patch` relabels a warm Pod when a session claims it;
Secrets `get/create/delete/patch`, NetworkPolicies `get/create/update`), plus
a small ClusterRole to read nodes and the `default/kubernetes`
EndpointSlice, which the egress deny list needs. On Kubernetes 1.30+ the
admission policy also checks every Pod the control plane's service account
creates in the sessions namespace: no host namespaces, only `emptyDir`
volumes, no init or ephemeral containers, not privileged, no privilege
escalation, no service-account token, the managed label, the configured
browser image and, if set, the runtime class (the installation's or any warm
pool's). A compromised control plane can
therefore only start ordinary session Pods.

`make helm-check` runs `helm lint --strict` and `helm template` for the
bundled, external-Postgres and gVisor setups, checks that external Postgres
without a secret fails, and that the chart's seccomp profile matches the
browser image's. It also renders one and several replicas, ReadWriteMany
storage, the HPA, KEDA and warm pools (`ci/warm-values.yaml`), and checks that
invalid combinations (several replicas without persistence, KEDA without
autoscaling, `size` with `pools`, an unknown pool key) fail. It checks release
pinning: the chart's `version`, `appVersion` and the operator manifest's image
carry one release tag (`scripts/release-version.sh check`), and no rendered
image is `:latest`, untagged, or (for helper images) missing a digest
(`scripts/check-pinned-images.sh`). The internal Service must stay
`ClusterIP` even when `service.type` is `LoadBalancer`. It runs on every PR.

Releases: pushing tag `vX.Y.Z` runs `scripts/release-version.sh set vX.Y.Z`,
which writes chart `version: X.Y.Z`, `appVersion: vX.Y.Z` and the operator
image tag, then renders the chart through the pinning check and attaches the
packaged chart (`openbase-X.Y.Z.tgz`) to the GitHub release.

## Operator

```sh
kubectl apply -f deploy/operator/crd/
kubectl apply -f deploy/operator/operator.yaml
kubectl apply -f deploy/operator/admission-policy.yaml   # Kubernetes 1.30+, optional
kubectl apply -f deploy/operator/example.yaml
```

The operator ships in the server image as `/usr/local/bin/openbase-operator`,
so it always matches the control plane it installs. `spec.image` and
`spec.browser.image` default to the operator's own release tag (never
`:latest`); a development build has no tag and needs both set. The node-setup
helper images (busybox, pause) are compiled in, pinned by version and digest. The release
attaches `operator.yaml`, the CRD and the admission policy with the image
pinned to that release. It does not run Postgres:
`spec.database.secretRef` names a Secret key holding the URL.

| Field | Meaning |
| --- | --- |
| `image`, `imagePullPolicy`, `imagePullSecrets` | Control-plane image. |
| `publicURL`, `connectURL` | Public base URL (required) and WebSocket base. |
| `database.secretRef` | Postgres URL (required). |
| `secrets.existingSecret`, `secrets.generateAdminKey` | Keys; generated once into `<name>-keys` and never rotated by the operator. |
| `browser.image`, `browser.prepull` | Browser image and node pre-pull. |
| `sessions.*` | Namespace (immutable once set), resources, runtime class, seccomp, NetworkPolicy, egress allow and deny lists, kubelet root. |
| `service`, `storage`, `resources`, `env` | Service type and NodePort, blob PVC, control-plane resources, extra env (wins over the operator's). |
| `service.sessionAffinity`, `storage.accessModes` | `None` or `ClientIP`; claim access modes (default `ReadWriteOnce`, fixed once the claim exists). |
| `replicas`, `replicaLease` | Control-plane replicas (default 1) and hand-off lease (default `10s`). More than one needs `storage.size`. |
| `warmPool.size`, `warmPool.pools[]`, `warmPool.parallel` | Warm pools, rendered into `OPENBASE_WARM_POOL_SIZE` or `OPENBASE_WARM_POOLS`; pool fields are the keys of that setting. |
| `autoscaling.enabled`, `minReplicas`, `maxReplicas`, `targetCPUUtilizationPercentage` | HorizontalPodAutoscaler for the control plane (defaults 2, 5, 70). |

Status carries `Ready`, `Reconciled` and `SessionsNamespace` conditions,
the sessions namespace and ready replicas (the `WarmPool` and `Autoscaling`
conditions of earlier versions are removed). An invalid scale setting (lease
out of range, a pool the control plane would reject, several replicas without
storage) fails the reconcile with `Reconciled=False` instead of a
crash-looping Deployment. With several replicas the operator also owns a
PodDisruptionBudget (`minAvailable: 1`), and with autoscaling an HPA; both are
deleted when no longer needed, and the operator leaves the Deployment's replica
count to the HPA. Drift in owned objects is repaired
on the next reconcile (at most 5 minutes).

**Sessions namespace.** The operator uses a namespace only if it created it
(owner annotation) or an admin handed it over with the label
`openbase.afterfault.dev/sessions-for=<name>.<namespace>` (the OpenBase's name
and namespace; label values cannot hold `/`). `default`, `kube-*`, the
OpenBase's own namespace and the operator's namespace are always refused. A
namespace it creates gets Pod Security `restricted`; a handed-over one must
already enforce it. A refused namespace creates nothing and shows as
`SessionsNamespace=False` with reason `ForbiddenNamespace`,
`NamespaceNotOwned` or `PodSecurityNotRestricted`. The default namespace is
`<namespace>-sessions`, so a second OpenBase in the same namespace needs its
own `sessions.namespace`. The field cannot change after creation.

**Permissions.** The operator caches only the objects it labels; other Secrets
and ConfigMaps are read with direct Gets. It cannot create Pods itself: it
binds the fixed ClusterRoles `openbase-session-manager` (in the sessions
namespace, through a RoleBinding) and `openbase-control-plane-discovery` to
each control plane, using the `bind` verb on those two names only.

**Deletion.** A finalizer stops the control plane, waits until its Pods are
gone, deletes every session Pod of the installation (their Secrets go with
them), the RoleBinding, the ClusterRoleBinding and the NetworkPolicy, and then
deletes the sessions namespace if the operator created it. A handed-over
namespace is kept.

Operator settings: `OPENBASE_OPERATOR_NAMESPACE` (its own namespace, set from
the downward API), `OPENBASE_OPERATOR_METRICS_ADDR` (`:8090`),
`OPENBASE_OPERATOR_PROBE_ADDR` (`:8091`), `OPENBASE_OPERATOR_LEADER_ELECT`
(`on`), `OPENBASE_OPERATOR_WATCH_NAMESPACE` (all) and
`OPENBASE_SECCOMP_PROFILE` (set by the image).

## Replicas and warm pools

**Replicas.** Any number of control-plane replicas share one Postgres
database. Each running session belongs to one replica, recorded in the
database; requests for it (CDP, live view, the API) work through any replica,
because the gateway looks up the session's browser address in the database.
Every replica heartbeats a lease row every `lease/5`. If a replica stops (a
crash, a node loss) its sessions and, if it held it, the leader lease are
adopted by another replica after the lease runs out: at most the lease plus
`lease/5`, so 12 s with the default `10s`. A replica that shuts down cleanly
gives up its sessions on the way out, so the others adopt them at once. Running
browsers are never restarted by a hand-off. One replica at a time is the
leader and runs the background work (expiry sweeps, recording renders, warm
pools). See [ARCHITECTURE.md](ARCHITECTURE.md#replicas).

With more than one replica (`replicas > 1` or autoscaling), Helm and the
operator switch the Deployment from `Recreate` to a rolling update
(`maxUnavailable: 0`, `maxSurge: 1`), add a PodDisruptionBudget with
`minAvailable: 1`, and set `OPENBASE_REPLICA_ID` to the Pod name.

**Storage.** Replicas share the blob volume (recordings, files), so several
replicas need persistence. With a `ReadWriteMany` volume they can run on any
node. With `ReadWriteOnce` (the default) only one node can mount it, so every
replica gets a required pod affinity to the others' node; size that node for
all of them, or use `ReadWriteMany`. Without persistence, rendering (Helm) or
the reconcile (operator) fails.

**What stays on one replica.** Developer tunnels and MCP connections live in
the memory of the replica that accepted them. A client that reconnects to
another replica loses them. Set `service.sessionAffinity: ClientIP` (or route
with sticky sessions at the ingress) if you use tunnels or the MCP endpoint
with several replicas; CDP and live-view connections need no affinity.

**Warm pools.** A warm pool keeps browsers started ahead of demand; a new
session whose settings match a pool takes one (a claim relabels the Pod) and
starts in well under a second, hiding gVisor's start-up time. A session
matches when its viewport, headless mode, user agent, locale, timezone and
egress settings equal the pool's and it asks for no extensions, browser
context or CA certificates; otherwise it starts cold. The first matching pool
wins. `sessions.warmPool.size: N` (operator: `warmPool.size`) is one pool
named `default` with the default settings; `pools` lists pools with the keys
of `OPENBASE_WARM_POOLS` ([configuration.md](configuration.md)). A pool's
`runtimeClass` overrides the installation's, and the admission policy allows
it. The leader keeps each pool at `max(size, ratio × live sessions, claims in
the last minute)`, within `min` and `max` (the ratio terms only with a
`ratio`), and retires browsers older than `maxAge`. A browser started under
other settings (browser image, RuntimeClass, limits, pool shape) is never
claimed: the leader retires it after an upgrade. Warm browsers count
against cluster capacity like sessions.

**Scaling knobs.**

| Knob | Helm | Operator | Effect |
| --- | --- | --- | --- |
| Replicas | `controlPlane.replicas` | `replicas` | Fixed control-plane count. |
| Hand-off lease | `controlPlane.replicaLease` | `replicaLease` | Adoption time after a crash (lease + lease/5). Shorter adopts faster, writes more heartbeats. |
| CPU autoscaling | `controlPlane.autoscaling.{enabled,minReplicas,maxReplicas,targetCPUUtilizationPercentage}` | `autoscaling.*` | HPA on control-plane CPU; needs `resources.requests.cpu`. |
| Session-count autoscaling | `controlPlane.autoscaling.keda.*` | none | KEDA ScaledObject on live sessions per replica, plus CPU. |
| Warm browsers | `sessions.warmPool.{size,pools}` | `warmPool.{size,pools}` | Ready browsers per pool, scaled with load by `ratio`. |
| Start concurrency | `sessions.warmPool.parallel` | `warmPool.parallel` | Concurrent warm starts per pool. |
| Session nodes | none | none | The cluster autoscaler adds nodes for pending session Pods. |

**KEDA.** With `controlPlane.autoscaling.enabled` and `keda.enabled`, the
chart renders a KEDA ScaledObject (and a TriggerAuthentication reading the
database URL Secret) instead of the HPA. It scales on
`SELECT count(*) FROM sessions WHERE status IN ('PENDING','RUNNING')` with a
target of `keda.sessionsPerReplica` (default 50) per replica, and on CPU. KEDA
must be installed; with the bundled Postgres the network policy admits the
KEDA operator (`keda.operatorNamespace`, `keda.operatorPodLabels`). The
operator has no KEDA support; apply a ScaledObject yourself and leave its
`autoscaling` off.

## gVisor

The Helm chart runs sessions under gVisor by default
(`sessions.runtimeClassName: gvisor`) with a two-browser warm pool, because a
warm claim hides gVisor's start-up cost: on the reference cluster warm creates
took p95 126 ms under gVisor against 5.7 s cold ([benchmarks](benchmarks.md#kubernetes)).
The cluster must provide a `gvisor` RuntimeClass (GKE Sandbox does), or set
`gvisor.runtimeClass.create=true` on nodes with runsc; set
`sessions.runtimeClassName=""` to use runc. The operator keeps runc as its
default. Chromium needs **no extra flags**
under gVisor: its own sandbox (namespaces plus seccomp-bpf) works inside
runsc, the profile installed for runc is accepted, and the agent detects
nothing different. Inside a session, `dmesg` shows "Starting gVisor".

The full conformance suite passes under gVisor. The cost is start-up time. On
the reference cluster (8 shared cores, load average 15-48 from other tenants,
nested virtualisation):

| Measure | runc | gVisor (systrap) |
| --- | --- | --- |
| Session create to ready, quieter host (load 15-30) | 1.5-3.5 s | 11-21 s |
| Session create to ready, busy host (load 33-48), 5 in a row | 3.4-5.5 s | 6.5-14 s (48 s for the first after install) |
| `chromium --headless --dump-dom` | 1.5 s | 15-22 s |
| 50 × fork+exec | 0.3 s | 1.8 s |

Once running, pages behave normally. The gap is gVisor's exec and page-fault
cost; neither the KVM platform nor Chromium flags (`--no-zygote`,
`--single-process`, `--disable-gpu`) changed it here. On dedicated hardware
it is smaller, and a [warm pool](#replicas-and-warm-pools) hides it for
sessions that match one. For cold starts raise
`OPENBASE_SESSION_START_TIMEOUT` (the agent waits for Chromium as long as
this allows) and client timeouts when using gVisor; `scripts/k8s-conformance.sh`
uses 60 s with a runtime class.

## Reference cluster

`scripts/k8s-reference-cluster.sh up|down` creates a kind cluster
`openbase-k8s` (one control-plane and one worker node, node image v1.37)
with runsc installed in the nodes and registered with containerd. Everything
lives in the kind containers and their Docker network; the host's Docker and
containerd are untouched. The API is on `127.0.0.1`, NodePort 30080 maps to
host port 18200. kind needs `fs.inotify.max_user_instances` of at least 512
on the host. Set `OPENBASE_K8S_GVISOR_PLATFORM=kvm` to try the KVM platform.

```sh
scripts/k8s-reference-cluster.sh up
make image BROWSER_IMAGE=openbase/browser:k8s
make image-server SERVER_IMAGE=openbase/openbase:k8s
scripts/k8s-conformance.sh                                   # runc, Helm
OPENBASE_K8S_RUNTIME_CLASS=gvisor scripts/k8s-conformance.sh # gVisor, Helm
OPENBASE_K8S_INSTALL=operator scripts/k8s-conformance.sh     # runc, operator
OPENBASE_K8S_KEEP=1 scripts/k8s-conformance.sh && scripts/k8s-e2e.sh
OPENBASE_K8S_INSTALL=operator OPENBASE_K8S_KEEP=1 scripts/k8s-conformance.sh &&
  OPENBASE_K8S_INSTALL=operator scripts/k8s-e2e.sh           # ends by deleting the OpenBase
scripts/k8s-reference-cluster.sh down
```

## CI

`make helm-check` and `make generate-check` (the CRD and deepcopy code
match the Go types) run on every PR. The Go driver and operator have unit
tests against client-go's fake clientset and controller-runtime's fake client.
The kind e2e (`.github/workflows/k8s-e2e.yml`) is manual
(`workflow_dispatch`, with a runtime-class input) and nightly: it creates
the reference cluster, builds the images, runs conformance and
`scripts/k8s-e2e.sh`, and deletes the cluster.
