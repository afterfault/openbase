# Architecture

OpenBase runs one isolated Chromium per session and exposes it through an API
that is wire-compatible with Browserbase's v1 API. This document describes how
the pieces fit, the rules each piece must follow, and where the seams are. When
code and this document disagree, one of them is a bug: fix it or update the
document in the same pull request.

## Components

```
                agents, SDKs, Stagehand, browser-use, dashboard
                           |                     |
                     REST /v1/*          WebSocket (CDP)
                           |                     |
            +--------------v---------------------v--------------+
            |  openbase (control plane, one Go binary)          |
            |                                                   |
            |  api        Browserbase-compatible REST + /v1/x/* |
            |  gateway    authenticated CDP WebSocket proxy     |
            |  session    lifecycle state machine, timeouts     |
            |  runtime    starts and stops session sandboxes    |
            |  store      Postgres                              |
            |  blob       filesystem or S3-compatible storage   |
            +---------+--------------------------+--------------+
                      |                          |
                 Postgres                 session network (private)
                                                 |
                      +--------------------------v-------------+
                      | session sandbox (one container/session)|
                      |   openbase-agent  :9223 (token auth)   |
                      |      | supervises, proxies CDP          |
                      |   Chromium  CDP on 127.0.0.1 only       |
                      +----------------------------------------+
```

The control plane is stateless apart from Postgres and blob storage. A single
node runs everything with `docker compose up`; on Kubernetes the same binary
runs with `OPENBASE_RUNTIME=kubernetes`, and each session sandbox is a Pod in
a dedicated namespace. The Helm chart and the operator (`cmd/openbase-operator`)
install it; see [kubernetes.md](kubernetes.md).

### Control plane (`cmd/openbase`)

| Package | Owns |
| --- | --- |
| `internal/config` | Configuration from environment variables (`OPENBASE_*`). No config files are required. |
| `internal/store` | Postgres access through pgx and embedded SQL migrations. The only package that writes SQL. |
| `internal/auth` | Projects and API keys. Keys are stored as SHA-256 hashes; the plaintext is shown once at creation. |
| `internal/oauth` | The assistant sign-in: an OAuth authorization server for `/mcp`, its consent page and `/v1/x/assistants`. Off unless `OPENBASE_OAUTH=on`. |
| `internal/api` | HTTP handlers for `/v1/*` (Browserbase-compatible) and `/v1/x/*` (OpenBase extras). Request validation and response shapes live here. |
| `internal/session` | The session state machine, timeouts, keep-alive, concurrency limits, reconciliation after restarts. |
| `internal/runtime` | The `Runtime` interface and its drivers: Docker, Kubernetes ([kubernetes.md](kubernetes.md)) and Modal ([runtimes/modal.md](runtimes/modal.md)). The optional `Checkpointer` interface (memory snapshots) is Modal only. Later: Firecracker. |
| `internal/gateway` | The CDP WebSocket gateway (implements `contract.Gateway`). |
| `internal/blob` | Object storage for extensions, contexts, uploads, downloads and recordings: `fs` and `s3` drivers behind one interface. |
| `internal/keys` | Per-project data encryption keys, wrapped by the installation's local key or a project's Vault transit key; seals every stored object, rotates and destroys keys ([encryption-at-rest.md](encryption-at-rest.md)). |
| `internal/privacy` | The privacy setting of projects and sessions, and the masking of form fields in stored screenshots and frames ([privacy.md](privacy.md)). |
| `internal/contract` | Types shared across the seams above and with the session agent. Changes here need review from every owner. |

### Session agent (`cmd/openbase-agent`)

The agent is the entrypoint of every session container. It:

1. Reads its configuration from `OPENBASE_SESSION_CONFIG` (see `contract.SessionConfig`).
2. Downloads extension archives from the control plane with its own token and unpacks them.
3. Starts a virtual display (headful mode, the default) and Chromium with remote
   debugging bound to `127.0.0.1` inside the container. Chromium's own sandbox stays
   on; the container ships a seccomp profile that allows it.
4. Serves its HTTP surface on port 9223, every request authenticated with the
   per-session bearer token: `/healthz`, `/v1/info`, `/cdp` (browser-level CDP),
   `/cdp/page/{targetId}` (page-level CDP).
5. Exits with a distinct code when the browser cannot start (69) or crashes (70),
   so the runtime can record a structured failure reason.

