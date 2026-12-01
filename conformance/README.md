# Browserbase API conformance

The live suite sends requests through the official Browserbase Node and Python
SDKs and raw HTTP. Playwright, Puppeteer, and Stagehand 4 connect to the
target's real Chromium. The suite runs them serially, usually with one browser
at a time. Use dedicated test projects with access to keep-alive sessions and
browser extensions.

## Run

Install Node.js 22.18 or newer, Bun, and uv with Python 3.10 or newer. Bun
installs packages and dispatches Vitest. Vitest and the browser clients run
under Node. uv installs the locked Python SDK on the first Python test.

From the repository root, run against a disposable local installation:

```sh
make conformance
```

The launcher builds tagged browser and server images, starts a loopback-only
Compose stack, provisions two projects, runs Vitest, and removes the stack,
volumes, and tagged images. It requires Docker Compose v2 and the repository's
`deploy/compose/docker-compose.yml`. Set `OPENBASE_CI_TAG` to give the stack
and images a reproducible name. The default uses a fresh tag.

Settings for running several stacks on one Docker host:

| Variable | Default | Meaning |
| --- | --- | --- |
| `OPENBASE_PORT`, `OPENBASE_SMTP_PORT` | `8080`, `2525` | Loopback host ports for the API and the test inbox. |
| `OPENBASE_SESSION_NETWORK` | `openbase-sessions-<tag>` | Session network, per run so teardown never touches another stack. |
| `OPENBASE_CONFORMANCE_TIMEOUT` | `5400` | Seconds for the whole run (builds, start-up, suite); the run fails and tears down when it passes. |
| `OPENBASE_CONFORMANCE_WORKERS` | `2` | Vitest worker cap (`--pool=forks --maxWorkers`). |

The suite runs in its own process group (`setsid`); teardown, an interrupt or
the deadline stops the whole group, so no worker or browser outlives the run.
The launcher refuses a compose file that publishes a port off loopback or the
internal listener (`8081`).

For an existing OpenBase installation or a hosted Browserbase baseline, supply
the API key through your environment or CI secret store and run from
`conformance/`:

```sh
bun install --frozen-lockfile
CONFORMANCE_TARGET=openbase bunx vitest run
CONFORMANCE_TARGET=browserbase bunx vitest run
```

| Variable | Default and purpose |
| --- | --- |
| `CONFORMANCE_TARGET` | `openbase`. Use `browserbase` for a hosted baseline. |
| `CONFORMANCE_BASE_URL` | `http://127.0.0.1:8080` for OpenBase or `https://api.browserbase.com` for Browserbase. Use an HTTP(S) origin. |
| `CONFORMANCE_API_KEY` | Required. Key for the primary test project. |
| `CONFORMANCE_API_KEY_B` | Optional. Key for a distinct test project. Cross-project cases report a skip when absent. |
| `CONFORMANCE_PHASE` | `0`. Set to `1` to run Phase 1 too. Later cases report `skipped (phase N)`. |

Run the offline checks with `bunx vitest run --project unit`, `bunx tsc --noEmit`,
and `bun run lint`. Add `--project live` to run only target tests or
`-t 'pattern'` to focus on a case. The live preflight checks the authenticated
Projects endpoint once, before Vitest starts test workers.

## What the cases assert

### Phase 0

