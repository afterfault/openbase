# Decisions

Choices that shape OpenBase, newest first. Each entry records what was decided,
why, and what would make us revisit it. Where the product plan and reality
disagreed, reality won and the difference is written down here.

## 2026-11-26: Go caches on the self-hosted runner live on its disk, not in setup-go's cache (ci-cache)

setup-go's cache restore on the self-hosted runner downloaded a 14 GB archive
(the whole build cache, `-race` builds included) for about ten minutes, then
failed with "Server failed to authenticate the request" and gave up after
about 20 minutes, in every Go job. Its save at the end failed as well.

- **Persistent caches, not a shorter timeout.** The runner keeps its disk
  between jobs, so Go's own caches already persist; moving the archive around
  costs time and fixes nothing. `actions/cache` with a short timeout would only
  fail faster. Go's caches are safe for concurrent use if more runners are
  added on the same host.
- **On the volume, per repository, closed to others.** The directory sits on
  the runner host's data volume (the root disk is nearly full), belongs to the
  runner's user with mode 700, and other projects' runners on the host run as
  other users.
- **Checked per job, not assumed.** A step before setup-go points `GOMODCACHE`
  and `GOCACHE` at the directory only when the runner's user can write it, so
  runners on other hosts (burst runners were added on separate machines after
  the first version set the variables for every job, and their jobs failed in
  setup-go) use Go's defaults in their own home directory.
- **GitHub-hosted runners are unchanged.** The step is skipped there, so Go
  uses its defaults and setup-go caches them as before.
- **Revisit** if a runner becomes ephemeral (then actions/cache with a small,
  module-only key is worth it).

## 2026-11-26: AGPL server, Apache-2.0 examples and SDK, commercial license, CLA

Replaces the 2026-11-20 entry (Apache-2.0 for everything). Afterfault is the
only author so far, so it can relicense; the plain-words guide is
[licensing.md](licensing.md).

- **AGPL-3.0-only for the server and everything that runs as the service**:
  control plane, gateway, session agent, images, runtimes, operator, chart,
  dashboard. The AGPL's network clause means a modified OpenBase offered to
  others comes with its source; companies that do not want that buy the
  commercial license. "Only", not "or later", so the terms cannot change under
  a future FSF version without Afterfault choosing it.
- **Apache-2.0 for code people copy or import into their own programs**:
  `examples/` and the Functions SDK (`images/functions/shim/`, previously MIT).
  OpenBase has no SDK of its own beyond that: clients use Browserbase's SDKs
  over HTTP and CDP, which the AGPL does not reach.
- **The `openbase` program is AGPL, not Apache-2.0.** The plan was "CLI under
  Apache-2.0", but `cmd/openbase` is one binary that serves (`openbase serve`,
  `mcp`, `migrate`) and runs the client commands, and even the client commands
  reach server packages (`internal/stack` imports `internal/auth`, `mcp`
  pulls in the whole API). A binary that links AGPL code is AGPL as a whole, so
  calling it Apache-2.0 would not be true. A client-only binary would mean a
  second download and install route; it is deferred until someone needs it. The
  owner was asked (decision inbox) and the default is to wait. When it happens:
  a new `cmd/` binary whose packages live in an Apache-2.0 directory, which
  the license check then keeps free of AGPL imports.
- **The boundary is enforced, not just written down.** `scripts/spdx` (run by
  `make license-check`, by `go test ./...` and in CI) requires an SPDX header
  matching the directory on every source file, rejects imports from Apache-2.0
  files into AGPL code (Go packages and relative TS/JS imports), and checks
  `package.json` and `pyproject.toml` license fields. `-fix` only adds missing
  headers; a wrong license is reported for a person to resolve. Directories
  rather than per-file choices keep the map readable in `LICENSE`.
- **A CLA from day one**, adapted from the Apache ICLA and CCLA with an explicit
  right to relicense, including commercially; contributors keep their
  copyright and grant a patent license. Signatures are collected by CLA
  Assistant Lite (`contributor-assistant/github-action`, pinned by commit) on
  pull requests and stored in the repository's `cla-signatures` branch: an
  orphan branch holding only `signatures/v1/cla.json`, protected by a ruleset
  against deletion and force-push. The workflow fails with a clear message if
  the branch is missing instead of recreating it, because a recreated branch
  would silently drop every signature, and one made from main would carry a
  stale copy of the workflows. The workflow runs on `pull_request_target` and
  never checks out pull request code, so a fork's code never runs with its
  write token. **No allowlist:** the action falls back to the git author name
  for commits whose email is linked to no account, so an allowlisted login
  could be claimed by anyone with `git -c user.name=...`. The owner signs once
  like everyone else, and signatures match on account id. Dependency bots are
  skipped by the pull request's opener, which GitHub verifies. A second step
  fails when an unsigned (unverified) commit is attributed to an account other
  than the opener, the case of someone using a signer's email address.
  A self-hosted git server or a separate signatures repository were the
  alternatives; one branch in this repository needs no extra token.
- **Third-party material keeps its own terms**: rrweb (MIT) and the copy of
  Browserbase's API reference are listed in `NOTICE`, have no OpenBase header
  and are skipped by the check as exact files.
- **Notices travel with what ships**: `scripts/notices` (our own, about 250
  lines, standard library only) writes `THIRD_PARTY_NOTICES` from `go list
  -deps` and the module cache, plus Vite's `build.license` output for the
  dashboard. It runs offline inside the image builds, which a separately
  installed `go-licenses` would not, and fails when a module has no license
  file. The browser images embed the agent's notices in the binary, because the
  Modal runtime rebuilds that image from its Dockerfile and only takes the
  agent binary from the build stage.
- **The license check fails closed**: an unknown file type is a problem until
  it is classified, and Python, aliased and dynamic imports are checked at the
  Apache-2.0 boundary.
- Revisit if a client-only CLI is split out, if a first-party SDK is published,
  or if the CLA or commercial terms change.

## 2026-11-26: Core infra sprints: no node daemon yet, diet by TLS interception in the agent (core)

- **No separate node-agent daemon for now.** The spec's node agent (warm
  pool, cgroup limits, reaper, pause, CoW attach) maps onto the existing
  runtime layer: drivers in `internal/runtime` gain optional interfaces
  (`Pauser`, `ProfileAttacher`) the way `Checkpointer` was added, the
  per-sandbox watchdog runs in `openbase-agent`, and the per-node sweep
  stays in the leader. A gRPC/mTLS daemon becomes necessary only for several
  plain-Docker hosts under one control plane or host-privileged work the
  Docker API cannot do; that is decided in Sprint 5. Kubernetes already gives
  multi-node through the kubelet and the operator.
- **CDP `Fetch` interception keeps Chromium's HTTP cache.** Measured on
  Chromium 156: request-stage, typed and response-stage `Fetch.enable` all
  served the second load's subresources from disk cache; only
  `Network.setCacheDisabled`, which Playwright's `page.route()` sends,
  re-downloads them (`bench/diet/fetch-cache.jsonl`). Existing interception
  (navigation policies, resource maps, `blockResources`) therefore stays.
- **The bandwidth diet lives in the agent's proxy and intercepts TLS only
  when a session asks for it.** A CONNECT proxy sees only host names, which
  cannot tell a font or a video from a script on the same host. A session with
  `browserSettings.diet` `agent` or `strict` gets interception by a CA
  that the agent creates in memory and Chromium trusts by SPKI pin
  (`--ignore-certificate-errors-spki-list`); no trust store changes, and the
  key never leaves the agent. The default `off` intercepts nothing, so
  certificate behaviour matches Browserbase. The gate's 45% is measured on
  bytes on the wire at the proxy's dial, per cold page load, diet off against
  agent. Revisit if Chromium stops honouring the SPKI flag or a site class
  breaks under interception that a domain-only diet would not.
- **Interception first showed Go's TLS and HTTP/2 fingerprint to origins.**
  The proxy is a Go client, so a dieted session no longer looked like
  Chromium on the wire. Measured in the first Sprint 1 bench: 5 of 46 public
  pages that loaded without a diet showed a bot challenge with it. Relaying
  challenged hosts untouched (below) left 2 to 4 of 46 pages broken per run.
- **2026-11-28: direct connections first, then the shipped Chromium's own
  handshake (owner's decision, replacing "no TLS mimicry").** With a diet on:
  - The page's own site (the registrable domain, or the same IP, of every
    top-level page the session opened) connects directly: its tunnels are
    relayed untouched, with Chromium's own TLS, and nothing on them is cut.
  - Third-party hosts on the ad and tracker list are refused at CONNECT,
    before anything is dialed.
  - TLS is terminated only for the other third-party hosts, because only
    there must the diet change content: refuse prefetches, fonts, media and
    tracks and cut large images (strict: all images) by type and size.
    Documents, scripts, `fetch`/XHR and POST responses still pass whole.
  - On those connections the proxy sends the origin the ClientHello the
    browser sent the proxy (through uTLS), and on HTTP/2 the browser's
    SETTINGS, connection window, header order and HEADERS priority.
    Bot-check, captcha and SSO hosts are still never intercepted, and a host
    that refuses the interceptor is still relayed untouched.

  Limits: the copy is taken from the Chromium in the sandbox at run time, so
  it can only ever match the Chromium the image ships (no profile of desktop
  Chrome, another browser or another OS exists in the code).
  `TestFingerprintMatchesChromium` compares the full ClientHello (JA4
  included) and HTTP/2 preface of that Chromium with the proxy's and fails on
  any identifying difference; `TestChromiumProfileMatchesImage` fails when
  the image pins another Chromium major, so an upgrade reruns the
  comparison. Web Bot Auth signing is unchanged: requests are still signed in
  the browser, and the proxy passes the signature headers as they were sent.
  OpenBase solves no challenges or CAPTCHAs and forges no cookies or tokens.
  HTTP/1.1 header order and HPACK indexing choices are Go's, not Chromium's.
