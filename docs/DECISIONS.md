# Decisions

Choices that shape OpenBase, newest first. Each entry records what was decided,
why, and what would make us revisit it. Where the product plan and reality
disagreed, reality won and the difference is written down here.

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

Apache License 2.0 for the whole repository.