| Case | Assertions |
| --- | --- |
| Authentication and projects | The standard header authenticates, the Node SDK can list and retrieve projects, and OpenBase accepts a bearer header. Missing and wrong credentials return 401. With the second key configured, submitting a foreign `projectId` returns 401 and fetching it returns 404. |
| Create, retrieve, list, release | A default session is `RUNNING`, has `keepAlive: false` and region `us-west-2`, and its timestamps reflect `defaultTimeout`. The session is retrievable, appears in the unfiltered and RUNNING lists, and stays out of the COMPLETED list while running. Release yields `COMPLETED` with an end time. A repeat preserves that time. |
| Session options and invalid input | Custom timeout, nested metadata, keep-alive and the effective Chromium viewport match the request. Timeouts of 59 and 21601 seconds, an unknown region and a negative dimension return 400. A random session ID returns 404. |
| Playwright, live debug and logs | The default page loads example.com and shows its title. Debug reports a WebSocket URL and the navigated page. Logs report a `Page.navigate` request and response for that URL. |
| Puppeteer and disconnect | Puppeteer loads the same page and title. Its transport disconnect completes a non-keep-alive session within the observation window. The report includes the observed latency. |
| Legacy and released CDP | The legacy `apiKey` plus `sessionId` form upgrades. A released session rejects its original signed WebSocket URL. |
| Keep-alive and timeout | Reconnecting preserves the page URL and a window variable. The slow case leaves a session unconnected and observes `TIMED_OUT` at or after its advertised 60-second expiry. |
| Extensions | Upload a small MV3 ZIP, retrieve its metadata, load it into a session and check its content-script marker on example.com. Delete it, expect 404 on repeat, and expect 400 for a malformed ZIP. |
| Stagehand 4 | `browserbase.launch({ apiKey, baseUrl })` uploads the bundled extension and creates a session. `browser.context.pages()`, `page.goto()`, and `page.title()` exercise its browser path. `browser.close()` releases the session and deletes the extension. The test stops before model-backed `Stagehand.create()`. |
| Project isolation | Project B receives 401 or 404 for project A's session retrieve, release, debug, logs and legacy WebSocket upgrade, and for its extension retrieve and delete. B's session list excludes A's session. A can still access both resources. A signed `connectUrl` is itself a bearer credential. The test presents B's key with A's session ID. |
| Python SDK | An independent Python process sets `base_url`, then creates, retrieves, and releases a session. The same schema validator checks its wire responses. |

### Phase 1

| Case | Assertions |
| --- | --- |
| Contexts | Create and retrieve a named context. Set a cookie and localStorage in one session, release it, and restore both into a new session. An OpenBase-only SDK test checks the deprecated context update metadata. |
| Uploads | Upload bytes through the API, attach the remote file via CDP, and inspect the browser file input's filename and bytes. |
| Downloads | Trigger a small download, list it, retrieve JSON metadata, retrieve its bytes with `Accept: application/octet-stream`, and verify the SDK ZIP contains the same bytes. Delete the download. |
| Recording | Retrieve the deprecated SDK recording and check for a full rrweb snapshot associated with the session. |
| Labels | Create, rename, and list a project label. Assign it to a session, retrieve that session with `includeLabels`, and clear the assignments. Delete the label during cleanup. |
| Usage and metadata query | Require nonnegative integer usage counters. Query a unique string in `userMetadata` using the documented `q` syntax and prove that a nonmatching query returns an empty list. |

The coverage unit test matches every published and SDK-only operation to an
explicit row in [COVERAGE.md](../spec/COVERAGE.md). It lists operations without
cases, including HLS/MP4 recordings, certificates, and endpoints beyond Phase 1.
The black-box suite covers client disconnects and session timeouts. Chromium
crash, OOM, and control-plane restart require runtime integration fixtures
with control over the deployment.

## Published behavior and working assumptions

- The [vendored OpenAPI document](../spec/browserbase/openapi.yaml) controls
  field availability, status codes, and formats. Where a tested 4xx/5xx
  response has no schema, the suite uses the same error envelope published
  for labels. In particular, the exact missing/wrong key, foreign project,
  unknown session and cross-project rejection codes from the brief still
  need a hosted baseline.
