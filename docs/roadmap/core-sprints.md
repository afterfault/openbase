# Core infrastructure sprints: gap map

The owner's core-infra spec (2026-11-26) describes a control plane, a node
agent per host, a sandbox agent per session, a state store and a bench suite,
and orders the work in five sprints with hard gates. This page maps every
requirement and gate onto what `main` already has, records the design choice
where the spec leaves one open, and names the sprint that closes each gap.
Fetch, Search and Functions are out of scope for this track; billing, seats
and hosted-cloud code are not part of the open-source core at all.

Status was taken on `main` at a5e82d1. **Done** links the code and the test
that proves it; **partial** says what is missing; **missing** has no code yet.

## Topology: spec versus what exists

| Spec component | What plays the role today | Gap |
| --- | --- | --- |
| control-plane (stateless HTTP + WS gateway, Postgres, object store) | `cmd/openbase`: `internal/api`, `internal/gateway`, `internal/session`, `internal/store`, `internal/blob` (fs, S3). Several replicas share Postgres with leases (ARCHITECTURE.md, Replicas). | Usage ledger, context lease expiry, `fork` on Docker, `idleTimeoutSec` |
| node-agent (one daemon per node, gRPC/mTLS) | No daemon. The control plane's `internal/runtime` drivers (Docker, Kubernetes, Modal) start and stop sandboxes; the leader keeps warm pools (`internal/session/pool.go`) and reconciles orphans. On Kubernetes the kubelet and the operator are the per-node part. | Pause/Resume, profile attach, per-node reaper of stray processes, CoW storage |
| sandbox (one container/Pod/microVM per session) | One container or Pod per session running `openbase-agent` (`internal/agent`) as the supervisor: Chromium on loopback, a CDP relay with a filter, the live-view page socket, the recorder, and a loopback egress proxy that all Chromium traffic uses (`internal/agent/egress.go`). | Bandwidth diet, byte telemetry by cause, `--disable-component-update` |

**Decision: no separate node-agent daemon now.** The spec's node-agent
responsibilities are added to the existing runtime layer as optional driver
interfaces, the way `runtime.Checkpointer` already is (`Pauser`,
`ProfileAttacher`), and the reaper runs inside the agent (per sandbox) and in
the control plane's leader (per node, through the runtime's `List`). A
gRPC/mTLS daemon only becomes necessary when one control plane drives several
plain-Docker hosts or needs host-privileged work it cannot do through the
Docker API (reflink clones on an XFS volume, `cgroup.freeze` outside Docker's own
`pause`). That is Sprint 5's multi-node question, and Kubernetes already
covers multi-node today. Recorded in [DECISIONS.md](../DECISIONS.md).

## Measured: does CDP Fetch interception disable Chromium's HTTP cache?