Later phases add the screencast for live view, rrweb injection for recordings,
download capture and the egress proxy to the agent; the agent is the one place
that touches the browser, so those features do not need control-plane changes.

Observability extras run in the agent too, each off unless the session asks for it
(see [observability.md](observability.md) and [deterministic-runs.md](deterministic-runs.md)):

- **Resource maps.** The agent downloads the session's map from the internal listener
  before Chromium takes its first client and answers matching requests with
  `Fetch.fulfillRequest`, after the navigation policy's own check on the same
  interception, and refuses answers the egress proxy's floor would (domain allowlist,
  private IP literals). Record mode streams each response body from Chromium in 1 MiB
  chunks at the response stage, drops credential headers and uploads it as a stream;
  event streams and media pass through unread. In strict mode the egress proxy refuses
  every connection. Maps never add a network path, so they cannot widen egress.
- **Wire timing.** The recorder keeps Chromium's resource timing per request and a
  tap on the CDP relay times each client command from the agent's side; the control
  plane pairs those with the gateway's CDP journal to separate gateway overhead
  (`internal/wire`).
- **Stats timeline.** A one-second sampler reads the sandbox's cgroup (memory, CPU),
  `Performance.getMetrics` and the target count onto one monotonic clock with a wall
  anchor.
- **Web Bot Auth signing.** With `browserSettings.botAuth`, the agent downloads the
  project's current Ed25519 key from `GET /internal/v1/sessions/{id}/botauth-key` with its
  own token before Chromium takes its first client, keeps it in memory and refetches it
  every 10 s, so rotation and revocation reach running sessions; a key not confirmed in
  the last 15 s does not sign. Only `https` requests are signed. It signs on the same
  `Fetch.requestPaused` as the navigation policy and resource maps, last: a request the
  policy refuses or a map answers is never signed, and the rest continue with
  `Signature-Agent`, `Signature-Input` and `Signature` added to the original headers.
  Interception patterns name only the scope's hosts unless another feature needs every
  request. The signing code is a pure package (`internal/botauth`) that takes the request's
  components, so another hook can call it. The control plane serves each project's
  signed key directory publicly. See [web-bot-auth.md](web-bot-auth.md).
- **Safe-action mode.** When a session asks for it, the same CDP interceptor that
  enforces navigation policies and answers resource maps pauses state-changing requests
  (by default every method but GET, HEAD and OPTIONS, plus rules) and holds them until
  a decision arrives through the control plane, or a timeout rejects them. The order on
  each paused request is: navigation policy, resource map, safe-action hold, outgoing
  headers hook (`navigator.outgoing`), continue. The hold state machine
  (`internal/safeaction`, `Book`) knows nothing of CDP, so a future proxy hook can
  drive it too. Records go to the control plane's `safe_actions` table and out as
  webhooks. See [safe-actions.md](safe-actions.md).
- **Crash reports.** The recorder watches `Target.targetCrashed`, the agent watches
  Chromium's exit and the cgroup's `oom_kill` count, and a ring of the last 50 CDP
  method names (names only) goes with each report to
  `POST /internal/v1/sessions/{id}/crashes`. When the sandbox itself is lost, the
  control plane writes the report from the runtime's exit status.

### Browser image (`images/browser`)

Chromium (the open-source build, which still honors `--load-extension`), the
agent binary, fonts that make pages render like a desktop browser, a virtual
display server, `tini` as PID 1 and a seccomp profile. It runs as a non-root
user. The image is versioned with the repository and rebuilt within 72 hours of
a Chromium stable security release.

## Session lifecycle

Statuses and transitions follow Browserbase's documented behavior exactly:

```
            create
              |
           PENDING ---- start fails ----------------------> ERROR
              |  \--- released before running -----------> COMPLETED
     agent healthy
              |
           RUNNING ---- released (REQUEST_RELEASE) -------> COMPLETED
              |  ------ last client disconnects, no keepAlive -> COMPLETED
              |  ------ timeout (keepAlive or not) -----------> TIMED_OUT
              |  ------ browser crash / OOM / sandbox lost ---> ERROR
```

Rules:

- Final statuses (`COMPLETED`, `TIMED_OUT`, `ERROR`) never change.
- `timeout` is in seconds, from 60 to 21600, defaulting to the project's
  `defaultTimeout` (300). `expiresAt = startedAt + timeout`.
