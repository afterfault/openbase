# Service level objectives

These are the targets an OpenBase deployment is held to, how each one is
measured in production, and how the nightly production gate checks them before
a release (`.github/workflows/prod-gate.yml`, "Nightly gate" below).

| Objective | Target | Window |
| --- | --- | --- |
| API availability | 99.9% of API requests answered without a 5xx | 30 days |
| Create success | 99.5% of admitted creates reach RUNNING | 30 days |
| Warm create latency | p99 under 250 ms | 7 days |
| Cold create latency | p99 under 3 s | 7 days |
| Lease adoption | a dead replica's sessions are adopted within lease + 1 s | every failure |

A 99.9% month allows 43 minutes of errors; 99.5% of creates allows one failed
start in 200.

## How each one is measured

The metric names are the OpenTelemetry instruments in
[telemetry.md](telemetry.md); in Prometheus they gain `_total`, `_seconds` and
`_bucket` suffixes as usual.

**API availability.** The share of requests to the public listener that are not
answered with a 5xx, from `http.server.request.duration` (its count by
`http.response.status_code`), summed over every replica:

```promql
1 - sum(rate(http_server_request_duration_seconds_count{http_response_status_code=~"5.."}[30d]))
  / sum(rate(http_server_request_duration_seconds_count[30d]))
```

A request the load balancer could not deliver to any replica never reaches
this metric, so pair it with an external probe of `GET /readyz` every 10 s; a
failed probe counts as 10 s of unavailability. `429` answers (project or
deployment capacity) are not errors: the client is told when to retry.

**Create success.** `openbase.sessions.created` by `outcome`: `created` over
`created`, `start_failed` and `error`. `capacity` and `deployment_capacity`
(429 at admission) and `canceled` (the client went away) are left out: they
were never admitted, or not by the server's fault.

```promql
sum(rate(openbase_sessions_created_total{outcome="created"}[30d]))
  / sum(rate(openbase_sessions_created_total{outcome=~"created|start_failed|error"}[30d]))
```

**Warm and cold create latency.** `openbase.session.create.duration`, from the
API request to the RUNNING answer, for successful creates; `path="warm"` is a
create served from a warm pool, `path="cold"` one that started a sandbox
(no pool, an empty pool or a failed claim). Creates whose settings no pool can
serve (`path="bypass"`) are cold starts too and are held to the cold target.

```promql
histogram_quantile(0.99, sum by (le) (rate(openbase_session_create_duration_seconds_bucket{path="warm"}[7d])))
```

**Lease adoption.** When a replica stops heartbeating (it crashed, was killed
or lost the database), another replica adopts its sessions once
`OPENBASE_REPLICA_LEASE` has passed since its last heartbeat
(`control_replicas.heartbeat_at`). The objective is the time from that last
heartbeat to the moment `sessions.owner` names the new replica, measured with
the database's clock: at most the lease plus 1 s. The adopting replica logs
each adoption; the chaos job measures it directly.

## Admission and capacity