- **2026-11-28: the ad list blocks tracker hostnames, third-party only.**
  Analytics vendors are listed by their tracker hosts, not their whole domain,
  and a request is blocked only when it is third-party, so a vendor's own app
  and login pages and SSO hosts keep working. Only navigational loads of
  images, media, tracks and fonts are cut; `fetch`, XHR and POST responses
  never are, since a page's code cannot recover from a cut one.
- **No warm-pool bypass for the diet.** The CA's pin is on Chromium's command
  line in every sandbox, and the diet is set with the rest of the egress
  rules at claim, so a pooled browser serves a diet session unchanged.
- Full gap map and sprint plan: [roadmap/core-sprints.md](roadmap/core-sprints.md).

## 2026-11-26: Modal as a session runtime, with an experimental checkpoint and fork (modal)

Browsers that scale past one host without running a cluster: `OPENBASE_RUNTIME=modal`
puts each session in a Modal Sandbox while the control plane stays put
([runtimes/modal.md](runtimes/modal.md)). Choices:

- **The agent is reached through a Modal tunnel restricted to the control
  plane's CIDRs**, not a public port. The per-session token still guards every
  request, so a leaked tunnel URL alone reaches nothing.
- **Isolation by tag, not by environment.** A Modal workspace and environment
  are often shared with other projects, so every sandbox carries
  `openbase=1` and an installation tag, and lists and sweeps select only by
  them inside one app. The control plane never lists or deletes broadly.
  Tags are not a security boundary: anyone with a token for the workspace can
  reach the sandboxes, so the workspace is the trust boundary, and a dedicated
  one is recommended.
- **Egress never widens.** Modal enforces an allowlist under the agent's proxy:
  public IPv4 only by default (metadata and private ranges blocked), a domain
  allowlist for `allowedDomains`. A setting Modal cannot enforce at least as
  strictly is refused with `400` instead of run weaker. The domain list gets
  no CIDR list beside it: measured, Modal allows the union of the two.