- A session with `keepAlive: false` ends when its last client disconnects. A
  session that has never had a client runs until it times out.
- Releasing a session closes every client connection with
  `DisconnectSessionEnded`, then stops the sandbox. Release is idempotent:
  releasing a finished session returns the session unchanged.
- `ERROR` means OpenBase failed. A crash in the client's own code disconnects the
  client and ends the session as `COMPLETED`, as on Browserbase.
- Every session that ends in `ERROR` records a `contract.FailureReason`.
- A project cannot run more than `concurrency` sessions at once; creating one
  more returns `429`.
- Every transition is written to Postgres before side effects that depend on it,
  so a control-plane restart can reconcile: sandboxes without a live session are
  stopped, live sessions without a sandbox end as `ERROR` / `session_lost`.

## Connecting

`POST /v1/sessions` returns `connectUrl`, a WebSocket URL on the gateway that
carries a `signingKey`: an opaque, unguessable token bound to one session and
valid only while that session runs. The gateway also accepts the legacy form
`?apiKey=...&sessionId=...`. Both forms authenticate on the upgrade request;
nothing is proxied before authentication succeeds.

The gateway proxies frames unchanged in both directions, records each CDP
command and its response for `GET /v1/sessions/{id}/logs`, closes connections
that are idle for 10 minutes (Browserbase's documented limit), and reports
connects and disconnects to the session service through
`contract.ConnectionObserver`. Logging never blocks the proxy path.

Software inside the browser can also connect to the session's own
`connectUrl`: Stagehand 4's extension does. The session agent serves that URL on
loopback inside the container (`SessionConfig.SelfConnect`), accepting only the
session's signing key, and Chromium resolves the connect host to it. These
connections never reach the gateway and do not count as clients.

## Saved contexts: keep-list, cookie checkpoints, writer leases, live fork

A context saved at the end of a session is a sealed tar of the profile's
keep-list: cookies (`Default/Cookies` on Linux, `Default/Network` elsewhere)
and the session cookies the agent saves at the profile root (`openbase-session-cookies.json`), network state
(HSTS, network hints, trust tokens), site storage (Local and Session Storage,
IndexedDB, WebStorage, Service Worker, File System), saved logins and form
data, preferences, history and the open tabs, plus `Local State`. Anything else (component downloads, models, shader and
code caches) is left out until it is named in `keepTop`/`keepDefault`
(`internal/agent/state.go`), so a new Chromium cannot silently grow saved
contexts. Chromium also runs with `--disable-component-update`.

Chromium commits its cookie database on a timer (about 30 s), so killing a
sandbox loses the cookies set since. A persisting session's agent therefore
reads the cookie jar over CDP every second and, when it changed, uploads it
(`PUT /internal/v1/sessions/{id}/cookies`); the control plane seals it
(AES-256-GCM, its own derived key) and records it as the context's cookie
checkpoint, newer than the profile. The next session with the context
restores the profile, then replaces its cookies with the checkpoint. A
checkpoint that is gone by then (superseded by a clean save) leaves the
profile as the newest state; one that cannot be read fails the start rather
than let the session checkpoint older cookies over newer ones. A clean save supersedes the
checkpoint and deletes it. Sessions that save only what their client confirms
(`openbase login`) never checkpoint. What is still lost: cookies set in about
the last second before a kill, and storage other than cookies since the last
clean save.

A persisting session holds its context's writer lock as a lease
(`contexts.lease_expires_at`, migration 127): one minute, renewed by its
replica's heartbeat for every live session it owns. A checkpoint is accepted
only from the lease holder while it runs; when a lease lapses (a replica died
and nobody adopted its sessions), another session may take the context, and
the old holder can no longer checkpoint or save over it. A lock with no lease
(written by a replica from before migration 127) counts as held while its
session is live, and a lock whose session ended in the last five minutes is
kept for that session's final save, which releases it.

`POST /v1/sessions/{id}/fork {count, waitSec, carry, stream}` (Docker runtime,
1 to 50) starts sessions that begin with a running session's cookies and open
tabs, with each tab's top-frame localStorage, sessionStorage, IndexedDB and
scroll position (typed form fields on request), while the source keeps running. JavaScript
memory, open connections, Cache Storage, service workers and iframe storage
are not copied. The source's agent reads its state over CDP, the page state
with fixed scripts in an isolated world; each fork is created like any
session (from the warm pool when one matches) and its agent writes that state
into its browser before the fork is reported running: storage and IndexedDB
before the tab loads its URL, fields and scroll after. A fork that needs a cold
start and is refused only by `OPENBASE_MAX_STARTING` waits for a slot (up to
`waitSec`). Forks take the
source's viewport, lifetime, region, proxies and egress settings, resource
blocking, CA certificates and extension. Fingerprint settings (userAgent,
locale, timezone) and `logSession` are not stored per session, so forks use
the defaults. Forks never record and never persist a context. A source asleep
under `idleTimeoutSec` answers 409. Answer: `201 {sourceId, sessions, failed,
error}`, or one line per fork as it starts with `stream`. Details:
[live-fork.md](live-fork.md).

## Idle sleep and the usage ledger

A session created with `idleTimeoutSec` (Docker runtime only) is frozen after
that many seconds in which no client connected or sent a CDP message and no
client command was still waiting for its reply (a slow navigation or a long
`Runtime.evaluate` is not idle); Chromium's events do not count, so a page with
live updates (websockets, ads, polling) still sleeps. The agent
reports its quiet time at `GET /v1/activity`; the replica that owns the session
checks it, tells every gateway the session is pausing, checks once more, then
runs Docker `pause` and records the pause. A client message or a new
connection to a paused session makes the gateway call
`contract.SessionWaker` (directly, or through a `wake:` notification to the owning
replica); the owner unpauses the container and the message, which waited in
the socket, is answered. The pause notice carries when the owner decided to
pause, and a gateway that relayed a client message after that wakes the
session even though it learned of the pause late, since that message may not
have reached the agent before the freeze. A pause that fails or times out is
undone at once, and a replica adopting a session whose sandbox is frozen
while the store shows it running (its last owner died between the two) thaws
it. While a session is paused the gateway does not ping
its agent, and the agent's own heartbeat makes no attempts, so neither side
mistakes the freeze for a dead peer.

`usage_events` is an append-only ledger (database triggers refuse updates,
deletes and truncation; with `OPENBASE_DATABASE_MIGRATE_URL` the control
plane's role also lacks those privileges and cannot drop the triggers, see
[configuration](configuration.md); without it the triggers guard against
mistakes, not against the schema's owner) with `session_claimed`, `active_heartbeat_1s`,
`idle_paused`, `idle_resumed`, `session_stopped`, `proxy_bytes_upstream` and
`proxy_bytes_saved_by_diet`. Active time is measured on the database clock
from the session's `running_at` or last resume, written every 15 s by the
owner and in the same transaction as each pause and stop; a unique index on
`(session_id, period_start)` keeps two writers from counting an interval
twice. Each active interval totals its length rounded up to a whole second.
Byte rows are the increases of the agent's running totals; a total that went
down (an agent restarted) adds nothing. The saved-bytes figure is the bytes
the diet did not read from cut responses, a lower bound: bytes of a request
blocked before it was sent are not knowable.

## Isolation and security boundaries

| Boundary | How it holds (Phase 0) | What would break it | Hardening planned |
| --- | --- | --- | --- |
| Client to session | `signingKey` or API key checked on every upgrade; project scoping on every REST call | A key accepted for the wrong project or session | Conformance tests for cross-project access on every endpoint |
| Session to session | One container or Pod per session; Chromium CDP bound to loopback; agent requires a per-session token; no shared profile directories; on Docker a network of its own per session and a firewall inside each sandbox that admits only the control plane; on Kubernetes a NetworkPolicy admits only the control plane to a session. `TestHostileNeighbour` checks it from inside a session in CI | A token valid for another session; a shared volume; a CNI that ignores NetworkPolicy | gVisor RuntimeClass (available, see kubernetes.md), Firecracker for the hosted cloud |
| Session to session (Modal) | One Modal Sandbox per session; the agent's tunnel accepts only `OPENBASE_MODAL_INBOUND_CIDRS` and still requires the session token; sandboxes are listed and swept only by the installation's tags; a Modal egress allowlist under the agent's proxy blocks private and metadata ranges | An inbound CIDR list that includes untrusted sources; a token valid for another session | Per-session tunnel credentials when Modal offers them |
| Session to host | Non-root user, all capabilities dropped, `no-new-privileges`, seccomp, memory, CPU and PID limits, read-only root filesystem with tmpfs scratch; optionally gVisor (`runsc`) on Docker or Kubernetes. `OPENBASE_SANDBOX_DEBUG` reports refused calls per session under runc ([sandbox-debugging.md](sandbox-debugging.md)) | A capability or mount that reaches the host | Warm pools hide gVisor's start-up cost for sessions that match a pool; gVisor by default is still open |
| Session to internal services | Postgres and object storage live on a network the session network cannot reach | A session container attached to the backend network | Egress proxy in the agent denying private ranges; on Kubernetes a NetworkPolicy also blocks private ranges, the API server and other Pods |
| Session to the web (navigation policies) | Per-project policy, narrowed per session; enforced by the agent's egress proxy (hosts, private networks, DNS rebinding), CDP request interception on every target including workers (full URLs), the image's Chromium policy (`file://`; `chrome://` is still open), a CDP filter in the gateway and agent, and download cancellation; see [navigation-policies.md](navigation-policies.md) | A target the agent fails to attach to; a CDP command that turns interception off; a parser differential between the filter and Chromium | Category-based policies (`/v1/navigation-policies`, planned) |
| Secrets | Read from the environment only; API keys hashed; agent tokens never returned to clients; the CDP log keeps parameters only of known commands and never holds cookie or credential headers, typed text or bodies (tested) | A token or key in a log line or API response | |
| Client to session links | Live-view, media and handoff links carry signed tokens bound to one session, expire, and can be revoked per session or for the whole project; none carries the signing key | A link that opens another session or outlives its revocation | |
| Stored data | Every stored object sealed under its project's own key (local or Vault transit) and bound to its id; unsealed objects refused; keys destroyed when the project is deleted; form fields masked in stored screenshots and frames, nothing stored under `strict` ([security-model.md](security-model.md)) | A copy of blob storage together with the database and `OPENBASE_SECRET_KEY` | |

The single-node Docker runtime needs access to the Docker socket, which is
equivalent to root on that host. Run OpenBase on a host dedicated to it. The
Kubernetes driver needs only a Role in the sessions namespace.

## Failure handling

| Failure | Detection | Result |
| --- | --- | --- |
| Chromium fails to start | Agent exit 69, or no healthy agent within the start timeout | `ERROR` / `browser_start_failed`; create returns `503` if it happens before the response |
| Chromium crashes | Agent exit 70 | `ERROR` / `browser_crashed`; clients disconnected |
| Out of memory | Runtime reports the OOM kill | `ERROR` / `out_of_memory` |
| Client network drop | WebSocket closes | Session ends (`COMPLETED`) unless `keepAlive` |
| Control plane restart | Reconciliation on start | Running sandboxes are re-attached; orphans stopped; missing ones `ERROR` / `session_lost` |
| One of several replicas lost | Its heartbeat stops for the replica lease | Another replica adopts its sessions (sandboxes keep running) and, if needed, the leader lease; see [Replicas](#replicas) |
| Modal sandbox lost, or its tunnel never opens | The sandbox leaves Modal's list (polled every 5 s) and an inspect confirms it; the tunnel wait gives up after one minute | `ERROR` / `session_lost`; a create returns `503` and the sandbox is terminated |
| No start slot, or no memory, for a cold start | A session admitted for a warm pool whose claim failed, or a cold retry, waits 5 s for a start slot and for the host to be over its memory floor | `ERROR` / `capacity`; create returns `429` with `Retry-After`, as a refusal at admission does, and a retried create with the same idempotency key is a new create |
| Setting the runtime cannot enforce | Checked by the driver before anything starts | `ERROR` / `unsupported_setting` with the reason; create returns `400`, and a retried create with the same idempotency key returns the same `400` |
| Control plane gone for a sandbox | The agent's heartbeat (`/alive`, every 30 s) gets 410, or no answer 20 times in a row. A session that ended less than 3 minutes ago still answers 200 `ending`, so the agent keeps running while the owner saves its context and removes it | The agent exits 75 and the sandbox stops; `ERROR` / `session_lost` if a replica still sees it |
| Orphaned processes in a sandbox | The agent's watchdog (every 5 s) finds processes init adopted | Killed with everything below them, except the agent and the running browser's crash handler |
| Postgres unavailable | Query errors | API returns `503`; running proxied connections continue |

Phase 1 adds browser restart with context restore (target under 5 seconds) on
top of these, as required by the reliability SLOs in the product plan.

## Replicas

Several control-plane processes can share one Postgres database. Each one
registers a row in `control_replicas` under its replica ID
(`OPENBASE_REPLICA_ID`, on Kubernetes the Pod name) and renews it every
`lease/5` (`OPENBASE_REPLICA_LEASE`, default 10 s).

**Ownership.** Every live session (`PENDING` or `RUNNING`) has one owner
replica in `sessions.owner`, which runs its lifecycle: timeouts, keep-alive,
release and the end of the session. Any replica serves requests for any
session: the gateway and the live viewer read the session's agent address from
Postgres, and a client connected through a non-owner replica is recorded in
`session_clients` so the owner counts it before ending a session without
keepAlive. A release asked of a non-owner sets `release_requested` for the
owner to act on. Writes that end a session check the owner
(`FinishOwned`), so a replica that lost a session cannot end it.

**Adoption.** On every heartbeat a replica adopts live sessions that have no
owner or whose owner's heartbeat is older than the lease, re-attaching to their
running sandboxes. A crashed replica's sessions are therefore adopted after at
most the lease plus one heartbeat interval (`lease + lease/5`). A replica that
shuts down cleanly clears the owner of its sessions, its client rows and its
replica row, and gives up the leader lease, so the others adopt at once. A
restarted process with the same replica ID reclaims its own sessions on start.

**A replica killed mid-session.** Its sandboxes keep running, since nothing
stops them: a session's browser, pages and page state survive. The clients it
proxied see their WebSocket drop once and reconnect through any other replica
(behind a load balancer, the same connect URL). The gateway there reads the
agent address from Postgres and records the client in `session_clients`, so the
reconnect works even before the session is adopted. A non-keepAlive session
adopted without a connected client gets one reattach window (1 minute plus
`OPENBASE_DISCONNECT_GRACE`) for its client to come back. A session is ended
as `session_lost` only when its sandbox is gone. Agents call back to the
`OPENBASE_INTERNAL_URL` they were started with, so with several replicas that
URL must reach any live replica (on Kubernetes, the internal Service).
`TestReplicaKilledMidSession` SIGKILLs a replica process holding two sessions
and checks all of this.

**Fencing.** A replica whose heartbeat keeps failing for a whole lease, or that
finds its row gone (another replica reaped it), fences itself: it stops every
local lifecycle loop without ending the sessions or their sandboxes, then
registers again and adopts like any other replica. This keeps two replicas
from acting on one session after a network partition.

**Leader.** One replica holds the `leader` lease, also a Postgres row with
the same lease time. The leader runs work that must happen once: expiry and
cleanup sweeps, reaping dead replicas' rows, rendering recordings and the warm
pools. When it stops, another replica takes the lease after it expires (or at
once after a clean shutdown).

**Signals.** Replicas notify each other through Postgres `LISTEN/NOTIFY` on
the channel `openbase_sessions`: `release:<id>` (a release for the owner),
`clients:<id>` (a remote client came or went), `ended:<id>` (drop local
connections of an ended session) and `pool` (warm pool rows changed). The
periodic heartbeat repeats the same checks, so a lost notification only delays
an action.

**Warm pools.** The leader keeps pre-started sandboxes for each configured pool
(`OPENBASE_WARM_POOLS`), tracked in Postgres rows with the lifecycle
`starting` -> `ready` -> `claimed` -> deleted; a ready browser older than
the pool's `maxAge` is retired (stopped and its row deleted). Any replica can
claim a ready browser for a new session whose settings match the pool
(`contract.WarmBypass`); on Kubernetes the claim relabels the Pod from warm to
the session's. Each session records how its sandbox was obtained in
`startPath`: `warm`, `cold` (warm pools off) or `cold:<reason>`, where
the reason is the setting that ruled out the first pool (`extension`,
`context`, `ca_certificates`, `fingerprint`, `viewport`, `headless`, `software_webgl`,
`egress_settings`, `self_connect`, `bot_auth`), `pool_empty` (no ready browser) or
`claim_failed` (the claim failed; the session starts cold).

## Storage

Postgres is required and is the system of record. Blob storage holds anything
large or binary: extension archives, context profiles (encrypted at rest),
uploads, downloads, recordings, observability streams and resource-map archives (tar.gz,
one per map, rows in `resource_maps`). Web Bot Auth keys are rows (`botauth_keys`): the
public key and the private seed sealed with a per-project key derived from `OPENBASE_SECRET_KEY`. Crash reports are rows (`crash_reports`), trimmed to
the newest `OPENBASE_CRASH_REPORTS_KEEP` per project. The `fs` driver suits single-node installs and replicas
sharing one volume; the `s3` driver works with AWS S3, MinIO and other compatible stores.

Deleting a project (`DELETE /v1/x/admin/projects/{id}`, [admin-api.md](admin-api.md))
runs in three recorded steps, each safe to repeat: a row in `project_deletions`
closes admission and key creation and revokes the keys (refused while sessions
are live unless forced, in which case they are released first); one
transaction deletes every row of the project, child tables first, and stores
the blob IDs it removed; then the blobs are deleted and the row is marked
finished. A call after a crash resumes at the step it stopped in. A test reads
the schema's foreign keys and fails when a new table that references a project's
rows is missing from the delete.

## API surface

`spec/browserbase/openapi.yaml` is a structural copy of Browserbase's published
API, regenerated by `scripts/sync-browserbase-spec.py`. `spec/COVERAGE.md` lists
every operation with its OpenBase status and phase. OpenBase-only endpoints
live under `/v1/x/` so they cannot collide with Browserbase paths.
Authentication accepts `X-BB-API-Key` (Browserbase's header) and
`Authorization: Bearer`.

Errors use the HTTP statuses Browserbase documents (400, 401, 403, 404, 409,
429, 500, 503) with a JSON body `{"statusCode": <int>, "error": "<reason>", "message": "<text>"}`.

Coding agents use the same API through MCP (`/mcp`, or `openbase mcp` over
stdio), which adds tools for snapshots with element refs, visual baselines,
recorded flows, a test inbox, developer tunnels, human handoff and eval runs.
See [mcp.md](mcp.md).

The same `openbase` binary is also the local client. `openbase up` writes the
embedded compose file (`deploy/compose`) under `~/.openbase/stacks/NAME/` and
runs Docker Compose; `openbase login` uses only public endpoints (contexts,
sessions with a persisted context, `/v1/x/sessions/{id}/handoffs`) and the
session's CDP connection. See [quickstart.md](quickstart.md). `openbase connect
CLIENT` (`internal/connect`) writes the MCP entry into a coding tool's own
config file, pointing at `openbase mcp`, so the tool needs no key of its own;
see [mcp.md](mcp.md#connect-a-client).

The public listener also serves `/llms.txt` and `/llms-full.txt` without
authentication: documentation for agents, embedded from `docs/llms/`.

## License boundaries

Everything in this document is AGPL-3.0-only, including the `openbase` binary,
which links the server. The Apache-2.0 parts are `examples/` and the Functions
SDK in `images/functions/shim/`; they must not import AGPL code, and
`make license-check` fails if they do or if a source file's SPDX header does
not match its directory. Release archives and images carry the license texts
and `THIRD_PARTY_NOTICES` (`scripts/notices`), and `openbase-agent licenses`
prints the agent's. See [licensing.md](licensing.md) and the root `LICENSE`.

## Testing

| Layer | Where | Runs |
| --- | --- | --- |
| Unit | `*_test.go` next to the code | Every PR |
| Integration | `//go:build integration`, real Postgres and Docker | Every PR |
| Conformance | `conformance/`, Browserbase SDK and Playwright against a live server | Every PR against OpenBase; nightly against Browserbase when a key is configured |
| Real-world tasks | `tasks/`, Stagehand and browser-use agents on public sites | Nightly and at every phase gate |
| Examples | `examples/smoke.sh`, every framework example against `openbase up` with scripted models | Every PR |
| Installer | `scripts/install-test.sh`, `install.sh` in ubuntu, debian and alpine against a locally served release | Every PR |
| Agent setup | `scripts/agent-setup-test.sh`, the commands in `docs/agents/SETUP.md` on a clean Ubuntu container | Every PR (examples job) |
| Coding-tool configs | `scripts/connect-e2e.sh`, `openbase connect` read back by the real claude, codex and gemini CLIs | By hand (needs the three CLIs) |

Nothing counts as done because a mock passed. Tests that need a browser use a
real browser.