The spec moves the diet into a proxy because "page.route()/CDP Fetch.enable
disables Chromium's HTTP cache". We measured the second half on Chromium
156.0.8078.108 (the image's): a page with four cacheable subresources
(`Cache-Control: public, max-age=3600`) loaded twice in fresh tabs, counting
server hits on the second load. Raw rows: [bench/diet/fetch-cache.jsonl](../../bench/diet/fetch-cache.jsonl),
script: [bench/diet/fetch-cache.sh](../../bench/diet/fetch-cache.sh).

| Interception on the tab | Second-load server hits | Second-load sources |
| --- | --- | --- |
| none | 1 (the `no-cache` HTML only) | 4 of 4 subresources from disk cache |
| `Fetch.enable` all requests, request stage (navigation policy URL rules) | 1 | 4 of 4 from disk cache |
| `Fetch.enable` by resource type (the `blockResources` path in new contexts) | 1 | 4 of 4 from disk cache |
| `Fetch.enable` all requests, response stage (resource-map record) | 1 | 4 of 4 from disk cache |
| `Network.setCacheDisabled` (what Playwright's `page.route()` turns on) | 5 | all from network |

So **raw CDP `Fetch.enable` does not disable the cache**; Playwright's
`page.route()` does, because Playwright also sends
`Network.setCacheDisabled`. The interception OpenBase does today (navigation
policies, resource maps, `blockResources`, and the "safe" track's interceptor)
keeps caching. The proxy is still the better place for the diet, for other
reasons: it sees every request from every context, worker and service worker
without attaching to targets, it costs no CDP round trip per request, it can
stop reading a response body (Fetch cannot stop bytes already in flight to
Chromium), and it is where the bytes are counted.

## HTTPS and the diet: what the proxy can see

A CONNECT proxy sees only `host:port` for HTTPS, which is most of the web.
Two ways to diet HTTPS:

1. **Domain lists only.** Ad and analytics hosts, and font CDNs, are visible
   at CONNECT. Fonts and media served from a site's own host are not, and
   neither is any size. This cannot reach the 45% target on pages whose weight
   is first-party images and media.
2. **TLS interception inside the sandbox.** The agent generates a CA key pair
   in memory at start (ECDSA P-256), never writes it to disk or sends it
   anywhere, and adds its SPKI hash to the Chromium flag
   `--ignore-certificate-errors-spki-list` (the self-connect certificate
   already uses this flag). Only that sandbox's Chromium accepts leaf
   certificates the agent signs; nothing is added to a system or NSS trust
   store. With the request visible, the proxy classifies by
   `Sec-Fetch-Dest` (font, image, video, audio, track), `Sec-Purpose`
   (prefetch), the host, and the response's `Content-Type` and
   `Content-Length`, and verifies the origin's certificate itself against the
   image's CA bundle (or not, when the session set
   `ignoreCertificateErrors`).

**Decision: (2), only for sessions that ask for a diet.** `diet: "off"`
(the default) never intercepts, so Browserbase behaviour, certificate errors
and pinning stay exactly as they are. Sessions with `"agent"` or
`"strict"` get interception; the costs are that an origin's certificate
failure shows to the page as a failed TLS handshake (a network error) rather
than a Chromium certificate interstitial, that client certificates are not
supported there, and that origins see Go's TLS and HTTP/2 fingerprint instead
of Chromium's. All three are documented with the option. Hosts that
challenge the interceptor are relayed untouched instead of intercepted
(DECISIONS 2026-11-28), so Chromium's own handshake reaches them. The interception point is also the right
hook for request headers that must not disable caching (for example the
"botauth" track's Web Bot Auth signatures); see Coordination below.

**What the 45% gate is measured on.** Bytes on the wire between the sandbox's
proxy and the network (TCP payload in both directions, TLS included), counted
at the proxy's dial for every connection of the session, for one cold page
load per URL (load event plus a fixed quiet window), diet `off` against diet
`agent` on the same URL list, run back to back. A subset is repeated through
a real upstream proxy to show the count equals what that proxy carries. The
reduction is reported per URL and in aggregate (sum of bytes), with raw rows,
host label, commit and image digest committed under `bench/diet/`.

## Requirements

### Module 1: control plane

| Requirement | Status on main | Where / design choice | Sprint |
| --- | --- | --- | --- |
| `X-BB-API-Key` auth | Done | `internal/api` (also `Authorization: Bearer`); conformance `conformance/live/phase-zero.ts` | — |
| `/v1/sessions` create, get, list, update (release) | Done | `internal/api/sessions.go`; conformance phase zero | — |
| `/v1/sessions/{id}/debug` with multi-tab `pages` | Done | `internal/api/sessions.go` (`debug`); conformance `GET /v1/sessions/{id}/debug` cases | — |
| `/logs`, `/recording`, `/downloads`, `/uploads` | Done | spec/COVERAGE.md rows; conformance phase zero and one | — |
| `/v1/contexts`, `/v1/extensions` | Done | `internal/api/state.go`; conformance phase zero | — |
| `/v1/navigation-policies` | Partial | Project policy at `/v1/x/navigation-policy` with per-session narrowing (D-mx49r); Browserbase's category API needs a classification feed. Stays a documented `501` until one exists. | Not scheduled |
| `POST /v1/sessions/{id}/fork` `{count, mode: "cow"}` | Partial | Modal only, experimental, under `/v1/x/`, ends the source (`internal/session/checkpoint.go`). Docker CoW fork that keeps the source running is new. Path choice: `/v1/x/sessions/{id}/fork` (OpenBase extras live under `/v1/x/`, DECISIONS 2026-11-20), so a future Browserbase path cannot collide. | 3 |
| Session `proxy: {url, username, password, diet}` | Partial | Browserbase's `proxies` array already carries BYO upstreams (HTTP, HTTPS, SOCKS5, per-domain routes, `internal/api/egress.go`). Choice: keep `proxies` for the upstream (strict drop-in) and add `browserSettings.diet: "off" | "agent" | "strict"` as the OpenBase extension, next to `blockResources`. A second, differently shaped `proxy` field would give two ways to say the same thing. | 1 |
| Sticky IP per session | Done for BYO | Each session pins its own upstream route for its life; the operator pool picks one entry per session (`proxyRoutes`). | — |
| `idleTimeoutSec` (auto-pause) | Done | Sprint 2. `idleTimeoutSec` on create (0 or 10-21600, Docker only, 400 elsewhere); the agent reports how long no client has connected or sent a CDP message, and 0 while a client command awaits its reply (`GET /v1/activity`; Chromium's events do not count); the owning replica freezes the sandbox with Docker `pause` and thaws it on the next client message or connection (`internal/session/idle.go`, `internal/gateway` wake). A pause notice carries its decision time so a replica that relayed a message after it wakes the session; a failed pause is undone and adoption thaws an unrecorded one. `TestPausedSessionWakes`, `TestPauseAfterRelayedMessageWakes`, `TestIdleCountsOutstandingCommands`, `TestFailedPauseThaws`, `TestIdleTimeoutParams`, and the real-container cases in `TestControlPlane` (idle sleep, usage ledger and watchdog; a persisting session ended asleep keeps its context). | 2 |
| Raw CDP endpoint for OpenClaw / `connectOverCDP` | Done | `connectUrl` and `/v1/sessions/{id}/debug` `wsUrl`; Playwright `connectOverCDP` and Puppeteer cases in conformance phase zero | — |
| Context lease locks (exclusive writer, `lease_expires_at`) | Partial | `contexts.locked_by` gives one persisting session per context (409 otherwise) and unlimited readers (`internal/store/admit_state.go`, `internal/store/context_lock_integration_test.go`). Missing: an expiry, so a lock held by a dead replica's session clears without a restart. Add `lease_expires_at` renewed by the owner's heartbeat. | 3 |
| Append-only `usage_events` ledger | Done | Sprint 2, migration 126. Triggers refuse UPDATE, DELETE and TRUNCATE; with `OPENBASE_DATABASE_MIGRATE_URL` (Compose sets it) the control plane runs as a non-owner role that may only SELECT and INSERT the ledger and cannot drop the triggers (`TestLedgerAppendOnlyForAppRole`; the whole `TestControlPlane` stack runs that way). Helm and the operator still run as the owner role, where the triggers stop mistakes only. Active seconds are metered on the database clock every 15 s and at pause and stop, and each active interval totals its length rounded up to a whole second; byte rows are the increases of the agent's running totals (`internal/store/usage.go`). `TestUsageLedger*` in `internal/store/usage_integration_test.go`. Also records `idle_resumed`, which the spec does not name but exact active time needs. No billing. | 2 |

### Module 2: node agent (runtime layer)

| Requirement | Status on main | Where / design choice | Sprint |
| --- | --- | --- | --- |
| RuntimeDriver: SpawnWarm, AttachProfile, Pause/Resume, Destroy | Partial | `runtime.Runtime` has Start, Inspect, List, Remove, Watch plus warm `Claim`; Modal adds `Checkpointer`; Sprint 2 adds the optional `Pauser` (Docker). `ProfileAttacher` is Sprint 3. | 2, 3 |
| Docker driver | Done | `internal/runtime/docker` | — |
| containerd + gVisor | Partial | gVisor through Docker's `runsc` runtime and Kubernetes RuntimeClass (kubernetes.md). A direct containerd driver is new. | 5 |
| Firecracker behind the same interface | Missing | | 5 (interface only) |
| Warm pool, claim returns a WS URL in < 150 ms | Done | `internal/session/pool.go`; `TestWarmPool` in `cmd/openbase/scale_integration_test.go`. Re-measured at Sprint 2 gate on commit 57b9149: 65.5 ms p50, 97.8 ms p95 from the create call to the first CDP reply, 50 claims 3 s apart from a pool of 2 (docs/benchmarks.md#warm-claim-at-core-sprint-2, raw rows `bench/core/runs/warm-claim.jsonl`). | 2 (re-measure) |
| cgroup memory.max, pids.max, CPU quota | Done | Docker `Resources{Memory, MemorySwap, NanoCPUs, PidsLimit}` (`internal/runtime/docker/docker.go`); Kubernetes limits | — |
| Explicit `/dev/shm` | Done | `OPENBASE_SESSION_SHM`, default 1 GiB. `--disable-dev-shm-usage` benchmark is new. | 5 (bench) |
| 5 s watchdog reaper (orphaned Chromium/renderers; heartbeat-expired sandboxes) | Done | Sprint 2 (`internal/agent/watchdog.go`). Every 5 s the agent kills processes init adopted (other than itself and the running browser's crash handler, which Chromium detaches on purpose) and everything below them. Every 30 s it asks `GET /internal/v1/sessions/{id}/alive`; on 410 or 20 unanswered attempts in a row it exits 75 and the session ends `session_lost`. A session that ended under 3 minutes ago answers 200 `ending`, so the agent is not stopped while the owner saves its context. The control plane's existing `clean` sweep still removes sandboxes without a live session. Unit tests in `watchdog_test.go`; the real-container case reaps an orphan made with `docker exec` and checks the crash handler survives. | 2 |
| Idle sleep (flush deltas, freeze or tear down, resumable) | Done | Sprint 2: freeze (Docker `pause`, the cgroup freezer), resumable, with the active seconds up to the pause written in the same transaction as `idle_paused`. Tear-down instead of freeze is not offered: a frozen sandbox keeps its memory, which is the cost of an instant resume. | 2 |

### Module 3: sandbox agent

| Requirement | Status on main | Where / design choice | Sprint |
| --- | --- | --- | --- |
| `--disable-background-networking` | Done | `internal/agent/run.go` `flags` | — |
| `--disable-component-update` | Done | Added to Chromium's flags in Sprint 1 (`internal/agent/run.go`) | 1 |
| `--proxy-server=127.0.0.1` so all egress uses the agent | Done | `startEgress` (`internal/agent/egress.go`); bypass is loopback plus the self-connect host only | — |
| BYO upstream proxy, HTTP/SOCKS5 with auth | Done | `dialUpstream`, `httpConnect`, `socksConnect`; `TestEgressRoutesThroughUpstream`; real browser through a customer CONNECT proxy, diet off and on, in `TestDiet` (Sprint 1). | 1 |
| Diet "agent": ad/analytics hosts, video/audio, web fonts, oversized media | Done (opt-in) | `internal/agent/diet.go`, `mitm.go`, `shape.go`; `browserSettings.diet`. The page's own site connects directly; third-party ad hosts are refused at CONNECT; other hosts are intercepted with an origin connection that copies Chromium's handshake. 0 or 1 of the test pages break per run ([benchmarks](../benchmarks.md#bandwidth-diet)). | 1 |
| Diet "strict" | Missing | "agent" plus all images and prefetches | 1 |
| Optional shared per-node static cache | Missing | Chromium's own HTTP cache stays on (no `setCacheDisabled`). A per-node shared cache would let one tenant learn what another fetched (timing) and needs per-tenant keys; deferred until there is a measured win. | Not scheduled |
| Egress filter: RFC 1918, loopback, metadata, CGNAT; DNS rebinding | Done | `netguard.Ranges`, `dialChecked`; `TestEgressDeniesPrivateRanges`, `internal/agent/rebind_test.go`; conformance navigation policy case | — |
| Navigation policies enforced | Done | navigation-policies.md; conformance "Navigation policy blocks bypass attempts" | — |
| Byte telemetry: upstream vs blocked/cached | Done | `proxyBytes` counts bytes through upstream proxies only. Sprint 1 adds all-egress bytes, blocked requests by cause and the bytes not read from cut responses, reported to the control plane and shown at `GET /v1/x/sessions/{id}/bandwidth`. Bytes of a request blocked before it was sent are not knowable without sending it, so they are counted as requests, not guessed as bytes; the bench measures the saving. | 1 |
| CDP multiplexer: agent socket plus observers; takeover without disconnecting the agent | Partial | Chromium accepts several CDP clients at once and keeps their sessions separate, so the gateway gives each client its own relay to the agent (no session-ID rewriting is needed); the live view is a separate, allowlisted page socket. Missing: a takeover lock (readonly versus takeover) and a test that a human's input does not break a running Playwright script. | 4 |
| Live frames: screencast; terminal bridge; input with `human_lock` | Partial | Screencast live view and `openbase term` exist (terminal.md); handoff links exist (MCP). The lock is new. | 4 |

### Module 4: state store

Measured inputs: the seats storage spikes (`ob-reports/seats-spikes.md` on the build host, raw rows under `openbase-cloud/spikes/seats-storage/rows/`) are the baseline for this module. Sprint 3 re-measures each number inside the real session agent before using it as a gate.

| Requirement | Status on main | Where / design choice | Sprint |
| --- | --- | --- | --- |
| Never tar the whole user-data-dir | Done (sprint 3) | A saved context holds only a keep-list (`keepTop`/`keepDefault` in `internal/agent/state.go`): cookies (session cookies too), HSTS and network state, site storage, logins and form data, preferences, history, open tabs, `Local State`. Anything not named, such as component downloads, models and shader caches, is left out, so a new Chromium cannot grow saved contexts. `TestProfileRoundTrip` checks both sides. | 3 |
| Curated CoW profile dir, cache dirs excluded | Partial | The keep-list is built; the reflink copy on XFS is not. A save is still a sealed tar of the keep-list, uploaded to the blob store. | 3 (reflink still open) |
| Cookie encryption without host keyring | Partial | Chromium on Linux without a keyring uses its fixed "basic" key, which is portable across hosts but is not real protection. Sprint 3: `--password-store=basic` explicitly for portability, and stored profiles are encrypted by OpenBase (per-context key derived from the installation key and context ID), as the tar is sealed today. | 3 |
| fork(N): quiesce, extract state, WAL checkpoint, N CoW clones on warm sandboxes, < 1.5 s | Done for Docker (sprint 3), with one difference | `POST /v1/sessions/{id}/fork {count}` forks a running session and leaves it running. State moves over CDP, not as a CoW clone of the profile directory: cookies, open tabs, and each tab's top-frame localStorage and sessionStorage. IndexedDB, Cache Storage and iframe storage are not copied. fork(10) answered in 262 ms and 293 ms with a warm pool of 10 (`TestStateStore`); without a warm pool each fork pays a cold start. Modal keeps its memory-snapshot fork. | 3 |
| No cookie loss after SIGKILL | Done (sprint 3) | The agent of a persisting session reads the cookie jar over CDP every second and uploads it when it changed. The control plane seals it as the context cookie checkpoint, and the next session restores it over the profile. `TestStateStore` writes 10 cookies, one a second, kills the sandbox 3 s after the last, and finds all 10, both after SIGKILL and after the control plane is stopped across the kill. In a mutation run with the checkpoint interval raised to an hour, all 10 were lost. Still lost: cookies set in about the last second, and non-cookie storage since the last clean save. | 3 |
| Relaunch on another host after a kill | Done (sprint 3) | `Singleton*` lock files are not on the keep-list, so a restored profile never carries them. The context writer lock is a lease that the owning replica renews; once it lapses, another session may take the context and the old holder can neither checkpoint nor save. A lock from a replica older than the lease counts as held, and a just-ended session keeps it for its final save (`TestContextWriterLease`, `TestContextLeaseEdges`). | 3 |
| Pre-started sandboxes without a browser | Missing | Measured: about 13 MiB idle and a p50 wake of 0.61 s. Sprint 2 baseline for a cheaper warm tier beside today's warm browsers. | 2 |
| Cross-node delta sync via S3 | Partial | Contexts already live in the S3 blob driver; deltas (only changed files) are new. | 5 |

### Module 5: devtools layer

| Requirement | Status on main | Where / design choice | Sprint |
| --- | --- | --- | --- |
| Artifact recorder: CDP timeline, console, network errors, MP4 | Done | Session logs (gateway journal), observability (rrweb, screencast, MP4 remux), observability.md | 4 (gate check) |
| `check_page` across viewports, JSON + screenshots | Done (MCP) | `internal/browser/check.go`, MCP tool `check_page`; REST/CLI exposure is new | 4 |
| Tunnel into the session's own namespace | Done | `internal/tunnel` (WebSocket), `internal/agent/tunnel.go`; `TestTunnelEndToEnd`; only loopback ports of active tunnels pass the proxy | — |

## Acceptance gates

| Gate | Status on main | Plan |
| --- | --- | --- |
| G1. Unmodified Stagehand, browser-use, Playwright and Puppeteer with only the base URL changed: sessions, persistent contexts, multi-tab live view, uploads/downloads, proxies, logs, recordings | Partial | Conformance (`conformance/live`) covers Playwright, Puppeteer, Stagehand 4 and the Browserbase SDK; `tasks/` covers browser-use and Stagehand agents on public sites (nightly). Proxies have no real-browser case yet: Sprint 1 adds one; Sprint 2 runs the full suite as its gate. |
| G2. Density and chaos on one 16-32 vCPU box: 50-100 sandboxes, fork(10), random Chromium kills mid-write; warm claim p95 < 200 ms; fork(10) p95 < 1.5 s; zero orphans and zero leaked RAM 10 s after teardown; zero corrupted contexts after SIGKILL | Partial | Warm claim measured (69-80 ms p95) while the pool holds a sandbox; back to back a pool of 2 drains and p95 is 1.34 s (benchmarks.md, warm claim). Kubernetes load and chaos runs exist (benchmarks.md, Kubernetes). **This VPS has 8 shared vCPUs and about 10-16 GB free**, so the 50-100 browser run cannot be done here; Sprint 5 runs a scaled-down version and records what remains for bare metal. |
| G3. 50 real-world URLs, diet off vs agent, ≥ 45% fewer upstream bytes, zero DOM/extraction breakage | Partial | Three runs at b1f1d80, with first-party hosts connected directly and other hosts intercepted with a Chromium-matched handshake. Breakage: 0, 1 and 1 page per run (microsoft.com, which also refuses this host without a diet). Bytes not met: 20.3%, 21.1%, 22.8% fewer in aggregate, per-URL median 11.9% to 15.4%, because the page's own site is no longer cut. Intercepting every host saved a median 36% but broke 2 to 4 pages per run. [benchmarks](../benchmarks.md#bandwidth-diet) |

## Sprints

| Sprint | Scope | Gate (spec) | Notes for this repo |
| --- | --- | --- | --- |
| 1 | Diet in the agent proxy (TLS interception, classifier, `browserSettings.diet`), byte telemetry, `--disable-component-update`, BYO proxy real-browser test, diet bench | Playwright + Stagehand through the agent (already true: conformance phase zero); BYO proxy works; diet "agent" ≥ 45% without disabling the HTTP cache; RFC 1918/metadata blocked | The cache is checked with the diet on (second load served from disk cache). |
| 2 | Runtime `Pauser`, idle sleep, agent watchdog reaper, `usage_events` ledger, conformance as gate | Full conformance; warm claim < 200 ms; exact per-second active time and proxy bytes in `usage_events` | No separate node daemon (decision above). |
| 3 | CoW profiles (reflink on XFS, keep-list), cookie flush protocol, lease-held lock cleanup, context lease expiry, Docker fork | Login survives sandbox restarts and node reboots; fork(10) < 1.5 s; zero cookie loss after SIGKILL, counting cookies written within 30 s of the kill | Baselines from the seats spikes, re-measured inside the real session agent |
| 4 | Takeover lock, `check_page` over REST/CLI, recordings to object storage check | Takeover without breaking the agent script; MP4 + CDP logs in object storage | |
| 5 | containerd + gVisor driver, multi-node Docker routing, density bench | 50-100 browsers on one bare-metal node; cross-node context restore from S3 | Bare-metal part cannot run on this VPS; a scaled run plus a script for real hardware. |

## Coordination with other tracks

- **safe** (safe-action mode, CDP Fetch interceptor with a header hook) and
  **botauth** (Web Bot Auth signing) intercept through CDP `Fetch`, which the
  measurement above shows keeps the HTTP cache. The diet does not touch
  `internal/agent/navigation.go` or the Fetch patterns, so their
  interception is unchanged. Proposal: once the diet's interception lands,
  header signing can move to the proxy's request hook for diet sessions,
  which also covers service workers and requests made before a target is
  attached. Not done here; it is their call.
- A diet session still applies the navigation policy, allowed domains and
  private-range checks in the same order as before: the classifier runs after
  them, so it can only refuse more.