- **Warm pools and Functions are refused on Modal.** A pool would pay for idle
  sandboxes, and Functions need a shared volume Modal sandboxes do not have.
  Revisit pools if cold starts on Modal matter more than idle cost
  ([benchmarks](benchmarks.md#modal)).
- **Checkpoint/fork is experimental and ends the source.** Modal's memory
  snapshot terminates the sandbox it snapshots, so a checkpoint ends its
  session (`COMPLETED`, detail `checkpointed`) and forks are new sessions
  restored from the snapshot, with the restored agent re-identified as the new
  session before it is returned. Recorded, context-saving, function and
  egress-configured sessions are refused rather than half-copied. No
  filesystem image is kept: nothing could start a browser from it. Forks are
  refused once the image or allowlists change, since a restore keeps the old
  ones. The API lives under `/v1/x/` and is off unless
  `OPENBASE_MODAL_SNAPSHOTS=true`; revisit the semantics once Modal can
  snapshot a sandbox without ending it.

## 2026-11-25: Replica leases live in Postgres, not Kubernetes Lease objects (p2b)

Several control-plane replicas need to agree on who owns each live session and
who runs once-only work (sweeps, recording renders, warm pools). Kubernetes
offers `coordination.k8s.io` Lease objects and client-go leader election for
this, but OpenBase also runs on plain Docker (compose, one or more hosts) with
no API server. Postgres is already required on every install and already holds
the sessions, so the replica rows (`control_replicas`), the leader lease
(`leader_leases`) and the session owner column live there, and replicas
signal each other with `LISTEN/NOTIFY` on `openbase_sessions`. Ownership
changes and session writes then share one transaction boundary (an owner
check in the same `UPDATE`), which a separate Lease object could not give.
One mechanism serves both runtimes, and the Kubernetes control plane needs no
RBAC on Leases.

Costs: a heartbeat write per replica every `lease/5`, and hand-off depends on
Postgres being reachable (a replica that cannot reach it fences itself, which
it would have to do anyway since it cannot serve sessions). Revisit if
heartbeat writes become a measurable share of database load at high replica
counts, or if a runtime without Postgres appears.

## 2026-11-24: The session agent answers its own connect URL (stagehand-gate)

Stagehand 4.4 tells the extension it runs inside Chromium to open a second CDP
connection to the session's `connectUrl`. Inside a session container that URL
points at the container itself (loopback installs) or at a host the session
network may not reach, so `browserbase.launch` failed with "CDP websocket failed
to open". Stagehand gives the server no way to substitute another URL for the
browserbase provider.

The control plane now sends the connect URL and the SHA-256 of the session's
signing key in `SessionConfig.SelfConnect`. The agent listens on the connect
port on loopback, accepts only that signing key, and proxies to the local
Chromium. Chromium resolves a host-name connect host to loopback
(`--host-resolver-rules`); for `wss` the agent serves an ephemeral certificate
that Chromium trusts by SPKI pin (`--ignore-certificate-errors-spki-list`), so no
public certificate enters the container. These connections bypass the gateway,
so they are not counted as clients: a session without keepAlive still ends when
its real client leaves. The signing key itself never enters the container.

Limits: a non-loopback IP literal cannot be remapped inside Chromium, and a
connect port equal to the agent (9223) or debugging (9222) port cannot be bound.
The agent logs a warning and the session runs without the path. The earlier
workaround of pointing `OPENBASE_CONNECT_URL` at the session-bridge address is
no longer needed. Revisit if Stagehand adds a server-provided extension URL.

## 2026-11-20: Reconnect grace on a single node

After the last client leaves a non-keepAlive session, the control plane allows
five seconds for a reconnect. This absorbs a brief network interruption. A
restart drops all gateway connections, so recovered non-keepAlive sessions
receive the configured grace plus 60 seconds. The original expiration always
applies. Revisit the default when reconnect latency is measured in production.

## 2026-11-20: Scope reconciliation to one session bridge

Each installation owns one named Docker bridge. The control plane inspects
managed containers on that bridge, including those that have exited, before
accepting public requests. This permits independent installations and test
stacks on the same Docker daemon. Compose gives Postgres a shared Unix socket
and disables its TCP listener so browser containers cannot contact the database.
## 2026-11-20: Debian Chromium with its namespace sandbox

The session image pins Debian stable's security-patched Chromium and an APT
snapshot. The build supports the unpacked MV3 extensions used by Stagehand.
Docker drops every capability and uses a narrowly extended seccomp profile.
On Ubuntu 24.04 with Docker's enforcing AppArmor profile, Chromium reported
active PID and network namespaces and seccomp-BPF. Recheck those signals with
each Chromium, Docker or host security-policy update.
[Browser image and evidence](browser-image.md)

## 2026-11-20: Stagehand runs with the user's own model key

Stagehand 4 sends `act`, `extract` and `observe` model calls through
Browserbase's Model Gateway (`api.stagehand.browserbase.com/v1/llm/responses`),
authenticated with the Browserbase API key. That host is not part of the
Browserbase API and an OpenBase key means nothing to it. OpenBase therefore
documents Stagehand's bring-your-own-model configuration, and the Phase 0 gate
is the Stagehand quickstart with `baseUrl` pointed at OpenBase plus a model key.
Revisit if users ask for a single key; a gateway would be an optional
passthrough to a provider the operator configures.

## 2026-11-20: Stagehand 4 needs extensions in Phase 0

The plan put extensions in Phase 1. Stagehand 4 uploads its own Chrome extension
(`POST /v1/extensions`) on every `browserbase.launch()`, creates the session with
that `extensionId`, and deletes it on close. The Phase 0 gate cannot pass without
extension upload and loading, so they moved into Phase 0.

## 2026-11-20: Base URL configuration differs between Stagehand 3 and 4

Stagehand 3 builds its Browserbase client without a base URL, so the SDK reads
`BROWSERBASE_BASE_URL` from the environment. Stagehand 4 passes an explicit
`baseUrl` option (default `https://api.browserbase.com`) to the SDK, which
overrides the environment variable. The docs show both.

## 2026-11-20: The API target is the published spec plus the SDKs

Browserbase's reference now covers 76 operations, including Agents, Functions,
Fetch, Search, Secrets, Webhooks, Labels, Navigation policies and Certificates.
The plan's endpoint list was written from memory. Three operations that exist
only in the SDKs (`GET /v1/sessions/{id}/recording`, `GET
/v1/sessions/{id}/downloads`, `PUT /v1/contexts/{id}`) are still targets because
existing code calls them. Replay is now HLS (`/replays`) and MP4
(`/recording/downloads`) on Browserbase; OpenBase serves those and keeps rrweb
for the SDK's `recording` call. `spec/COVERAGE.md` is the authoritative list.

## 2026-11-20: Vendored spec keeps structure only

`scripts/sync-browserbase-spec.py` rebuilds `spec/browserbase/openapi.yaml` from
docs.browserbase.com with prose and code samples removed. We need the interface
(paths, parameters, schemas, status codes) to be compatible with it, not
Browserbase's documentation text. `--check` mode detects upstream drift.

## 2026-11-20: Go for the control plane and agent, TypeScript for the rest

The control plane and session agent are Go: one static binary for single-node
installs, a mature WebSocket and Docker ecosystem, and predictable memory for
long-lived proxied connections. The dashboard, docs site, conformance suite and
Stagehand tasks are TypeScript, with bun as the package manager; browser-use
tasks are Python, managed with uv. Test runners execute under Node (Vitest)
because Playwright's CDP client is only supported there.

## 2026-11-20: Error bodies follow Browserbase's schema

Errors return `{"statusCode", "error", "message"}`, the shape Browserbase's spec
declares for its 4xx and 5xx responses.

## 2026-11-20: Region field

Browserbase's `Session.region` is a closed enum of AWS regions and Stagehand
reads it. OpenBase reports the region an operator configures
(`OPENBASE_REGION`, default `us-west-2`) and accepts the `region` create
parameter, which on a single node only changes the reported value.

## 2026-11-20: OpenBase extras live under /v1/x/

Structured failure reasons, fleet status and other OpenBase-only data are served
under `/v1/x/` so Browserbase-shaped responses stay byte-compatible and future
Browserbase paths cannot collide with ours.

## 2026-11-20: License

Apache License 2.0 for the whole repository. Replaced on 2026-11-26 by the
AGPL-3.0 / Apache-2.0 split with a commercial license and a CLA (above).

## 2026-11-24: contexts, uploads and downloads stay in the control plane's blob store

- **Contexts** are a tar of the Chromium profile, without caches, locks or crash data. As a persisting session ends, the control plane asks the agent to close Chromium (so cookies and storage are flushed), streams the tar and seals it with AES-256-GCM in 64 KiB records under a key derived from `OPENBASE_SECRET_KEY`. A new blob replaces the old only after it is fully written, so a failed save keeps the previous version. Chromium never writes session cookies to disk; the agent copies them through CDP into the tar and replays them at the next launch, matching Browserbase.
- One live session at a time may persist to a context (admission returns 409 otherwise); any number may read it. Locks held by sessions that ended while the server was down are cleared at startup.
- **Downloads**: Chromium runs with the session work directory as its cwd and a default download directory beside it, so both the default and a relative CDP `downloadPath` of `downloads` land where the agent collects. The agent pushes finished files to the internal listener every second and once more as the session ends.
- **Uploads** stream from the public API through the control plane to the agent, which writes `/tmp/.uploads/<name>` atomically.
- **Certificates** must be CA certificates. A session that names them gets an NSS database under its home with each one trusted for TLS, so the browser image now carries `certutil` (libnss3-tools).

## 2026-11-24: every session browses through an egress proxy in its agent

- The agent serves an HTTP forward and CONNECT proxy on loopback and starts Chromium with `--proxy-server` and `--proxy-bypass-list=<-loopback>`, so pages, workers and extensions all go through it. The only bypass is the self-connect host, which the agent answers itself.
- Direct connections resolve names in the agent and dial only checked addresses, so DNS rebinding cannot reach loopback, RFC 1918, link-local (cloud metadata), CGNAT, NAT64 or documentation ranges. Operators open specific ranges with `OPENBASE_EGRESS_ALLOW`, or turn the proxy off with `OPENBASE_EGRESS_PROXY=off`.
- Session `proxies` become routes matched by `domainPattern`, a regular expression over the whole host name; the first match wins and no match goes direct. Client-supplied upstreams must be public addresses; the operator's `OPENBASE_PROXY_POOL` is trusted. Upstreams are reached by CONNECT (HTTP, HTTPS) or SOCKS5 for every scheme, so an HTTP proxy that refuses CONNECT to port 80 cannot carry plain-HTTP pages.
- Proxy settings can hold credentials, so the control plane stores them sealed (AES-256-GCM, key derived from `OPENBASE_SECRET_KEY`) and clears them when the session ends. Upstream bytes are counted for `proxyBytes`.
- Chromium never gets `--enable-automation`, so `navigator.webdriver` is false (a conformance case checks it); disabling the AutomationControlled blink feature as well changed the window's content height, so it is not used. Sessions are headful on Xvfb, so the user agent never says HeadlessChrome. Fingerprint randomization (`advancedStealth`, `os`) is not offered.

## 2026-11-25: MCP server for coding agents

- **SDK**: the official `github.com/modelcontextprotocol/go-sdk`, pinned at v1.8.0, is an approved dependency for `internal/mcp` only. It brings `google/jsonschema-go` (input schemas from Go structs), `golang.org/x/oauth2`, `golang.org/x/time`, `segmentio/encoding` and `yosida95/uritemplate` transitively. Writing the protocol by hand would mean tracking a spec that changes every few months.
- **Stateful sessions**: the server negotiates MCP 2025-11-25, 2025-06-18 and 2025-03-26 only. 2026-07-28 (SEP-2575) makes every request its own ephemeral session, but the tools keep per-connection state: the current browser session and the eval run its calls are recorded into. Clients that speak 2026-07-28 fall back to 2025-11-25. Revisit when per-connection state can move into an explicit handle.
- **Auth**: `/mcp` uses the REST API's key check, then the SDK's bearer middleware with the project id as the token's user, so an `Mcp-Session-Id` cannot be used with another project's key. The SDK's localhost Host-header check is off: every request needs an API key, which a DNS-rebinding page cannot send, and the check rejects deployments behind a local reverse proxy.
- **Long calls**: the public server keeps its 2 minute read timeout; `/mcp` clears the read deadline after authentication so `wait_for_human` can stream for up to an hour.
- **stdio** is a proxy, not a second server: `openbase mcp` lists the remote tools and forwards calls and progress, so stdio and HTTP clients always see the same tools and the browser work happens next to the sessions.
- **Browser control** uses one browser-level CDP connection per session straight to its agent (not through the gateway), so it neither counts as a client nor keeps a session alive. Element refs are Chromium backend node ids, which survive re-snapshots.
- **Artifacts** (screenshots, diffs, recordings, HAR) live in the blob store with metadata in `mcp_artifacts`. Links carry an HMAC token (`artifact:` prefix) so they can be pasted into PRs. Visual baselines store artifact ids per named set and shot.
- **Handoff links** carry a random 192-bit secret, stored as SHA-256, and expire. The live view accepts a handoff in place of the session's signing key and drops input methods when the handoff only allows watching.
- **evaluate** is off per project until an operator enables it (`PUT /v1/x/admin/projects/{id}/mcp`), because it runs arbitrary script with the page's cookies.

## 2026-11-25: MCP review fixes

- **evaluate-off governs the MCP surface only.** With it off, MCP refuses `evaluate`, refuses `javascript:` URLs in every tool that opens one, and leaves the CDP connect URL out of `session_create`. Direct CDP through the REST API stays available to API key holders: a key can already create sessions and drive them over CDP, so gating it would break Browserbase compatibility without stopping a key holder.
- **Handoff links end open live views.** A live view opened with a handoff token polls the handoff once a second and closes with code 4001 when Done is pressed, the handoff is gone, or it expires (a timer at `expiresAt`). Polling keeps it working across control-plane processes without a notification channel.
- **Run steps never keep typed secrets.** The browser reports whether the target field is a password or secret-looking field (type, autocomplete, name, id, label, placeholder); the value is then masked everywhere in the step, including the output and error text. Selector names are a fallback for steps the browser never reached (`record_flow`). Link tokens and URL signatures are scrubbed from every stored step.
- **Tunnel attach is per API key.** A tunnel remembers a digest-derived ID of the key that opened it; other keys of the project get 403 unless the tunnel was opened with `--share`. Pages in an attached session can reach the tunneled app, so sharing is opt-in.
- **Artifact links expire after 24 hours** (the HMAC covers the id and the expiry); the API key route stays for later reads. HAR files redact credential headers, URL parameters and secret-named body fields before they are stored.
- **Grader tokens stay stateless** and are refused 30 days after the run ends, using the run's `endedAt`, so no token table or revocation list is needed.
- **Abandoned runs** are swept to `aborted` with outcome `abandoned: no activity` rather than a new status, keeping migration 051's status set. MCP runs idle 2 hours (twice the MCP session idle timeout) and API runs idle 24 hours.
- **Inbox storage** is capped per inbox (200 messages) and per project (100 MiB), evicting oldest first in the insert's transaction; one SMTP connection may name 100 recipients and send 32 MiB. Oversized request bodies stay `400`, as everywhere else in the API.

## 2026-11-25: the terminal client is a live-view viewer

- `openbase term` connects through the live-view relay (`/live/{id}/ws`, `/live/{id}/pages`) with the session's signing key, not the CDP gateway. It gets the same method allowlist as the dashboard and never counts as a session client, so watching cannot keep a session alive or end it. Because of that, the client releases sessions it created when it quits, unless `--keep`.
- It needs no new dependency: the kitty, iTerm2 and sixel encoders, the half-block renderer, the input parser and the raw-mode code are in `internal/term`, using the standard library (`syscall` for raw mode) and the already approved coder/websocket. Windows uses console virtual-terminal mode, so PowerShell and Windows Terminal work without a PTY layer.
- Inside tmux, the terminal's replies to graphics queries do not come back and tmux claims sixel itself, so the client trusts only an inherited `KITTY_WINDOW_ID` for kitty (drawn with Unicode placeholders, which tmux moves like text) and otherwise uses half blocks.

## 2026-11-25: Kubernetes runtime, operator and chart (Phase 2a)

- **Dependencies.** `k8s.io/client-go`, `k8s.io/api` and `k8s.io/apimachinery` (v0.37) for the runtime driver, `sigs.k8s.io/controller-runtime` (v0.25) for the operator, and `controller-gen` (run with `go run`, not vendored) for the CRD and deepcopy code. They are the reference clients; writing REST calls and watches by hand would re-implement their retry, watch and fake-clientset logic. `k8s.io/apiextensions-apiserver` comes in indirectly.
- **One Pod per session**, created directly by the control plane, not through a Deployment or Job: the session lifecycle already owns retries and endings, and a controller in between would restart crashed browsers the user should see as `browser_crashed`. The runtime ID is `<pod name>/<uid>` so a recreated Pod with the same name is not mistaken for the old one.
- **API group** `openbase.afterfault.dev`, version `v1alpha1`, kind `OpenBase` (short name `ob`).
- **The operator ships in the server image** (`/usr/local/bin/openbase-operator`), so operator and control plane always come from the same build and there is one image to release. It does not run Postgres; the database is a Secret reference.
- **The control plane's Role is limited to the sessions namespace** (Pods, per-session Secrets and NetworkPolicies), plus read access to nodes and the `default/kubernetes` EndpointSlice so it can deny sessions every node and API server address. On 1.30+ a ValidatingAdmissionPolicy limits the Pods it can create to ordinary session Pods, so a compromised control plane cannot start privileged or host-mounting Pods.
- **The operator only uses sessions namespaces it created or that an admin labelled for that OpenBase** (`openbase.afterfault.dev/sessions-for=<name>.<namespace>`; label values cannot hold `/`), never `default`, `kube-*` or its own, and requires Pod Security `restricted`. It holds no Pod-create permission itself; it grants the control plane fixed ClusterRoles through the `bind` verb. Images default to the operator's release tag, never `:latest`. The node-setup DaemonSet that installs the seccomp profile and pre-pulls the browser image belongs to the chart or operator, not the control plane.
- **gVisor is optional, not the default**, because Chromium takes 11-21 s to start under it on the reference cluster against 1.5-3.5 s under runc. Warm pools (Phase 2b) are expected to make it the default.

## 2026-11-25: Phase 4 (Fetch, Search, Functions, webhooks, secrets)

- **Fetch** defaults to a real browser (a short-lived, unrecorded session) and offers `engine: "http"` as a fast path; `timeout`, `screenshot` and `contextId` are extensions. The response body keeps Browserbase's exact shape (the conformance fixture rejects extra fields), so the final URL and engine are response headers (`X-OpenBase-Final-Url`, `X-OpenBase-Engine`). `format: "json"` and `"schema"` need a model and answer 501. Both engines use one address policy (`internal/netguard`, the rules the session egress proxy applies): names are resolved by OpenBase, every redirect hop is rechecked, and only `OPENBASE_EGRESS_ALLOW` opens non-public ranges.
- **Search** uses SearXNG, which needs no keys, behind a one-method backend interface. Browserbase fields with no SearXNG equivalent (`category`, `userLocation`, `moderation`, `objective`, `provider`, `mode`) answer 400 rather than being ignored. Domain and date filters are applied to results after the backend answers. The compose `search` profile pins SearXNG by digest and leaves out DuckDuckGo (CAPTCHAs datacenter addresses) and Brave (host-less redirect links).
- **Functions** keep Browserbase's API and `defineFn` SDK shape. A local shim of `@browserbasehq/sdk-functions` is preinstalled in the runtime image with `playwright-core`, `puppeteer-core` and `zod`; Bun bundles the project at build time. Builds and invocations are one-shot containers with **no network**: the only channel is a Unix socket in a per-session volume, which the session agent serves, carrying CDP and HTTP(S) to the session's egress proxy. So a function can reach exactly what its session can, and never the control plane. Other npm packages are not installed (builds have no network). Extra build cause codes `BUILD_FAILED`, `TIMED_OUT` and `INTERNAL_ERROR` cover failures Browserbase does not name. `POST /v1/functions/builds` (the CLI's upload) and `GET /v1/x/functions/invocations` are additions. Functions run only on the Docker runtime; the Kubernetes runtime has no job containers yet, so there the endpoints answer 501.
- **Webhooks** sign with Standard Webhooks headers like Browserbase. Besides the `functions.*` events, OpenBase emits `session.created`, `session.started`, `session.ended` (with `reason`) and `recording.ready`; `run.completed` fires once when an agent run reaches any final status (its `status` says which), from the store, so API, MCP and the idle sweep all emit it. Deliveries are queued in Postgres (survive restarts), retried with doubling backoff, disabled after repeated failure, and logged; the log, redelivery and each endpoint's `enabled` flag and failure count are under `/v1/x/`, because the Browserbase webhook object has no such fields. Endpoints must be https unless `OPENBASE_WEBHOOK_ALLOW_HTTP=true`, and each delivery dials only addresses the egress policy allows.
- **Secrets** are sealed by clients with HPKE (X25519, HKDF-SHA256, AES-256-GCM) to a per-server keypair whose private half is stored sealed under `OPENBASE_SECRET_KEY`; OpenBase opens them once and re-encrypts at rest. Values are never returned and are redacted from function logs.

## 2026-11-25: Phase 4 review fixes

- **Functions are opt-in on runc.** They run customer code; under runc a container shares the host kernel. `OPENBASE_FUNCTIONS_ENABLED` unset means on only under runsc or kata. Job containers get the sessions' seccomp profile and no Docker log driver (output is streamed by attach, so nothing is kept in Docker's log files).
- **Leases instead of "fail everything at startup".** Builds and invocations carry an owner (replica id) and a lease renewed every third of `OPENBASE_FUNCTION_LEASE`; job containers carry the owner as a label. Any server fails, and removes the containers of, only work whose lease lapsed. This lets several control planes share a database, and a restart no longer fails another replica's live work.
- **Run slots before sessions.** Work takes a global and a per-project slot before its session is created; waiting is bounded per project and in time, so a burst of invocations cannot hold every browser. The invocation's session is released on every path.
- **Result framing.** The runner sends results as base64 chunks of UTF-8 bytes, so a chunk can never split a character; the line reader keeps lines whole up to 1 MiB.
- **Redaction** covers the encodings code typically applies to a secret (JSON, base64, URL), each line of multi-line values and each string of JSON values, and matches across line breaks. It remains a safety net: the docs say not to log secrets.
- **Webhooks** stay at-least-once and unordered (documented, dedupe by `webhook-id`). Claims carry a token so a stale sender cannot record an outcome; only a delivery's final failure counts toward disabling; shutdown cancellations release the claim; disabled endpoints' deliveries are paused and resumed gradually. A continuous worker pool with per-endpoint and per-project in-flight limits replaces batch polling. Endpoints per project are capped.
- **Retention.** Expired invocations, unused builds, their logs (now foreign-keyed and cascaded), unreferenced blobs and old delivery records are swept hourly.
- **Fetch redirects** are checked against the address policy at every hop even when a pool proxy carries the request; the pool proxy must still enforce its own deny list. 6to4 (`2002::/16`), Teredo (`2001::/32`) and IPv4-compatible (`::/96`) IPv6 ranges are denied because they embed IPv4 addresses.

## 2026-11-25: OpenTelemetry (Phase 2b)

- **Dependencies.** `go.opentelemetry.io/otel` with its `sdk`, `sdk/metric` and `sdk/log` (v1.47), the OTLP/HTTP exporters `otlptracehttp`, `otlpmetrichttp` (v1.47) and `otlploghttp` (v0.23), `contrib/bridges/otelslog` (v0.21) and `contrib/instrumentation/net/http/otelhttp` (v0.72). They are the reference implementation; OTLP encoding, batching, sampling and the HTTP semantic conventions by hand would be a second, untested SDK. Only `internal/telemetry` imports them.
- **OTLP over HTTP only.** It works through ordinary proxies and load balancers and needs no gRPC client code. `google.golang.org/grpc` is still linked, because the OTLP protobuf packages import its generated service stubs; no gRPC connection is ever made.
- **Off unless `OPENBASE_OTEL_ENDPOINT` is set**, and then configured only from `OPENBASE_OTEL_*`: every SDK option that would otherwise fall back to an `OTEL_*` variable is passed explicitly, keeping AGENTS.md's rule that only `internal/config` reads the environment. `OTEL_GO_X_*` feature flags (read inside the SDK) and the standard proxy variables are the documented exceptions.
- **One trace per session create.** The create span's context is handed to the lifecycle worker through an in-memory registry keyed by session ID in `internal/telemetry`, so the session and lifecycle code gains single-line calls rather than new fields. `gateway.connect` is a separate trace per client connection (it often carries the client's own `traceparent`) linked to the create span.
- **Metrics stay low-cardinality:** no session, project or API-key IDs as attributes, a fixed HTTP server name instead of the client's Host header, and route patterns rather than paths.
- **The session agent is not instrumented**: session networks deny every private address, a collector included, and opening one would widen the sandbox.

## 2026-11-25: Chromium stays on Debian, with a freshness alarm

The image keeps Debian trixie-security's Chromium (now `156.0.8078.108-1~deb13u1`,
snapshot `20261124T120000Z`) rather than switching source. It is open source,
supports unpacked extensions (Stagehand), is signed and archived on
snapshot.debian.org for reproducible builds, and is built for amd64 and arm64.
Debian trails Chrome stable: on 2026-11-25 stable was 158 and Debian's newest
build anywhere (sid included) was 156. The alternatives were Google's Chrome for
Testing (current, but Google-branded, amd64 only on Linux, with redistribution
terms to review) and building Chromium ourselves (current, but a large ongoing
cost). `scripts/chromium-freshness.sh` compares the pin with Chrome stable
(Version History API) and fails when it is more than one major behind; a daily
workflow opens or updates an issue, and the pull-request job is informational.
While Debian lags, that check stays red: bump as soon as Debian ships a newer
build. Switching source is an owner decision (decision inbox D-n1b7q).

