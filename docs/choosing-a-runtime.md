# Choosing a runtime

OpenBase runs each browser session in its own sandbox. Where that sandbox runs
is the runtime, chosen with `OPENBASE_RUNTIME`. The API, SDKs, CDP, MCP and
`openbase connect` are the same on all three, so you can start on one and
move later. A fourth runtime, Firecracker microVMs restored from a memory
snapshot, is an experiment and is not in the table; see
[below](#experimental-firecracker).

| | Docker | Kubernetes | Modal |
|---|---|---|---|
| Best for | the fastest single sessions, one machine | your own cluster, many sessions, your network rules | bursts of many sessions, checkpoint and fork |
| Start a session | warm pool claim **40 ms** p50 ([Modal comparison](benchmarks.md#modal)); warm-pool claim to first CDP reply 46.8 ms p50, 69.1 ms p95 ([Speed](benchmarks.md#against-main)); cold create about 0.85-1.1 s p50 | warm claim **58 ms** p50 (runc), 74 ms (gVisor); cold 1.6 s (runc), 3.1 s (gVisor) ([Kubernetes](benchmarks.md#create-latency-cold-vs-warm)) | create **2.15 s** p50 (best case: fast parallel resolver), 4.73 s through a slow host resolver ([Modal](benchmarks.md#modal)) |
| Many at once | limited by the machine | limited by the cluster | **90 of 90** sessions answering CDP within 6.5 s (best case: fast parallel resolver), 35.5 s through the host resolver ([Burst of 90](benchmarks.md#burst-of-90)) |
| Cost | your machine | your cluster | **about \$0.11 of Modal compute per browser-hour** at 2 CPUs and 2 GiB, billed by Modal per second while it runs ([Cost](benchmarks.md#cost)) |
| Checkpoint and fork | no | no | experimental: fork 20 sessions from one checkpoint, all answering CDP by 3.67 s (best case: fast parallel resolver) ([Checkpoint, restore and fork](benchmarks.md#checkpoint-restore-and-fork-experimental)) |
| Isolation | hardened container per session | hardened Pod per session, optionally gVisor, NetworkPolicy | one Modal sandbox per session |
| Set up | `openbase up` | Helm chart or operator ([kubernetes.md](kubernetes.md)) | a Modal token and `openbase modal image` ([runtimes/modal.md](runtimes/modal.md)) |
| Tested in CI | yes, every change | unit tests and chart checks; the kind end-to-end run has not passed in CI yet ([compatibility.md](compatibility.md#cli-and-runtimes)) | unit tests; real-Modal tests need a token and run by hand |

All numbers come from [benchmarks.md](benchmarks.md), measured on a shared
8-core VPS; read them as comparisons between rows, not as guarantees. "Best
case" rows are labelled the way benchmarks.md labels them.

## By use case

**Agent CI with deterministic runs.** Use **Docker**. Each test run gets a
fresh browser in about a second, or from the warm pool in tens of
milliseconds, on the same machine as your CI job, with no network hop to a
provider. Pin the pages the agent sees with a resource map
([deterministic runs](deterministic-runs.md)), so the same run gives the same
result even when the live site changes. The examples job in this repository does exactly this with
`openbase up`.

**Burst scraping and QA.** Use **Modal** when you need dozens of browsers for a
few minutes and do not want to keep machines for the peak: 90 sessions started
together all answered within 6.5 s in the best case, and Modal bills about \$0.11
per browser-hour only while they run. Use **Kubernetes** instead when the pages
must be reached from inside your network or the data must stay in your
cluster.

**Forked exploration.** Use **Modal** with snapshots on
(`OPENBASE_MODAL_SNAPSHOTS=true`): bring one session to an interesting state,
checkpoint it, and fork up to 50 copies that keep its pages, cookies and page
state, so an agent can try many next steps from the same point. This is
experimental; see [runtimes/modal.md](runtimes/modal.md#experimental-checkpoint-and-fork).

**Long-lived logged-in sessions.** Any runtime. Sign in once with
`openbase login URL` to save a context, then start sessions with that
context (and `keepAlive` when the agent comes back later). On **Docker** and
**Kubernetes** the sessions and saved logins stay on your machines and in your
Postgres; on **Kubernetes** you also get node-loss handling and replicas. Modal
sandboxes run on Modal's infrastructure, so keep accounts there to the ones
you are allowed to move off your network.

## Experimental: Firecracker

`OPENBASE_RUNTIME=firecracker` (with `OPENBASE_FIRECRACKER_EXPERIMENTAL=true`)
starts each session by restoring a microVM from a snapshot of a running
Chromium, so there is no warm pool and no browser boot, and it can fork a
running session with its page state, heap and in-VM connections. It needs a
Linux host with KVM, supports only sessions whose settings match the snapshot,
and is not wired into checkpoint and fork in the API yet. On the shared,
nested-virtualised test host it started single sessions in 0.9-3 s and woke
hibernated ones in 1.5-4.2 s, and started 100 sessions at once, all answering CDP within 8.8 minutes on the 1.4 cores the busy host left it. Use it to evaluate the
approach, not for production: [runtimes/firecracker.md](runtimes/firecracker.md).
