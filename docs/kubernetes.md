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
downloads, recordings and replays, exactly as it dials a container on Docker.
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
| `image`, `browser.image` | ghcr.io images, `appVersion` tag | Server and browser images. |
| `browser.prepull` | `true` | Pull the browser image on every node ahead of time. |
| `sessions.namespace` | `<release namespace>-sessions` | Sessions namespace (Pod Security `restricted`). Never `default`, `kube-*` or the release namespace. |
| `sessions.createNamespace` | `true` | With `false`, the namespace must exist and enforce Pod Security `restricted`; the install fails otherwise. |
| `sessions.egressDeny` | `[]` | Extra CIDRs sessions may never reach (`OPENBASE_K8S_EGRESS_DENY`). |
| `sessions.admissionPolicy.enabled` | `true` | ValidatingAdmissionPolicy (Kubernetes 1.30+, skipped on older clusters) limiting what the control plane can create in the sessions namespace. |
| `sessions.memory`, `cpus`, `cpuRequest`, `shm` | `2g`, `2`, `500m`, `1g` | Per-session resources. |
| `sessions.runtimeClassName` | none | e.g. `gvisor`. |
| `sessions.seccomp.install` | `true` | Install the profile on each node through the DaemonSet. |
| `gvisor.runtimeClass.create` | `false` | Create the `gvisor` RuntimeClass (handler `runsc`). |
| `postgres.bundled` | `true` | Run a single Postgres StatefulSet; set `false` and `postgres.external.existingSecret` for your own. |
| `secrets.existingSecret` | generated | Secret with `secret-key`, `admin-key` and optionally `bootstrap-api-key`. |
| `secrets.secretKey`, `secrets.adminKeyValue`, `postgres.password` | generated | Explicit values instead of generated ones. |
| `ingress.enabled` | `false` | Ingress for the public port; WebSockets must pass through. |
| `networkPolicy.enabled` | `true` | Policies for the control plane and Postgres. |
| `sessions.warmPool`, `sessions.autoscaling` | off | Reserved for Phase 2b; rendered as annotations only. |

Generated keys and the bundled Postgres password are read back from the live
Secret on every upgrade (Helm `lookup`) and the Secrets carry
`helm.sh/resource-policy: keep`, so an uninstall does not lose them. Tools
that render without cluster access (ArgoCD, Flux, `helm template`) cannot do
that lookup; the chart then fails with an error instead of generating new keys
on every sync. For GitOps, set `secrets.existingSecret` (and
`postgres.external.existingSecret` or `postgres.password`), or the explicit
values above from your secret store.

RBAC: a Role in the sessions namespace (Pods `get/list/watch/create/delete`,
Secrets `get/create/delete/patch`, NetworkPolicies `get/create/update`), plus
a small ClusterRole to read nodes and the `default/kubernetes`
EndpointSlice, which the egress deny list needs. On Kubernetes 1.30+ the
admission policy also checks every Pod the control plane's service account
creates in the sessions namespace: no host namespaces, only `emptyDir`
volumes, no init or ephemeral containers, not privileged, no privilege
escalation, no service-account token, the managed label, the configured
browser image and, if set, the runtime class. A compromised control plane can
therefore only start ordinary session Pods.

`make helm-check` runs `helm lint --strict` and `helm template` for the
bundled, external-Postgres and gVisor setups, checks that external Postgres
without a secret fails, and that the chart's seccomp profile matches the
browser image's. It runs on every PR.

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
`:latest`); a development build has no tag and needs both set. The release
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
| `warmPool.size`, `warmPool.maxAge` | **Reserved (Phase 2b).** Accepted; the `WarmPool` condition says `NotImplemented`. |
| `autoscaling.enabled`, `minSessions`, `maxSessions`, `targetUtilization` | **Reserved (Phase 2b).** Same. |

Status carries `Ready`, `Reconciled` and `SessionsNamespace` conditions,
the sessions namespace and ready replicas. Drift in owned objects is repaired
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

**Notes for Phase 2b (warm pools, autoscaling).** A warm pool should be a set of
Pods created by the control plane with the normal session labels plus a
`openbase.io/warm` label and no session ID; admission claims one by patching its
labels and handing it the session's settings through the agent API, so
per-session settings (viewport, extensions, context, proxies) must move from
the Pod environment to an agent call. The operator only sets the target size
(through an env setting on the Deployment) and reports it in status;
autoscaling the node pool belongs to the cluster autoscaler, while
`autoscaling.*` should drive the pool size from the running-session count.

## gVisor

Set `sessions.runtimeClassName=gvisor` (and `gvisor.runtimeClass.create=true`
if the cluster has no RuntimeClass yet). Chromium needs **no extra flags**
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
it is smaller; warm pools (Phase 2b) hide it. Until then raise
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