## 2026-11-25: live viewer WebSocket checks Origin

`/live/{id}/ws` accepted any Origin because embedding was considered the
intended use. The viewer page is served from the public URL, so an `<iframe>`
of it connects from that origin anyway; only custom viewers on other origins
need the cross-origin socket. The socket now accepts the public URL's origin,
the origins in `OPENBASE_LIVE_ALLOWED_ORIGINS` and requests without an Origin
(non-browser clients), and answers `403` otherwise. It compares against the
configured public URL, not the Host header, so DNS rebinding cannot pass it.
## 2026-11-25: navigation policies (Phase 2b)

- **D-mx49r: the API lives under `/v1/x`, one policy per project.** `/v1/x/navigation-policy` holds the project's single policy, and `browserSettings.navigationPolicy` narrows it per session. Browserbase's category-based `/v1/navigation-policies` stays planned: its categories need a classification feed we do not have, and borrowing its path for a different shape would mislead SDK users.
- **D-mx4sa: the image blocks `file://` and `chrome://`, not `javascript:`.** Playwright, Puppeteer and bookmarklet-style automation use `javascript:` URLs, and anything they cause still passes the network layers. In Chromium 156 (Debian) a managed-policy `URLBlocklist` entry for any `chrome:` URL (`chrome://*`, or a single host such as `chrome://version`) makes Chromium drop its CDP connection when that page is opened, which ends the session; `chrome://` alone blocks nothing. So the image blocks only `file://*`, and the gateway's CDP filter refuses `Page.navigate` and `Target.createTarget` to `chrome:` and `chrome-untrusted:` pages in every session (web content cannot navigate there itself). Sessions without URL rules only parse messages that mention "chrome" or contain a JSON escape, so their cost stays near zero.
- **The policy directory is created as root with mode 0755** in the image. A directory that `COPY` created was unreadable to the browser user, and Chromium then silently ignored the policy.
- **Layers narrow, never widen.** The effective policy is a list of layers (project, then session), and a request must pass every layer. Narrowing is a property of the evaluation, so it cannot be broken by a merge bug. Private networks stay with the operator (`OPENBASE_EGRESS_ALLOW`).
- **Enforcement is split across layers** because none sees everything. The proxy sees every connection but not paths inside TLS. CDP interception sees full URLs but only browser requests. The CDP filter keeps clients from turning interception off. The proxy resolves once and dials the checked address, which stops DNS rebinding.
- **The CDP filter parses keys exactly and rejects duplicates.** Go's `encoding/json` matches keys case-insensitively and keeps the last duplicate, while Chromium's parser is case-sensitive. A plain struct decode would let `{"Method":...,"method":...}` mean different commands to the filter and the browser.
- **Lost interception ends the session** (`browser_crashed`) rather than letting it run unenforced. Targets the agent cannot enable interception on are closed.
- **Violations are bounded:** repeats are collapsed in the agent, 1,000 are stored per session in migration 066 tables, and the rest are counted. Gateway refusals are answered to the client and not stored.