A create the deployment cannot start fails fast instead of waiting for the
start timeout. Two caps decide it: `OPENBASE_MAX_SESSIONS` (live sessions)
and `OPENBASE_MAX_STARTING` (sessions starting at once). With the Docker
runtime both default to `auto`, derived when the control plane starts from the
Docker host's CPUs and memory at the expected working set per session and,
with per-session networks, the Docker daemon's address pools (the log line
`session admission` shows the values and the rule that bound them;
[configuration.md](configuration.md#admission) has the arithmetic); the Helm
chart and the operator set 50 and 10, since a cluster has no single host. A
session a warm pool serves does not count as starting. A create the start cap
refuses is admitted for a warm pool only when a pool whose settings match it
has more ready browsers than creates already admitted for it that way; if its
browser then goes to another create, it waits up to 5 s for a start slot and
is then refused with the same `429` and `Retry-After`. Every cold start, first
or retried, holds a start slot. Sizing by the working set overcommits memory,
so it comes with a guard: a create is admitted only while the session host's
available memory, less the working set of each start the host does not show
yet and of the create itself, stays at or above `OPENBASE_HOST_MEMORY_FLOOR`,
and a cold start does not begin while the host is under the floor (it waits up
to 5 s, then is refused). Refused creates get `capacity: the session host is
low on memory`. The guard stops new starts; it cannot stop running sessions
from growing, which are left alone. Any other create over either cap, or over
its project's concurrency, is answered `429` with `Retry-After`
(`OPENBASE_CAPACITY_RETRY_AFTER`, 5 s by default) in a few milliseconds, and
its message says what is full and how long to wait (`capacity: 4 starting,
retry in 5 s`), since an MCP client sees the message and not the header. The
check runs in the admission transaction, under an advisory lock, so replicas
cannot together admit more than the cap. Without a cap (`0`), a create beyond
what the hosts can start waits for `OPENBASE_SESSION_START_TIMEOUT` and fails
with `503`, which counts against both availability and create success.

A start that fails says why: `docker create timed out` or `docker start timed
out` when the start timeout passed in that step, `out of memory on the session
host`, `address pool exhausted`, `ports exhausted`, `browser image missing`,
or that the session was released or timed out before its browser started.

## Nightly gate

`.github/workflows/prod-gate.yml` runs on the self-hosted runner every night,
one job at a time, each against its own fresh Postgres and the browser image
built from the commit. The jobs are Go tests behind the `gate` build tag in
`cmd/openbase/gate_integration_test.go`:

| Job | Runs | Fails when |
| --- | --- | --- |
| SLO | 30 cold creates on a stack with no pool, then 30 warm creates one at a time from a pool of two, with an API probe every 250 ms throughout; then `TestAdmissionOverCapacity` | create success under 99.5%, warm or cold p99 over its target, availability under 99.9%, or a create over capacity not refused within 1 s |
| Churn soak | 20 workers each create a session, open a page over CDP, check it and release, in a loop for 1 h (24 h on Sundays) | any container, warm-pool row or live session is left over, a cycle fails more often than 1 in 200, or the control plane's resident memory grew more than 5% |
| Chaos | two replicas on one Postgres: one killed with SIGKILL, one cut off from Postgres by a proxy that drops its connections, then Postgres restarted | adoption takes longer than lease + 1 s, a session is lost, the survivor answers any probe with a 5xx, or a Postgres restart's errors last longer than the restart plus 5 s |
| Race stress | `TestTunnelEndToEnd` (200 runs) and `TestReplicas` (20 runs; 200 from a manual dispatch) per `-cpu 1,4,16` setting, with `-race`, while one busy loop per CPU loads the host | any run fails or reports a data race |

Latency is measured by the client, from sending the create to the RUNNING
answer; p99 is the nearest-rank 99th percentile, so with 30 creates it is the
slowest one. Adoption is measured with the database's clock, from the lost
replica's last heartbeat to the moment its session's owner changes. Resident
memory is sampled after a full collection; the start value is the median over
10-25% of the run (after warm-up), the end value the median over its last 15%.

Each job writes its measurements to the run summary and to
`gate-results/<job>.json`, uploaded as an artifact. A missed threshold prints
`GATE FAIL <check>` with the value and the limit.

To run one locally (Docker and the browser image required):

```sh
OPENBASE_TEST_BROWSER_IMAGE=openbase/browser:dev OPENBASE_GATE_SOAK_DURATION=10m \
  go test -tags 'integration gate' -count=1 -v -run '^TestGateSoak$' ./cmd/openbase
```

`OPENBASE_GATE_SLO_CREATES`, `OPENBASE_GATE_SOAK_DURATION` and
`OPENBASE_GATE_SOAK_SESSIONS` shorten or lengthen the SLO and soak jobs.

### Testing the thresholds

Each threshold is itself tested by mutation: `scripts/gate-mutations.sh`
applies each patch in `scripts/gate-mutations/` to a scratch worktree of
HEAD, runs the job that guards it (shortened), and checks that the job fails
with the expected `GATE FAIL` line. It runs every job once unmutated first: a
threshold the unmutated job already misses on that host makes its mutation
inconclusive rather than caught.

| Mutation | Breaks | Job | Must print |
| --- | --- | --- | --- |
| `create-slow` | every create waits 300 ms | SLO | `warm_p99` |
| `cold-start-slow` | a cold start waits 3 s | SLO | `cold_p99` |
| `start-fails` | one cold start in five fails | SLO | `create_success` |
| `list-5xx` | one session list in twenty answers 503 | SLO | `availability` |
| `admission-off` | the deployment cap is never checked | SLO (admission test) | its failure |
| `container-leak` | teardown never removes the container | Soak | `leaked_containers` |
| `pool-row-leak` | a claimed pool row is never deleted | Soak | `leaked_pool_rows` |
| `memory-leak` | every create keeps 4 MiB | Soak | `rss_drift` |
| `adoption-late` | adoption waits twice the lease | Chaos | `kill_adoption`, `partition_adoption` |
| `adoption-loses-browser` | the adopter cannot find the sandboxes | Chaos | `kill_sessions_lost` |
| `survivor-5xx` | the flaky session list, seen by the survivor | Chaos | `kill_survivor_5xx` |
| `errors-linger` | after a 5xx the API answers 503 for 10 s more | Chaos | `pg_error_window` |
| `data-race` | an unsynchronized counter in the agent package | Race stress | a data race |