- The create reference specifies `us-west-2` and the timeout bounds. The
  [session management guide](https://docs.browserbase.com/platform/browser/getting-started/manage-browser-session)
  describes project timeouts and terminal states. The suite assumes a
  successful create returns `RUNNING` immediately, expiry minus start
  equals the timeout exactly, a successful release returns `COMPLETED` with
  `endedAt` immediately, and repeated release preserves the original end time.
  The viewport reference documents dimensions but gives no minimum or
  rejection status for a negative value.
- The [keep-alive guide](https://docs.browserbase.com/platform/browser/long-sessions/keep-alive)
  documents reconnection. The 30-second disconnect window and the 25-second
  timeout observation margin are suite budgets. The suite assumes the
  unconnected fixture's `endedAt` is at least its advertised expiry, and
  allows any 4xx rejection on a released WebSocket because no exact status
  is documented there.
- The hosted legacy URL uses the hostname documented by
  [Browserbase's Stagehand Rust SDK](https://github.com/browserbase/stagehand-rust#browserbase_cdp_url).
  OpenBase uses the CDP endpoint returned by the session on the local API
  host. The brief's cross-project status alternatives remain empirical.
  Two independent project keys are required to exercise that boundary.
- The Debug and Logs reference defines fields, but gives no propagation
  SLA. The suite polls for the page and both CDP halves for up to five
  and ten seconds respectively. It expects the pinned Playwright client
  to navigate with `Page.navigate`. The extensions reference documents
  upload and a successful delete. The malformed ZIP and repeat-delete
  status codes come from the brief.
- The [contexts guide](https://docs.browserbase.com/platform/browser/core-features/contexts)
  says to wait a few seconds before reuse. The suite uses five seconds and
  checks restore in a freshly created session. The pinned SDK still types
  `uploadUrl` on create, whereas the vendored published create schema omits
  it. If returned, the validator records it as a Browserbase extra and flags
  it on OpenBase. The SDK-only PUT schema includes it and is exercised on
  OpenBase, as specified in the coverage matrix.
- The [uploads guide](https://docs.browserbase.com/platform/browser/files/uploads)
  specifies `/tmp/.uploads/<filename>` for files uploaded through the session
  API. The [downloads guide](https://docs.browserbase.com/platform/browser/files/downloads)
  specifies CDP's relative `downloads` directory and eventual visibility.
  The suite waits up to 20 seconds for its small download and allows a
  timestamp suffix on ZIP members. The pinned SDK supplies the ZIP status
  and media-type contract absent from the published OpenAPI document.
- The deprecated SDK recording type describes rrweb event fields. A full
  snapshot within 20 seconds is a suite expectation. Current hosted recording
  documentation describes HLS and MP4, so hosted rrweb availability still
  needs a baseline.
- The Python SDK is pinned to 1.25.0. The mandated Node SDK 2.28.0 was published less than seven days before
  this task. The suite uses that exact pin. Stagehand and the selected
  JavaScript tooling and clients were published at least seven days earlier.

## Reports and comparisons

Each live run writes `.results/<target>-<UTC timestamp>.json` and prints an
estimated browser-minute total. The estimate uses observed session start
and end timestamps where available and local observations otherwise.
After each case, the fixture releases sessions still running or of unknown
status, then deletes registered test resources. IDs are registered from the
wire response before schema assertions run, including for Stagehand and Python.
Release and deletion failures fail the case.

Reports include each test's status, duration, phase, operations, skip
reason and HTTP exchanges. Exchange paths use templates, and shapes record
types by path without response values. Array elements share `*` paths.
The suite validates response status, media type, and schema using the OpenAPI
references and compositions. Undeclared properties on closed response shapes
fail OpenBase and are recorded for Browserbase. Explicit dictionaries such
as `userMetadata` accept their documented arbitrary keys. Explicit WebSocket
probes and successful browser client upgrades are also recorded. Browser page
traffic and CDP frames stay outside the API report.

```sh
bun run diff .results/browserbase-<timestamp>.json .results/openbase-<timestamp>.json
```

The diff flags changed test outcomes, skip reasons, status codes, and type
signatures. It ignores timing, browser-minute estimates, and consecutive
identical exchanges on the same route, such as repeated poll attempts. Exit codes are 0 for a match, 1
for a difference, or 2 for invalid input or a read error.