## 2026-11-25: install, `openbase up`, `openbase login`, examples

- **One binary, Compose underneath.** `openbase up` embeds `deploy/compose/docker-compose.yml` (without its build block) rather than talking to the Docker API itself, so the local stack is exactly the documented compose deployment and `docker compose` commands work on it. It writes the file, an `.env` and `stack.json` under `~/.openbase/stacks/NAME/` (0600), installs a generated key with `OPENBASE_BOOTSTRAP_API_KEY`, and checks the key against `/v1/projects` before printing it. A second `up` reuses the saved settings and key. `down` removes the stack's session containers by their network label before `compose down`, because sessions are not compose services.
- **Saved credentials are tied to their URL.** `~/.openbase/credentials.json` (0600, written atomically) holds the URL and key. Environment variables win, and the saved key is sent only when the URL is unset or equals the saved one, so `OPENBASE_URL=https://other` never leaks the local key.
- **`login` uses public endpoints only.** It creates a session with `browserSettings.context {id, persist: true}`, `keepAlive` and no recording, and gets a human link from `POST /v1/x/sessions/{id}/handoffs` (the MCP handoff, exposed over REST). After Done it releases the session and waits until the context's `updatedAt` moves and it is no longer in use, so the printed snippet never points at a context that has not been saved yet. A context it created is deleted if the login fails or is interrupted.
- **A login saves only what the person confirmed.** `openbase login` creates its session with `browserSettings.context: {id, persist: true, confirmSave: true}` and, after Done, calls `POST /v1/x/sessions/{id}/context/confirm` before releasing it. A session that asked for confirmation saves its context only once confirmed, so Ctrl+C, an expired link, a killed CLI, a failed import or a lost connection end it without touching a context saved before. `confirmSave` needs `persist: true` (400). Migration 080 adds the two session columns and a partial unique index on contexts `(project_id, name)` for live named contexts; existing duplicates are renamed `name (id)` first, and a duplicate create returns 409, which `login` resolves by reusing the existing context.
- **Cookie import is experimental, scoped and quiet.** Only cookies whose host is the given registrable-or-lower domain or its subdomains are read (public suffixes and IP addresses are refused), expired ones are skipped, and values live in a type whose every formatter prints `[redacted]`. The profile database is copied before reading so a running Chrome does not block it. Decryption: macOS Keychain (`security`), Linux libsecret (`secret-tool`, then Chrome's fixed fallback key), Windows DPAPI on `Local State`; Chrome's app-bound v20 encryption is not readable by other programs and is refused. Partitioned (CHIPS) cookies are skipped, since written back unpartitioned they would be sent on every site, and `--domain` is converted to its IDNA ASCII form, the form Chrome stores. The import refuses a plain-HTTP OpenBase URL unless the server is on loopback. Because cookies pass through the session's CDP connection, the gateway's session log, for every client and not just this one:
  - replaces the parameters and results (or error) of the cookie methods `Network.setCookie(s)`, `Storage.setCookies`, `Network.getCookies`, `Network.getAllCookies` and `Storage.getCookies`;
  - replaces the values of `Cookie` and `Set-Cookie` headers (and `binaryResponseHeaders`) in `Network.setExtraHTTPHeaders`, `Fetch.continueRequest`, `Fetch.fulfillRequest` and `Fetch.continueResponse`;
  - replaces the parameters of `Target.sendMessageToTarget`, whose wrapped command could be any of these;
  - remembers every cookie value (6 bytes or longer) those cookie methods wrote or returned on any connection of the session, and replaces the parameters or result of any later command or reply that contains one, such as `document.cookie` read through `Runtime.evaluate`.
  What it does not catch: a value the page set by itself and a script reads before any client used a cookie method, and values shorter than 6 bytes. The live view never carries script results (below).
- **`modernc.org/sqlite`** (pure Go) reads Chrome's cookie database, keeping the CLI `CGO_ENABLED=0` and cross-compilable for all six release targets.
- **Releases ship the CLI** for darwin, linux and windows on amd64 and arm64, with one `SHA256SUMS` over every release asset, `install.sh` itself as an asset (the docs link that copy, so the script and binaries come from one release), a rendered Homebrew formula, and a build provenance attestation (`actions/attest-build-provenance`) over every asset once the repository is public (GitHub does not attest private repositories on this plan). The release job is the only one with write, `id-token` and attestation permissions; the tag reaches scripts through the environment, never `${{ }}` inside `run`. `scripts/install.sh` accepts only a v-prefixed semver `OPENBASE_VERSION` and an `https://` download base (plain HTTP only on localhost, for tests), forces HTTPS and TLS 1.2 in curl and GNU wget, refuses an archive whose SHA-256 does not match, never calls sudo, and installs to `/usr/local/bin` as root or `~/.local/bin` otherwise. `openbase up` records the CLI version in `stack.json`; a newer CLI moves the stack to its own compose file and images (keeping images the user chose), and an older CLI refuses with the upgrade command, so compose files of two releases are never mixed silently. Every stack's session network carries its name (`openbase-sessions-<name>`, `openbase-sessions-openbase` for the default stack), so `openbase down` never removes sessions of a compose stack started by hand on the default `openbase-sessions` network. Publishing a Homebrew tap is left to the owner (`packaging/homebrew/README.md`). Release images are still amd64 only.
- **Examples use scripted models.** Each framework example is the usual Browserbase integration with only the base URL changed; the model is a stand-in that calls the browser tool and answers, so CI runs every example against `openbase up` without an LLM key. Python examples are separate uv projects because the frameworks pin conflicting dependencies. The Playwright example runs on Node, because Playwright's `connectOverCDP` does not connect under Bun 1.3.

## 2026-11-25: Speed

- **Readiness is pushed, not polled.** The control plane asks the agent's health endpoint with `?wait=1`; the agent holds the request until Chromium answers (up to 1 s); after a wait held that long the control plane asks again at once, and after a quick refusal (agent not listening yet) it waits 150 ms. This replaces a fixed 150 ms poll. Inside the agent, the display starts before the profile, extensions and certificates are prepared, and the agent's own probes back off from 5 ms to 75 ms instead of a fixed 75 ms tick. Release cancels a pending health wait.
- **The relay sends a whole message as one frame.** A CDP message up to 32 KiB is read into a buffer and written with one `Write` (one frame, one flush); larger messages still stream. The decoded-value checks of the CDP filter are unchanged.
- **Resource blocking is opt-in and namespaced.** `browserSettings.blockResources` is an OpenBase extension next to `softwareWebGL`, stored per session (migration 075), default empty so sessions match Browserbase. It is enforced inside Chromium by a generated MV3 `declarativeNetRequest` extension rather than at the egress proxy, because the proxy sees only CONNECT tunnels for HTTPS and cannot tell an image from a script. Extensions do not run in contexts made with `Target.createBrowserContext`, so there the agent fails the same types through the CDP `Fetch` domain, pausing only those requests. The headless-shell image loads no extensions, so it refuses `blockResources` at start rather than ignore it.
- **`file:` is refused in the CDP filter, not only by the image policy.** The headless-shell binary reads no managed policy, so the filter refuses `file:` URLs (decoded and normalised like `chrome:`, also behind `view-source:` and `filesystem:`) for every image, and the agent will not start that flavor if the filter's guard is missing.
- **The headless-shell image stays experimental.** It is built from its own Dockerfile and selected by an image environment variable, so the default image and the API do not change. It is not the default because it is not strictly better: see [benchmarks](benchmarks.md#speed).
- **Warm pools needed no change for the 100 ms target.** A warm claim measured 69-80 ms p95 to the first CDP reply on main (0c68d3a) and on this branch (raw rows in bench/speed/runs). Sessions with `blockResources` bypass the pool (`cold:block_resources`), because the blocker is an extension loaded at launch.
- **The compact snapshot is opt-in.** `snapshot` with `compact: true` keeps the same refs; the full snapshot is unchanged. Page text is quoted, one line per block, so it cannot pass for an element line, and only maxChars cuts it, with a marker naming the ref that shows the rest. Token counts are measured locally with the o200k_base encoding (`gpt-tokenizer`), no model API.
- **Window size at parse time is an upstream race, not readiness.** Inline scripts on a page that commits to a fresh renderer can read `outerWidth`/`outerHeight` 0, because Chromium sends window screen rects to a new renderer in a separate IPC after the widget is created. It reproduces with plain Chromium and no OpenBase in front, and at readiness the window always has its size. The stealth case now notes a parse-time zero and fails only when the window still has no size after load.
- **No spare blank target in pooled browsers.** Measured with `bench perf --only newtab` (3 runs, about 90 warm claims per arm; [benchmarks](benchmarks.md#a-blank-tab-made-ahead-in-pooled-browsers)). A target that already exists saves about 32 ms at p50 against `Target.createTarget` after the claim. But Chromium's initial `about:blank` page is already such a target, and a pre-made second one measured the same as it (0.0 ms, CI ±23 ms). Clients that open a new tab create their own target, so a spare would go unused.

## 2026-11-26: project deletion

- **Admin only, refused while busy unless forced.** Deleting a project ends customers' work, so it lives on the admin API, and a live session makes it `409` unless `force=true`. Forced, it revokes the keys and closes admission before releasing the sessions, so no new session can start while the old ones end.
- **A recorded, resumable deletion instead of one transaction.** Blob storage cannot join a Postgres transaction, and releasing sessions waits for other replicas. So a `project_deletions` row (no foreign key; it outlives the project and is the audit record) holds the state: started, rows purged with the blob IDs they referenced, finished. Repeating the call resumes the step that was interrupted, and a missing blob counts as removed.
- **The default project cannot be deleted.** It holds `OPENBASE_BOOTSTRAP_API_KEY`, which is reinstalled on every start; deleting it would come back half-made.
- **Modal snapshots and function bundles are left.** Modal's Go SDK has no call to delete a memory snapshot; bundles are content-addressed and shared across projects, and their sweep already removes unreferenced ones.

## 2026-11-26: a killed replica's sessions

- **No new mechanism was needed; a real kill test was.** Adoption already re-attaches to running sandboxes, and any replica's gateway already serves any session. The new integration test kills a replica process with SIGKILL while it owns two sessions and their only clients: both clients reconnect through the survivor (one before adoption, one after), page state is intact, both sessions stay `RUNNING` past the reattach window and end `COMPLETED` when their clients leave.
- **Agents' callback URL must be shared.** Agents keep the internal URL of the replica that started them. Kubernetes installs already use the internal Service; the configuration docs now say multi-replica installs need such an address, rather than adding a re-pointing protocol to the agent.

## 2026-11-26: `OPENBASE_SANDBOX_DEBUG`

- **The kernel's own seccomp log, read by a sidecar container.** `SECCOMP_FILTER_FLAG_LOG` makes the kernel write an audit record for every refused call, with no change to what the filter allows. The control plane may itself run in a container without `/dev/kmsg`, so the Docker runtime starts a reader from the browser image (`openbase-agent seccomp-log`) with only `CAP_SYSLOG`, no network and the host PID namespace, and maps each record's PID to a container through `/proc/<pid>/cgroup`. Only the installation's own sandboxes are reported; other containers' records are dropped.
- **runc only, said plainly.** gVisor and kata answer system calls in their own kernels, and Kubernetes or Modal nodes' logs are out of reach, so those runtimes log a warning at start instead of pretending. The docs show runsc's own debug flags.
- **`SCMP_ACT_LOG` records are reported too** (`OpenBase.sandboxAudited`), so a candidate profile can be tried in log-only form before it refuses anything: the tightening procedure in [sandbox-debugging.md](sandbox-debugging.md).
- **Session logs, not a new endpoint.** Denials are entries in the session's existing CDP log under an `OpenBase.` method, with no response half, so they are never counted as steps.

## 2026-11-26: a unique Docker network per conformance run

- CI's conformance job names its compose project and session network after the run ID and attempt (`OPENBASE_CI_TAG=ci-<run>-<attempt>`), so two runs on one self-hosted runner, or a rerun after a cancelled job, never share or fight over a network. The script refuses to start if that network already exists, removes the sessions on it before `compose down`, and an `if: always()` step runs `conformance-local.sh --cleanup` with the same tag, so a cancelled or failed run leaves no containers, networks or images behind.

## Observability (Phase 1)

- The session agent records through its own CDP connection, so recording keeps working whatever clients do and never shows up as a gateway client. Each page is attached with flattened sessions.
- rrweb runs in an isolated world (`openbase-recorder`) with a binding visible only there: page scripts cannot read, stop or forge the recording. It records the top frame only; cross-origin iframes appear as placeholders. `Page.enable` is required, or scripts registered for new documents stop after the first navigation.
- The page sends the full snapshot at once and the rest in batches of up to 100 events or 1 second. The agent's end-of-session flush pulls each page's pending batch first, so short sessions still have a snapshot.
- Uploads are NDJSON chunks stored as blobs, with an index table and a per-session byte cap. Queues are bounded and drop with a counter rather than slow the browser.
- The live view relays to the agent's page socket from the control plane, with a method allowlist, instead of reusing the gateway. Viewers must not keep sessions alive or see cookies, storage or script results.
- Replays come from the agent's own screencast (5 fps cap, JPEG) rather than re-rendering rrweb, so they show exactly what Chromium painted, including canvas and video. Frames are encoded once, after the session, by a single worker that claims sessions with `FOR UPDATE SKIP LOCKED`; the frames are deleted once segments exist. MP4 downloads are a `-c copy` remux of those segments, so a request costs seconds, not a re-encode.
- Segment and MP4 URLs carry an HMAC token per session (`replay:` prefix) because HLS players cannot attach the API key header.

## Observability extras and deterministic runs

- **Resource maps answer in the browser, not at the proxy.** `Fetch.requestPaused` plus `fulfillRequest` keeps the page's URLs, origins and cookies exactly as recorded, works for HTTPS without a CA the page would have to trust, and never opens a connection, so a map can take traffic off the network but never add a path the egress policy would not allow. The navigation policy's check runs first on the same paused request.
- **Strict misses fail as `InternetDisconnected`.** A clear network error that pages and agents already handle, rather than an empty 404 that would look like a real answer. Each miss is listed in the session's map report.
- **Record mode stores bodies through CDP at the response stage**, decoded, and drops transfer headers (`Content-Encoding`, `Content-Length`, `Transfer-Encoding`) so a stored body is served as is. Bodies are read with `Fetch.takeResponseBodyAsStream` in 1 MiB chunks, so no single CDP message nears the agent's 64 MiB read limit, with a 16 MiB cap and a 60 s deadline per body. Budget for a refused body is returned. Responses that stream (`text/event-stream`, media, `multipart/x-mixed-replace`, attachments) and `304`/`206` answers are continued untouched and counted as skipped, because holding them at the response stage would stall the page until the stream ends. A body without a length that runs over the cap or the deadline has already been taken from Chromium and cannot be handed back whole, so that request fails; a truncated body stored or served would make a run quietly differ.
- **Repeated requests are served in stored order, then the last one repeats.** Pages that poll see the same sequence as when recorded. POST bodies match by a digest when an entry names one: SHA-256 for hand-written manifests, an HMAC keyed per project from `OPENBASE_SECRET_KEY` (HKDF) for maps built from sessions and HARs, so a stored map cannot be used to test password guesses offline.
- **Maps are archives in blob storage, loaded whole by the agent.** One download before the first client, then lookups in memory, so a run cannot see a map change halfway. Deleting a map breaks sessions that have not started yet; ones already running keep their copy.
- **Wire timing reuses the existing recorder** (`Network.responseReceived` timing, `dataReceived` for stalls) and adds a timer on the agent's CDP relay. "Gateway overhead" is the gateway journal's time minus the agent's time for the same command, so it needs `logSession` (on by default). Steps for "explain slow" are journaled CDP commands, the only step boundary OpenBase sees for every client.
- **Off means no timing work.** Without `wireTiming` or `statsTimeline` no stream, timer or sampler is created; the relay's tap is a nil check. `wireTiming` alone starts the sampler, because explain-slow's main-thread time comes from it. Crash reports need `Inspector.enable`, target auto-attach and the method-name ring whatever the flags.
- **Strict mode takes the network away, not only requests.** Interception covers HTTP requests but not preconnects, `dns-prefetch`, WebSockets or a page created with `Target.createTarget({url})` before any client could enable `Fetch`. So the agent enables `Fetch` on the browser session before the first client, and in strict mode the egress proxy refuses every connection and reports it as `socket` in the map report.
- **Map answers obey the same floor as the proxy.** The navigation policy's domain rules bind answers, and so do the egress proxy's domain allowlist and private ranges for IP literals and `localhost`. Host names are not resolved for this: an answer opens no connection, and a lookup would itself leak a strict session's traffic.
- **Recorded maps hold no credentials by default** (`Set-Cookie`, `Authorization`, `Cookie` and token headers are dropped), follow `OPENBASE_RETENTION_DAYS` when recorded from a session, and count against per-project quotas. Keeping cookies is an explicit `keepCredentials` flag, for test accounts.
- **Crash reports carry method names only.** The ring keeps the last 50 `Domain.method` names a client sent, validated again by the control plane; no parameters, URLs or page content are ever stored. Reports are filed by the agent (renderer and browser crashes) or, when the sandbox is gone, by the control plane from the runtime's exit (signal from exit codes 129-159, OOM from the runtime). Sessions that end through the reconcile path (a replica adopting a lost session) get no sandbox report.
- **The stats timeline samples the sandbox cgroup**, not Chromium's process list, so its memory is what the memory limit and OOM killer see.

## 2026-11-26: Web Bot Auth

- **Declare, never disguise.** OpenBase gets agents let in by signing their requests (Web Bot Auth: RFC 9421 HTTP Message Signatures, `Signature-Agent`, a key directory), not by spoofing fingerprints, solving CAPTCHAs or evading bot checks. Signing is off unless a session asks for it.
- **The private key lives in the sandbox while a signing session runs.** The agent downloads the current seed over the authenticated internal listener, holds it in memory only, and refetches every 15 s. The alternative, a control-plane signing oracle called per request, adds a network round trip to every signed request: about a millisecond on one node, tens of milliseconds for remote runtimes (Modal, multi-region Kubernetes). It also makes the control plane a hard dependency of page loads. The cost: code that escaped both Chromium's sandbox and the container could read a key while its session runs. Keys are per project, revocable in seconds, and never leave the process otherwise. The API shows only public JWKs, and the agent never logs the seed (the integration test checks API responses and session logs for it).
- **Seeds are sealed per project** with `blob.SealBytes`, under a key derived from `OPENBASE_SECRET_KEY` and the project ID, so one project's ciphertext is useless under another's key. Changing the secret makes the keys unusable: the directory then fails with a server error, and sessions cannot fetch a key, rather than serving keys nobody can prove or signing silently with something else.
- **Rotation is publish-then-sign, revocation is immediate.** A rotated-in key is published at once but signs only after `activateAfterSeconds` (default 3600, the directory's `max-age`), so verifiers' cached directories contain it first. A key created beside published ones follows the same default; only a project's first key (no published key to take over from) signs at once. The choice is made inside the key transaction, so two concurrent first creates cannot both skip the wait. Older keys stay published for an overlap (default 24 h) and are then dropped. Revocation removes a key from the directory and from signing at once. Verifiers may still trust it until their cached copy expires, at most an hour. An empty directory (`{"keys":[]}`) is served rather than a 404, so verifiers replace their cached copy.
- **Sign the directory once per change.** The control plane keeps each project's signed directory response in memory, keyed by what it signs: the Signature-Agent authority and each published key's id and validity. A fetch with the same inputs, within an hour of signing, gets the same bytes and headers, so a burst of verifier fetches does not unseal and sign every key each time. Any key or settings change alters the inputs, so the next fetch on every replica re-signs; no cross-replica invalidation is needed.
- **Directory cache and signature lifetimes differ on purpose.** `Cache-Control: max-age=3600` bounds how long a revoked key can still verify. The directory's own signatures last 24 h, so a copy a cache holds past one refresh still verifies. Request signatures last 60 s: the drafts recommend short lifetimes because nonces are not tracked across verifiers.
- **Sign at the CDP Fetch interception point, last in line.** Order: navigation policy, then resource map, then signing, then continue. A refused or map-answered request is never signed. `Fetch.continueRequest` replaces all headers, so the original headers are passed with the three added. Chromium adds cookies after interception, and the test checks they survive. Header overrides do not follow redirects, so each hop is paused and signed for its own authority, or not at all when out of scope.
- **Sign only https.** A request signature covers `@authority` and `signature-agent`, not the scheme. One sent over plain http could be read on the path and replayed over https to the same host within its 60 s lifetime, so http (and ws) requests are never signed. `OPENBASE_BOTAUTH_INSECURE_HTTP` exists for test sites without TLS and allows only IP-literal hosts, which have no public certificates to replay against.
- **Scope wildcards stop below a public suffix.** `*.example.com` is fine; `*.com`, `*.github.io` or `*.co.uk` would sign for unrelated sites, so they are refused, using the Public Suffix List (ICANN and private sections, from `golang.org/x/net/publicsuffix`). `"all"` is the only broad opt-in.
- **Sessions sign only for a published directory.** A session is refused without project settings, because then no directory exists for verifiers. A session's own `signatureAgent` must be on the settings' host, because the directory's signatures bind that authority.
- **Never rewrite a request to sign it.** `Fetch.continueRequest` replaces every header, and CDP reports a header value that is not UTF-8 as "". A request with an empty or non-ASCII header value is passed on unsigned and untouched, and one whose signed continue Chromium refuses is continued unsigned.
- **Intercept only the scope's hosts.** With an allowlist, the Fetch patterns are `https://host*` per host, never `*`. Requests to other hosts are not paused or signed, and their HTTP cache is unaffected. They still slowed by about 34 ms on a 41-request page (benchmarks.md), most likely because Chromium sends every request through the DevTools interceptor once `Fetch` is enabled and matches patterns after that. The in-sandbox egress proxy is the way to remove that cost. `scope: "all"` must pause everything; it is opt-in. A pattern can match more than the scope (`host*` also matches `host.evil`), so every paused request is checked against the exact scope before it is signed.
- **The signer is a pure package.** `internal/botauth` turns a request's components (authority, Signature-Agent, key, time, nonce) into headers, with no CDP or network code. It can later run in the egress proxy's hook if that hook ever sees requests in the clear. HTTPS signing there would need TLS interception, which is not built.
- **Both header formats.** `cloudflare` (default): `Signature-Agent` as an sf-string, covered as `"signature-agent"`, which Cloudflare verifies today. `ietf` (httpsig-protocol draft): a dictionary, covered as `"signature-agent";key="sig1"`. Cloudflare's `web-bot-auth` library verifies both in our tests.
- **Fail closed at creation, degrade open at runtime.** A session that asks to sign but cannot (no settings, no key, an agent URL off the directory's host, empty scope, unknown `keyId`) is refused with 400. A signing session whose key is revoked keeps browsing unsigned rather than failing pages. The agent refreshes its key every 10 s and signs only with a key the control plane confirmed in the last 15 s; if refreshes fail, requests go unsigned from then until one succeeds. So a revoked key stops signing within 15 s even when the control plane is unreachable.

## 2026-11-28: core Sprint 2 (idle sleep, usage ledger, watchdog)

- **Idle means no client activity, not no client.** Activity is a client connecting or sending a CDP message. A connected client that sends nothing for `idleTimeoutSec` is paused too; its next message wakes the session and is answered, so a client sees a slower reply, never an error. Chromium's replies and events do not count: pages with live updates (websockets, ads, polling) would otherwise never sleep. A client waiting on events alone (no commands) for longer than the timeout sees them stop until it sends something.
- **Freeze, not tear down.** Docker `pause` keeps memory and connections, so resume takes milliseconds and nothing has to be restored. Only the Docker runtime can do it; other runtimes refuse a non-zero `idleTimeoutSec` with 400 instead of ignoring it.
- **The ledger meters on the database clock.** Replicas' clocks never enter the numbers. A heartbeat writes whole seconds since the last row and leaves the fraction for the next one; pause and stop round up, so each active interval totals its length rounded up. `idle_resumed` is recorded beside the spec's events, because active time cannot be exact without knowing when a pause ended.
- **The heartbeat stops a sandbox only on a clear answer or a long silence.** 410 (session ended more than 3 minutes ago, or unknown) stops it at once; a session that just ended answers 200 `ending`, because the owner thaws, saves and removes the sandbox after marking it ended, and a 410 in that window would stop the browser mid-save; 404 does not, since a control plane older than the endpoint answers 404. Silence counts attempts, not time, so a frozen sandbox that wakes after an hour does not stop itself. Twenty attempts is ten minutes, longer than a replica's lease, so a replica handover never trips it.
- **The reaper spares the browser's crash handler.** Chromium starts `chrome_crashpad_handler` with a double fork and `setsid`, so init adopts it in every healthy session; measured in a real container, the first reaper killed it each time. It is recognised by its executable next to the running browser's, and only while that browser runs.
- **Saved bytes are a lower bound.** `proxy_bytes_saved_by_diet` counts bytes not read from cut responses; a request blocked before it was sent has no knowable size.

## 2026-11-26: `openbase connect` and docs for agents

- **Edit the tool's own file, never replace it.** Each client is one table entry (paths per OS, project file, key name, entry shape, doc URL) in `internal/connect/clients.go`. JSON and JSONC files are edited as text at the span of the one entry, so other servers, settings, comments, key order and indentation survive; Codex's TOML is parsed with `github.com/pelletier/go-toml/v2` (now a direct dependency) to find the table, refusing inline or dotted definitions it cannot edit safely. A file that does not parse is refused with its line and column and left as it was. Writes are atomic (temp file and rename, through symlinks, keeping the mode), preceded by a timestamped backup, and refused when the file changed between plan and write.
- **Stdio and no key by default.** The entry runs `openbase mcp`, which reads the key `openbase up` saved (and `OPENBASE_HOME` when set), so no secret lands in a file that may be synced or committed. Only when the key comes from the environment does the user file get an `env` block, written 0600; project files refuse that, and `--transport http` (key in a header) is user scope only, since project files are usually committed. The key is checked against `/v1/projects` before anything is written.
- **`--check` proves what the tool will do.** It reads the entry back from the file, starts the same command with the same environment (or connects to the same URL with the same headers), lists tools and opens and releases a session, so a wrong path or key shows up before the user restarts the tool.
- **llms.txt is embedded, llms-full.txt generated.** `docs/llms/` is a Go package so the server binary carries both files and serves them without a key at `/llms.txt` and `/llms-full.txt`; a unit test rebuilds llms-full.txt from llms.txt and five docs and fails when the committed copy differs.
- **SETUP.md is tested as written.** `scripts/agent-setup-test.sh` runs its `sh` blocks in a clean Ubuntu container with three documented text substitutions (local release, stack name and ports, client), so the document cannot drift from the commands that work.

## 2026-11-28: core Sprint 3 (state store, live fork)

- **Saved contexts keep a list, not skip one.** A profile save takes only the files Chromium needs to come back logged in (cookies, site storage, logins, preferences, history, tabs). New Chromium directories stay out until named, so saved contexts cannot silently grow.
- **Cookies are checkpointed every second, not flushed on events.** Chromium commits cookies on a 30 s timer and has no flush a session can count on before a kill. The agent reads the jar over CDP each second and uploads it only when it changed; the control plane seals it and the next session applies it over the profile. A clean save supersedes it.
- **The context writer lock is a lease.** One minute, renewed by the owning replica's heartbeat. A lapsed lease frees the context and fences the old holder out of checkpoints and saves. A lock without a lease (from a replica older than migration 127) counts as held, so a rolling upgrade cannot admit a second writer, and a session that just ended keeps its lock for its final save.
- **Live fork copies state over CDP, not a profile clone.** The source keeps running and its cookies, tabs and each tab's top-frame local and session storage are written into warm sandboxes, which meets fork(10) < 1.5 s without a reflink volume. A full-profile CoW clone stays open with the reflink work.

## 2026-11-26: safe-action mode

- **Hold at the CDP Fetch request stage, in the existing interceptor.** One interceptor keeps the order fixed: navigation policy, resource map, safe-action hold, outgoing-headers hook, continue. A second CDP client pausing the same requests would make the order depend on attach timing. Holding in the egress proxy was ruled out: it sees HTTPS only as a CONNECT tunnel, so it cannot tell a POST from a GET.
- **State-changing means "not GET, HEAD or OPTIONS", plus rules.** A side-effecting GET cannot be detected from the request, so rules can hold named GET URLs. Rules reuse the navigation-policy URL pattern syntax rather than a new one.
- **Approve continues the request unmodified; reject fails it with `BlockedByClient`.** Replaying a request from the agent was ruled out: it would lose the page's cookies, streaming body and fetch semantics. `BlockedByClient` is what navigation policies already use, so pages and logs see one error for "OpenBase refused this".
- **Exactly-once decisions under a lock, with a one-use ticket for the browser-stage pause.** Chromium pauses a request once per Fetch-enabled session (target, then browser). Without the ticket an approved request would be held a second time; with a ticket keyed by frame, method, URL and body digest, the second pause continues once and only once.
- **WebSockets are documented as a gap, not "blocked".** Measured on the shipped Chromium: Fetch never pauses the handshake, `Network.setBlockedURLs` and the `URLBlocklist` policy do not stop it, a CSP header added with `Fetch.continueResponse` is applied to worker scripts but not to documents, and the proxy cannot tell `wss` from `https`. A main-world script patching `WebSocket` is bypassed by a fresh iframe's constructor. Claiming a block we cannot enforce would be worse than an honest gap with host-level refusal as the fix; an integration test pins the behaviour.
- **No new event stream.** The repo has no per-session event stream; webhooks are the event channel (`session.action.held`, `session.action.decided`) and the list endpoint long-polls with `wait` for callers without a webhook receiver.
- **Only write-capable resource types are paused when safe-action mode is the only reason to intercept.** CDP Fetch interception can keep Chromium from using its HTTP cache for the requests it pauses, so images, fonts, stylesheets, scripts and media (always GET) are not paused; URL rules or a serving resource map still pause everything. Chromium refuses WebSocket, Prefetch, SignedExchange and FedCM in a Fetch filter, and one unknown type fails `Fetch.enable` for the whole session, so the list holds only types the shipped Chromium accepts. The benchmark compares cache hits with safe mode off and on.
- **The hold state machine is its own package** (`internal/safeaction.Book`, with a two-method `Release` interface). The CDP interceptor is one caller; the planned in-sandbox egress proxy can be another without copying the exactly-once, timeout and limit logic.
- **Records are copied to the control plane** (new `safe_actions` table, migration 105) so the history and screenshots outlive the session and follow retention. The agent stays the owner of the paused request; the control plane only proxies decisions to it.
- **Safe-action sessions start cold.** The interceptor must be attached before Chromium is reported ready, as with resource maps (`WarmBypass` `safe_actions`).
- **Signing is the outgoing-headers hook** (merged with Web Bot Auth, 2026-11-28). A held request is signed only after approval, as it continues, so a long hold never sends an expired signature and a rejected request is never signed. When both features are on, the Fetch patterns are the union of the safe-action resource types and the signing hosts.
- **A pending hold keeps the session awake** (merged with idle sleep, 2026-11-28). A frozen sandbox could neither take the decision nor run the hold's timeout, so the agent reports no idle time while any action is pending; the hold timeout still bounds how long that lasts.
- **Human-only approval is not claimed.** Anyone with the project's API key can approve; the handoff page is where people decide, and a watch-only link cannot.

## 2026-11-29: receipts v0

- **The control plane signs, not the sandbox.** The receipt states what a person approved; the control plane records that approval itself (decider, time, a digest of what the approval screen showed, the request digest) before it forwards the decision to the agent. The agent reports only the site's answer, and the control plane signs only when that report is for the same request digest and decider. A sandbox that escaped Chromium could otherwise sign approvals nobody gave. It already holds the Web Bot Auth key while a signing session runs (see Web Bot Auth), so receipts trust the agent's report of the response, not its report of the approval.
- **One key for requests and receipts, separated by context strings.** Reusing the project's Web Bot Auth key and directory means one place to publish, rotate and revoke, and verifiers find the key the way sites do. Every signed message starts with its own context (`openbase-receipt-v0\n`, `openbase-choice-v0\n`), and RFC 9421 signature bases cannot start with those bytes, so no signature is valid in two places.
- **JCS with integers only.** RFC 8785 is the standard canonical JSON, with implementations in most languages. Restricting numbers to integers within 2^53 removes the one hard part (ECMAScript float formatting). The verifier refuses duplicate keys, invalid UTF-8 and unknown fields, so two parsers cannot read one signed file differently.
- **The choice is sealed before the request leaves.** An agent's choice (`PUT .../choice`), or the page's product and URL at confirmation, is signed while the request is still held, so neither the site's answer nor anything after it can change what the receipt says was chosen. Receipts carry no offer, commission or merchant-payment data, and agent-side code has no field for it.
- **Salted request digest.** A plain hash of the request would let a receipt holder confirm guesses of low-entropy fields such as a card number. A 32-byte random salt per request, kept server-side, prevents that and still lets the operator open the commitment.
- **Receipts outlive retention.** They are small and are the record later attribution keys on, so session retention does not delete them; project deletion does. An owner whose retention rules differ deletes them one at a time (`DELETE .../receipts/{receiptId}`). Because they are kept this long they hold no personal data the agent did not seal itself: a page choice takes only product-named fields, skips personal-looking values, and keeps the page URL's origin and path.
- **An approval names what was shown (security review of PR #42).** Records carry the control plane's `shownDigest`; an approve that passes it back is refused when the agent's live record or the stored record differs, and a stored request's fields never change, so a sandbox cannot swap the request between display and approval. The receipt is built from the stored record. Approvals without it still work and get no receipt, so older clients keep working.
- **Verify needs a trust anchor.** A receipt names its own key directory, which anyone can do, so `receipts verify` refuses to trust it alone: `--key`, `--directory` or `--expect-agent` is required.
- **The control plane's clock sets issuedAt**; the sandbox's times are clamped into order, and a failed decision call keeps its approval recorded (the request may have gone), so no choice is sealed after it.
- **The order ID is found by pattern.** JSON keys, the redirect URL, then page text. A wrong guess is possible on odd pages; a missing ID is preferred to a guessed one (an ID needs a digit and a qualifier such as "order #").
- **The verifier is standard-library Go with no OpenBase imports** (`internal/receipt`), so it can be split into its own module and licence later.
