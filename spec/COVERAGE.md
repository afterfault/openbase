# Browserbase API coverage

Every operation in Browserbase's v1 API, what OpenBase does with it, and when.
The source is `spec/browserbase/openapi.yaml` (Browserbase's published reference,
kept as third-party material outside OpenBase's licenses; see `NOTICE`)
plus three operations that exist only in the official SDKs
(`@browserbasehq/sdk` 2.28.0, `browserbase` for Python), marked *SDK*.

The conformance suite fails if an operation in the vendored spec is missing from
this table, so upstream additions cannot slip by unnoticed.

Status: **planned** (in a phase, not built yet), **partial** (built, with the
listed gaps), **done** (passes its conformance tests), **won't** (out of scope,
returns `404` like an unknown route).

## Sessions

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `POST /v1/sessions` | 0 | partial | Supports viewport, extension, timeout, keepAlive, region, metadata, labels, idempotency and project admission, plus `browserSettings.context`, `proxies` (external http, https or socks5 with credentials, none, and the operator pool for `browserbase`; `geolocation` on an external proxy states where it exits and sets a stealth session's time zone and locale, and returns 400 on the pool), `allowedDomains`, `ignoreCertificateErrors` and `proxySettings.caCertificates`. logSession=false suppresses CDP persistence. `browserSettings.softwareWebGL` (OpenBase extension, default `OPENBASE_BROWSER_SOFTWARE_WEBGL`, true) turns Chromium's SwiftShader WebGL off when false. `browserSettings.blockResources` (OpenBase extension, default none) blocks image, font, media or stylesheet requests inside Chromium. `browserSettings.diet` (OpenBase extension, `off`, `agent` or `strict`, default `off`) blocks fonts, media, prefetches, third-party ad and tracker hosts and large images (strict: all images) in the agent's egress proxy. The page's own site, bot-check hosts and hosts that challenge the proxy connect directly; third-party ad and tracker hosts are refused at CONNECT; other hosts are intercepted with a per-sandbox CA, the origin connection copying Chromium's TLS and HTTP/2 handshake (docs/browser-image.md#bandwidth-diet). `browserSettings.resourceMap`, `wireTiming` and `statsTimeline` are OpenBase extensions (see below). `idleTimeoutSec` (OpenBase extension, 0 or 10-21600, default 0, Docker runtime only) freezes the sandbox after that many seconds in which no client connected or sent a CDP message (browser events do not count) and resumes it on the next message or connection (docs/ARCHITECTURE.md#idle-sleep-and-the-usage-ledger). `browserSettings.advancedStealth` and `stealth` (OpenBase extension) turn on stealth mode, and `mode` (`personal` or `automation`) picks its default (docs/stealth.md). `humanInput` (OpenBase extension) paces the MCP tools' input like a person. `browserSettings.passkeys` (OpenBase extension) relays the pages' passkey requests to the person in control (docs/passkeys.md). `egress.exit` (OpenBase extension) sends the session's web traffic through one of the project's home exits, failing closed when it is offline (docs/home-exit.md). blockAds, solveCaptchas, os, verified and risk policies return `400`. |
| `GET /v1/sessions` | 0 | done | Newest first, scoped to the key's project. Filters by status and by `q`: `user_metadata['key']['nested']:'value'` clauses joined by AND, compared as JSON equality. |
| `GET /v1/sessions/{id}` | 0 | done | Returns connection fields while running; `includeLabels=true` adds `{id, name}` labels. |
| `POST /v1/sessions/{id}` | 0 | partial | REQUEST_RELEASE persists COMPLETED before closing connections and stopping the browser. Repeated releases return the final session. |
| `GET /v1/sessions/{id}/debug` | 0 | partial | Returns the live agent page list and CDP URL. Signed debugger links open the live view (screencast with input, no script access); its socket accepts browsers only from the public URL's origin and `OPENBASE_LIVE_ALLOWED_ORIGINS` (others get 403). `access=view` (OpenBase extension) returns the same fields as watch-only links. Custom `expiresIn` is unsupported. |
| `GET /v1/sessions/{id}/logs` | 0 | partial | Gateway CDP entries in observation order. Keeps the newest 50,000 and counts dropped entries. |
| `PUT /v1/sessions/{id}/labels` | 1 | done | Replaces the session's labels by name, creating names the project lacks. |
| `POST /v1/sessions/{id}/uploads` | 1 | done | Streams the `file` field to `/tmp/.uploads/<name>` in the session (OPENBASE_UPLOAD_MAX_BYTES, default 100 MiB). |
| `GET /v1/sessions/{id}/downloads` *SDK* | 1 | done | Zip of the session's downloads. |
| `GET /v1/sessions/{id}/recording` *SDK* | 1 | done | rrweb events, the format the SDK types describe, captured in an isolated world. See [observability](../docs/observability.md). |
| `GET /v1/sessions/{id}/replays` | 1 | done | Pages rendered from 5 fps screencast frames after the session ends, with HLS playlist URLs. |
| `GET /v1/sessions/{id}/replays/{pageId}` | 1 | done | HLS VOD playlist (H.264, 10 fps). Segment URLs carry a signed token, so players need no API key. |
| `POST /v1/sessions/{id}/recording/downloads` | 1 | done | MP4 per page, remuxed from the rendered recording. 409 while running, 422 when not recorded. |
| `GET /v1/sessions/{id}/recording/downloads` | 1 | done | Statuses and signed download URLs. |

## State, files and extensions

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `POST /v1/extensions` | 0 | partial | Validates the upload and expanded zip (50 MiB each), including a root or single-folder extension manifest. |
| `GET /v1/extensions/{id}` | 0 | partial | Project-scoped extension metadata. |
| `DELETE /v1/extensions/{id}` | 0 | partial | Returns 204. Accepts requests without Content-Type. Archives remain available to an attached live agent until it ends. |
| `POST /v1/contexts` | 1 | done | Returns the encryption fields for compatibility. Profiles are saved server-side by `browserSettings.context.persist`, encrypted at rest with AES-256-GCM. |
| `GET /v1/contexts/{id}` | 1 | done | |
| `PUT /v1/contexts/{id}` *SDK* | 1 | done | Deprecated upload response; its `uploadUrl` answers 410. |
| `DELETE /v1/contexts/{id}` | 1 | done | 409 while a live session persists to it. |
| `GET /v1/downloads` | 1 | done | The agent collects finished files every second and once more as the session ends. Downloads are allowed without a prompt, including plain-HTTP files and repeated automatic downloads, unless a connected client sets its own `Browser.setDownloadBehavior`. A client's `deny` outlives its connection, an abandoned session (no client for the idle timeout) returns to Chromium's prompt, and each session is capped by `OPENBASE_DOWNLOAD_MAX_FILES` (200) and `OPENBASE_DOWNLOAD_MAX_SESSION_BYTES` (2g); past a cap the control plane answers 429 and the browser denies further downloads. |
| `GET /v1/downloads/{id}` | 1 | done | Metadata or file content, chosen by `Accept`. |
| `DELETE /v1/downloads/{id}` | 1 | done | |
| `POST /v1/certificates` | 1 | done | One PEM or DER CA certificate. Sessions trust it through `proxySettings.caCertificates` (NSS database). |
| `GET /v1/certificates` | 1 | done | |
| `GET /v1/certificates/{id}` | 1 | done | |
| `DELETE /v1/certificates/{id}` | 1 | done | |

## Organization

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `GET /v1/projects` | 0 | partial | Lists the authenticated project. |
| `GET /v1/projects/{id}` | 0 | partial | Project-scoped metadata, default timeout and concurrency. |
| `GET /v1/projects/{id}/usage` | 1 | done | `browserMinutes`: whole minutes per session, rounded up, from first healthy observation to the end. `proxyBytes`: bytes through upstream proxies, reported by the agent every 10 s and at the end. |
| `POST /v1/labels` | 1 | done | 409 for a duplicate name. |
| `GET /v1/labels` | 1 | done | Oldest first with `nextCursor` pagination. |
| `PATCH /v1/labels/{labelId}` | 1 | done | Assignments follow the renamed label. |
| `DELETE /v1/labels/{labelId}` | 1 | done | Removes the label from its sessions. |
| `POST /v1/navigation-policies` | 2 | planned | Domain allow and deny lists. |
| `GET /v1/navigation-policies` | 2 | planned | |
| `GET /v1/navigation-policies/{id}` | 2 | planned | |
| `PATCH /v1/navigation-policies/{id}` | 2 | planned | |
| `DELETE /v1/navigation-policies/{id}` | 2 | planned | |
| `POST /v1/webhooks` | 4 | done | HTTPS endpoints (`OPENBASE_WEBHOOK_ALLOW_HTTP` for http), SSRF-checked at create and on every delivery. Event types beyond Browserbase's: `session.*`, `recording.ready`, `run.completed`. See `docs/webhooks.md`. |
| `GET /v1/webhooks` | 4 | done | Cursor pagination; secrets are never listed. |
| `GET /v1/webhooks/{id}` | 4 | done | |
| `PATCH /v1/webhooks/{id}` | 4 | done | `{"enabled": true}` re-enables an endpoint disabled after repeated failed deliveries and resumes its paused deliveries gradually. Delivery is at least once, unordered; dedupe by `webhook-id`. |
| `DELETE /v1/webhooks/{id}` | 4 | done | |
| `POST /v1/webhooks/{id}/secret` | 4 | done | 24 h overlap with both signatures; 429 inside it unless `revokeImmediately`. |

## Layers above the browser

| Operation | Phase | Status | Notes |
| --- | --- | --- | --- |
| `POST /v1/fetch` | 4 | done | `format` `json` and `schema` answer 501 (no model calls). Extensions: `engine` (`browser` default, `http`), `timeout`, `screenshot`, `contextId`. See `docs/fetch.md`. |
| `POST /v1/search` | 4 | done | SearXNG via `OPENBASE_SEARCH_URL`, or a hosted provider (Exa, Parallel, Brave, Tavily) via `OPENBASE_SEARCH_PROVIDER` with SearXNG as its fallback (501 with neither). Engines are health-checked; nothing usable answers 503 with the reasons. `category`, `userLocation`, `moderation`, `objective`, `provider` and `mode` answer 400. See `docs/search.md`. |
| `GET /v1/functions` | 4 | done | |
| `GET /v1/functions/builds` | 4 | done | Also `POST /v1/functions/builds` (multipart upload, as the Browserbase CLI sends) and `openbase functions deploy`. |
| `GET /v1/functions/builds/{id}` | 4 | done | Extra cause codes: `BUILD_FAILED`, `TIMED_OUT`, `INTERNAL_ERROR`. |
| `GET /v1/functions/builds/{id}/logs` | 4 | done | |
| `GET /v1/functions/invocations/{id}` | 4 | done | |
| `GET /v1/functions/invocations/{id}/logs` | 4 | done | Secret values are redacted. |
| `GET /v1/functions/versions/{id}` | 4 | done | |
| `GET /v1/functions/versions/{id}/invocations` | 4 | done | Cross-function history at `GET /v1/x/functions/invocations`. |
| `GET /v1/functions/{id}` | 4 | done | |
| `POST /v1/functions/{id}/invoke` | 4 | done | Isolated container, no network; CDP and HTTP only through the session agent. On Docker, opt-in (`OPENBASE_FUNCTIONS_ENABLED`) unless under runsc or kata; otherwise 501. Bounded queue (429 when full). See `docs/functions.md`. |
| `POST /v1/functions/{id}/secrets` | 4 | done | |
| `GET /v1/functions/{id}/secrets` | 4 | done | |
| `DELETE /v1/functions/{id}/secrets/{secretId}` | 4 | done | |
| `GET /v1/functions/{id}/versions` | 4 | done | |
| `POST /v1/secrets` | 4 | done | HPKE-sealed by the client; re-encrypted at rest; never returned. |
| `GET /v1/secrets` | 4 | done | |
| `GET /v1/secrets/keypair` | 4 | done | |
| `DELETE /v1/secrets/{id}` | 4 | done | |
| `GET /v1/secrets/{id}` | 4 | done | |
| `PATCH /v1/secrets/{id}` | 4 | done | |
| `POST /v1/agents` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/runs` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `POST /v1/agents/runs` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/runs/{runId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/runs/{runId}/messages` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `POST /v1/agents/runs/{runId}/resume` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `POST /v1/agents/runs/{runId}/stop` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `DELETE /v1/agents/{agentId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `GET /v1/agents/{agentId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |
| `PATCH /v1/agents/{agentId}` | - | won't | Browserbase's hosted agent product. Stagehand and browser-use run on top of OpenBase instead. |

## Connect endpoints

| Surface | Phase | Status | Notes |
| --- | --- | --- | --- |
| `connectUrl` (`wss://<host>/?signingKey=...`) | 0 | done | Browser and page WebSockets exercised with real Chromium, Playwright `connectOverCDP`, Puppeteer `connect` and raw CDP. Stagehand 4 launch and model-free `Stagehand.create` pass; its in-browser extension reaches the same URL through the session agent. |
| Legacy connect (`?apiKey=...&sessionId=...`) | 0 | done | Query key or `X-BB-API-Key` header with `sessionId`. Invalid credentials return 401, unknown sessions 404 and ended sessions 410. |
| `seleniumRemoteUrl` | 2 | planned | Until then the field is returned, and the endpoint answers `501` with an explanation. |
| Stagehand Model Gateway (`/v1/llm/responses`) | - | won't (for now) | Stagehand runs with the user's own model key. |

## OpenBase extensions for coding agents

Not part of Browserbase's API; all under `/v1/x/` or OpenBase-only paths. See [docs/mcp.md](../docs/mcp.md) and [runs.md](runs.md).

| Surface | Phase | Status | Notes |
| --- | --- | --- | --- |
| MCP over Streamable HTTP (`/mcp`) | 3 | done | Project API key auth; tools for sessions, snapshot refs, actions, screenshots, check_page, visual baselines, record_flow, perf_trace with HAR, handoff, test inbox, tunnels and eval runs. Integration-tested with the official Go SDK client on real Chromium. |
| MCP over stdio (`openbase mcp`) | 3 | done | Proxy to a server's `/mcp`; same tools, progress forwarded. |
| Developer tunnel (`openbase tunnel PORT`, `/v1/x/tunnels`) | 3 | done | Reverse tunnel reachable in attached sessions as `http://localhost:PORT`, HTTP and WebSockets. Only the opening API key attaches it unless opened with `--share`. In memory on the replica that opened it; with several replicas use `service.sessionAffinity: ClientIP` or sticky routing. |
| Test inbox (`/v1/x/inboxes`) | 3 | done | SMTP catch-all sink with per-project addresses, long-poll reads (newest first) and extracted links. Per-inbox and per-project storage caps with oldest-first eviction, per-connection recipient and size limits, expiry at most 7 days. |
| Eval runs (`/v1/x/runs`) | 3 | done | Runs, steps, verdicts with a grader token (accepted until 30 days after the run ends), JSONL export, dashboard timeline next to the recording. Secret typed values and link tokens are redacted from steps; abandoned runs are swept to `aborted`. |
| Compiled functions (`/v1/x/runs/{id}/compile`, `/v1/x/compiled`, `/v1/x/compiled-runs`) | 3 | done | A recorded run becomes a typed, versioned function with durable locators and protocol steps; runs with no model; one-step repair by the caller or a repair command, re-checked and promoted as a new version; Playwright export. MCP `compile_run`, `run_function`, `repair_step`; CLI `openbase compile`, `openbase compiled`. See `docs/compile.md`. |
| Artifacts (`/v1/x/artifacts/{id}`) | 3 | done | Screenshots, diffs, MP4, GIF and HAR from MCP tools; signed links that expire after 24 hours; credentials redacted from HAR. |
| Navigation policies (`/v1/x/navigation-policy`, `browserSettings.navigationPolicy`, `/v1/x/sessions/{id}/navigation-violations`) | 2 | partial | One policy per project, narrowed per session; domain and URL allow and block lists, private networks blocked unless the operator allows a range, download block and size cap. Enforced at the egress proxy, by CDP interception on every target, by the image's Chromium policy (`file://`), and by a CDP filter (which also refuses `chrome:` pages in every session); warm-pool claims get the session's policy before the claim answers. Violations are stored (1,000 per session) and shown on the dashboard. Browserbase's category-based `/v1/navigation-policies` stays planned. See [navigation-policies.md](../docs/navigation-policies.md). |
| Local stack (`openbase up`, `openbase down`) | onboard | done | Starts the compose stack (control plane, Postgres; browser image pulled) with Docker, waits for a working key, prints the API URL, key and dashboard and saves them to `~/.openbase/credentials.json`. Idempotent; `down` keeps data, `down --volumes` deletes it. Clear errors for Docker missing, not running or not permitted, and for busy ports. Records the CLI version: a newer CLI upgrades the stack's compose file and default images, an older one refuses. Session network `openbase-sessions-<name>`. |
| Client setup (`openbase connect CLIENT`) | connect | done | Merges an `openbase` MCP entry into the config file of Claude Code, Codex, Antigravity, Cursor, Windsurf, VS Code (Copilot), Gemini CLI, Cline, Roo Code or Zed, user or project scope (`--project`), with Windows, macOS and Linux paths; `--print` for any other client. Idempotent, backs the file up, refuses files it cannot parse, keeps comments in JSONC, `--dry-run` diff, `--remove`. Stdio by default with no key written when `openbase up` saved one; `--check` starts the configured server as the tool would and opens and releases a session. Golden-file tests per client and scope; `TestConnect` (integration); `scripts/connect-e2e.sh` with the real claude, codex and gemini CLIs (by hand). |
| `/llms.txt`, `/llms-full.txt` | connect | done | Served without a key by the control plane from `docs/llms/` (embedded); llms-full.txt is generated from llms.txt and the setup, quickstart, MCP, compatibility and runtime docs, and a unit test fails when it is stale (`make llms`). |
| Context list (`GET /v1/x/contexts`) | onboard | done | A project's contexts, newest first, with `saved` (has stored data) and `inUse` (locked by a pending or running session); `name` filter, `limit` 1-1000. Backs `openbase contexts list`. |
| Session handoff over REST (`POST /v1/x/sessions/{id}/handoffs`, `GET /v1/x/handoffs/{id}`) | onboard | done | The MCP `handoff` tool's link for any running session of the project (409 otherwise); `message`, `ttlSeconds` 60-3600, `allowInput`. The GET reports `done` and `expired`, so a client can wait for the human. |
| Sign-in once (`openbase login URL`) | onboard | done | Opens a session on a persistent context with a handoff link in the user's browser; on Done it confirms the save, releases the session, waits until the context is saved and prints the `browserSettings.context {id, persist}` snippet. An interrupted or failed login saves nothing and leaves an existing context's profile unchanged. `openbase contexts list/delete`. |
| Confirmed context save (`browserSettings.context.confirmSave`, `POST /v1/x/sessions/{id}/context/confirm`) | onboard | done | OpenBase-only. With `confirmSave: true` (requires `persist: true`, else 400) the context is saved at release only after the confirm call (204; 409 if the session is not running or did not ask; 404 for another project's session). |
| Resource maps (`/v1/x/resource-maps`, `browserSettings.resourceMap`, `GET /v1/x/sessions/{id}/resource-map`) | observe | done | Stored responses answered in the browser through CDP Fetch, with the page's original URLs. Sources: a record-mode session, HAR, JSON manifest, directory tar. Modes `strict` (misses fail with `ERR_INTERNET_DISCONNECTED` and are reported) and `passthrough`; POST matching by body digest (SHA-256, or a per-project HMAC for recorded maps); redirects; size, entry, path-traversal and per-project quotas. Recorded maps drop credentials unless `keepCredentials` is set and follow `OPENBASE_RETENTION_DAYS`. Never widens egress: domain policies and the egress floor bind answers, and strict mode refuses every connection. WebSockets are not answered from a map. See [deterministic-runs.md](../docs/deterministic-runs.md). |
| Wire timing and explain-slow (`browserSettings.wireTiming`, `GET /v1/x/sessions/{id}/explain-slow`, `GET /v1/x/sessions/{id}/har`) | observe | done | Per-request blocked/dns/connect/tls/send/wait/receive phases in the network log and HAR; a report splitting a session, window or step into network (by phase and host), main thread, browser and gateway overhead, with stall, burst, long-TTFB and slow-DNS flags. Also the MCP `explain_slow` tool and `openbase explain-slow`. |
| Session stats timeline (`browserSettings.statsTimeline`, `GET /v1/x/sessions/{id}/stats`) | observe | done | One-second samples of sandbox memory, CPU, JS heap and open targets plus agent events and gateway commands on one monotonic clock with a wall anchor; dashboard chart on the session page. |
| Session bandwidth (`browserSettings.diet`, `GET /v1/x/sessions/{id}/bandwidth`) | core | done | OpenBase-only. `egressBytes` counts every byte the sandbox's egress proxy carried to and from the network, `proxyBytes` the part through upstream proxies, and `diet` holds the mode, blocked requests per reason, the upstream bytes of cut responses that were never fetched (a lower bound) and the relayed (passthrough) tunnels. Reported by the agent every 10 s and at the end (migration 125). Tested in `internal/agent/diet_test.go`, `cmd/openbase/diet_integration_test.go`. |
| Crash reports (`GET /v1/x/crash-reports`, `/v1/x/crash-reports/{id}`, `crashReportId` on sessions and `session.ended`) | observe | done | Renderer crashes, browser exits and lost or OOM-killed sandboxes: signal or exit code, OOM, memory, last 50 CDP method names, uptime, image and Chromium version; no page content or URLs. Newest `OPENBASE_CRASH_REPORTS_KEEP` per project. MCP `crash_reports` tool. |
| Home exits (`/v1/x/exits`, `egress.exit`, `openbase exit`) | 2 | done | A machine paired to one project with a single-use code carries the web traffic of the sessions that chose it, over one outbound TLS connection pinned at pairing. Refuses private, LAN, link-local, metadata and loopback destinations at connect time, other projects' and other sessions' connections, and ports other than 80 and 443; per-exit connection and bandwidth caps, per-session usage, pause and revoke; sessions fail closed with an `exit` navigation violation when it is offline. Service install for launchd, systemd user units and Windows scheduled tasks. Integration-tested with real Chromium. See [home-exit.md](../docs/home-exit.md). |
| Web Bot Auth (`/v1/x/botauth/keys`, `/v1/x/botauth/settings`, `/v1/x/botauth/directories/{projectId}`, `/.well-known/http-message-signatures-directory`, `browserSettings.botAuth`) | 2 | done | Per-project Ed25519 keys (create, rotate with publish-then-sign and an overlap, revoke; at most 10 published; seeds sealed at rest, only public JWKs shown) and `openbase botauth keys|settings`. Signed key directory with the draft's media type, `Content-Digest` and one signature per key, cacheable for an hour. Sessions sign in-scope requests in the sandbox at the CDP Fetch point after the navigation policy and resource maps (`Signature-Agent`, `Signature-Input`, `Signature`; 60 s lifetime, 64-byte nonce; `cloudflare` or `ietf` format); allowlisted hosts only by default, never signing other hosts or redirect hops out of scope. Verified end to end against Cloudflare's `web-bot-auth` library with real Chromium. Registration with Cloudflare is manual. WebSocket handshakes are not signed. See [web-bot-auth.md](../docs/web-bot-auth.md). |
| Unique context names | onboard | done | A live named context's name is unique within its project (migration 080); a duplicate `POST /v1/contexts` with a name returns 409. |
| Cookie import (`openbase login --import-from chrome --domain D`) | onboard | experimental | Off unless asked. Reads only D and its subdomains from a local Chrome or Chromium profile (Keychain, DPAPI or libsecret), lists names without values, asks, and writes them with `Storage.setCookies`. Values never reach the CLI's output. Skips partitioned cookies; IDNA `--domain`; refuses a non-HTTPS, non-loopback server. The session log replaces the parameters and results of the cookie CDP methods, Cookie and Set-Cookie header values in `Network.setExtraHTTPHeaders` and `Fetch.*` commands, and `Target.sendMessageToTarget` parameters, and drops the parameters or result of any later frame containing a cookie value seen in those methods; it cannot catch a page-set cookie read by script before a client touched cookies. Chrome's app-bound (v20) encryption is refused with a clear error. |
| Checkpoint and fork (`POST /v1/x/sessions/{id}/checkpoint`, `GET /v1/x/checkpoints/{id}`, `POST /v1/x/checkpoints/{id}/fork`, `DELETE /v1/x/checkpoints/{id}`) | modal | experimental | Off unless `OPENBASE_RUNTIME=modal` and `OPENBASE_MODAL_SNAPSHOTS=true` (else `501`). A checkpoint is a Modal memory snapshot and ends its source session (`COMPLETED`, detail `checkpointed`); `fork {count: 1-50}` starts new sessions restored from it with JS heap, tabs, cookies and storage intact, re-identified before they are returned. Memory snapshots kept 7 days (`410` after; the record is then deleted, and `DELETE` removes it at once; Modal has no snapshot delete). Forks are refused with `409` after the image or allowlists change. Only started forks are listed. Live connections, in-flight requests, recording, context save, functions and proxy or navigation settings do not carry over; the last four are refused with `400`. Integration-tested on real Modal with five forks. See [runtimes/modal.md](../docs/runtimes/modal.md#experimental-checkpoint-and-fork). |
| Project deletion (`DELETE /v1/x/admin/projects/{id}`) | ops | done | Admin key only. `409` while sessions are live unless `force=true` (keys revoked, sessions released first); destroys the project's data keys first, so no copy of its stored data can be opened, then removes every row and blob of the project; resumable and idempotent, audit-logged and recorded in `project_deletions`. Modal memory snapshots stay until Modal expires them. See [admin-api.md](../docs/admin-api.md). |
| Site atlas (`GET`/`DELETE /v1/x/site-atlas`, `GET /v1/x/site-atlas/origins`, `GET /v1/x/site-atlas/sharing`, `PUT`/`DELETE /v1/x/site-atlas/skills`, `POST /v1/x/site-atlas/skills/verify`, `GET`/`PUT /v1/x/admin/projects/{id}/site-atlas`, MCP `site_atlas`) | observe | done | OpenBase-only. Per project and origin: affordances with locators built from trusted attributes, endpoints (method, path template, auth kind, response shape hash), observed rate limits with a safe pace, and registered compiled skills; each with provenance, confidence and expiry. navigate adds a note of at most five lines the first time a connection reaches a known origin. Structure only; nothing for strict-privacy or stealth sessions. Cross-project sharing by admin-set share group. See [site-atlas.md](../docs/site-atlas.md). |
| Privacy setting (`GET`/`PUT /v1/x/privacy`, `browserSettings.privacy`) | observe | done | OpenBase-only. `standard` (default) masks form values in DOM recordings and paints form fields over in stored frames and screenshots, dropping frames that cannot be masked; `strict` stores no recording or screenshot. A session runs at the stricter of its own and its project's setting. Resource-map `record` mode is refused under `strict` and on a saved context. See [privacy.md](../docs/privacy.md). |
| Encryption at rest (`GET`/`PUT /v1/x/encryption`, `POST /v1/x/encryption/rotate`) | ops | done | OpenBase-only. Every stored object sealed with AES-256-GCM under a per-project data key and bound to its object id, wrapped by the installation's local key or the project's own Vault transit key (`mount`, `namespace`; private addresses need `OPENBASE_KMS_ALLOW`). The token is never returned; a refusing Vault answers `424`. See [encryption-at-rest.md](../docs/encryption-at-rest.md). |
| Link revocation (`POST /v1/x/sessions/{id}/links/revoke`, `POST /v1/x/links/revoke`) | observe | done | OpenBase-only. Ends every live-view, recording and handoff link issued so far for one session, or for every session of the project, and closes open views (`4001`). See [observability.md](../docs/observability.md#live-view). |
| Sandbox debugging (`OPENBASE_SANDBOX_DEBUG`) | ops | done | Refused system calls as `OpenBase.sandboxDenied` session log entries (and `SCMP_ACT_LOG` calls as `OpenBase.sandboxAudited`), with syscall name, process and action. Docker with runc only; runsc, kata, Kubernetes and Modal warn. See [sandbox-debugging.md](../docs/sandbox-debugging.md). |
| Live fork (`POST /v1/sessions/{id}/fork`) | onboard | experimental | Docker runtime. `{count: 1-50}` starts sessions holding a running session's cookies and open tabs, with each tab's top-frame localStorage and sessionStorage (not IndexedDB, Cache Storage or iframe storage); the source keeps running. Forks take its viewport, lifetime, region, proxies, resource blocking, CA certificates and extension (not userAgent, locale, timezone or logSession), never record and never persist a context. `201 {sourceId, sessions, failed, error}`; `404` unknown source, `400` bad count, `409` source asleep. fork(10) in 262-293 ms with a warm pool of 10 (`TestStateStore`). |
| Safe-action mode (`browserSettings.safeActions`, `/v1/x/sessions/{id}/actions`) | safe | done | Off by default. `hold` pauses state-changing requests (any method but GET, HEAD, OPTIONS, plus URL and method rules: allow, hold, block) at the CDP Fetch request stage until approved (continued unmodified) or rejected (`BlockedByClient`); `block` refuses them. Timeout rejects by default. Each record has a masked URL, header summary, decoded and masked body preview, initiator frame, triggering element, a screenshot and a deterministic summary. List (long-poll), approve and reject over REST, CLI (`openbase actions`), MCP (`list_pending_actions`, `approve_action`, `reject_action`), the handoff page and webhooks (`session.action.held`, `session.action.decided`). WebSocket handshakes and FedCM requests cannot be paused (documented gaps). See [safe-actions.md](../docs/safe-actions.md). |
| Receipts (`/v1/x/sessions/{id}/receipts`, `PUT .../actions/{actionId}/choice`) | safe | done | v0. A signed receipt (Ed25519 with the project's Web Bot Auth key, JCS RFC 8785 over integers only, detached signature) for each held request a person approved (API, live view or handoff link) once the site answers: approver, what they were shown, method, origin, salted request digest, status, order ID when found, a sealed choice signed before the approval reaches the browser, hold screenshot and response digests. CLI `openbase receipts list|show|verify` (offline with a JWK or saved directory). No offer, commission or payment data. See [receipts.md](../docs/receipts.md). |
| Handoff links (`/handoff/{id}`) | 3 | done | Time-limited live view with optional takeover and a Done button. The live view fills the page below the header. Shown in `docs/media/demos/human-handoff.mp4`; `make demos` rebuilds all demo media. |

## Deployment targets

Not Browserbase operations; how OpenBase itself runs. Details in [kubernetes.md](../docs/kubernetes.md).

| Target | Phase | Status | Notes |
| --- | --- | --- | --- |
| Single node, `docker compose up` | 1 | done | Docker runtime driver. |
| Kubernetes runtime driver (`OPENBASE_RUNTIME=kubernetes`) | 2 | done | One Pod per session with limits, seccomp, read-only root, credentials in a per-session Secret, and a per-installation NetworkPolicy that is re-asserted before each start and blocks the API server and every node address. Evictions and failed nodes end sessions as `session_lost`. Full conformance suite passes on the kind reference cluster. |
| Modal runtime driver (`OPENBASE_RUNTIME=modal`) | modal | partial | Off by default. One Modal Sandbox per session from an image built from the browser Dockerfile (`openbase modal image`), agent tunnel open only to the control plane's CIDRs, hard lifetime and idle timeout, tag-scoped list, watch and sweep (`openbase modal sweep`), egress allowlist that blocks private and metadata ranges and refuses what it cannot enforce. Warm pools and Functions are refused. Unit-tested with a fake client; real-Modal integration tests skip without a token. See [runtimes/modal.md](../docs/runtimes/modal.md) and [benchmarks](../docs/benchmarks.md#modal). |
| Helm chart (`deploy/helm/openbase`) | 2 | done | Bundled or external Postgres, optional Ingress and gVisor RuntimeClass, a ValidatingAdmissionPolicy on 1.30+, GitOps-safe secrets (fails instead of regenerating without `lookup`). `helm lint` and `helm template` on every PR. Phase 2b: replicas, HPA or KEDA, PDB, warm pools, `sessionAffinity` (rows below). |
| Operator (`OpenBase`, `openbase.afterfault.dev/v1alpha1`) | 2 | partial | Reconciles the control plane, database secret, sessions namespace (owned or admin-handed-over only, Pod Security `restricted`, immutable), RBAC through `bind` on fixed ClusterRoles, and node setup; deletion removes live sessions and the namespace it created. Phase 2b: `replicas`, `replicaLease`, `warmPool` and `autoscaling` (HPA) are reconciled, with a PDB for several replicas; no KEDA. Unit-tested with the fake client; not yet run on kind. |
| gVisor RuntimeClass | 2 | done | Helm default since 2b (`sessions.runtimeClassName: gvisor`, warm pool of 2). Full conformance suite passes on kind; Chromium needs no extra flags. A cold start is about twice runc's (p50 3.1 s vs 1.6 s on the reference cluster); a warm claim is p95 126 ms ([benchmarks](../docs/benchmarks.md#kubernetes)). |
| Control-plane replicas | 2b | partial | Any number of replicas on one Postgres: per-session owner, heartbeat lease (`OPENBASE_REPLICA_LEASE`), adoption after lease + lease/5 or at once on clean shutdown, fencing, a leader lease, `LISTEN/NOTIFY` on `openbase_sessions`. Helm and operator: rolling updates, PDB, replica ID from the Pod name, shared blob volume (RWO pins replicas to one node). Tunnels and MCP stay per replica. Load and chaos tested on kind with two replicas (`scripts/k8s-scale.sh`): replica kill, Postgres partition, node restart; the load ramp is CPU-bound at about 1.1-1.3 creates/s on the 8-vCPU reference host ([benchmarks](../docs/benchmarks.md#kubernetes)).. A replica killed with SIGKILL mid-session is integration-tested: sessions keep running, clients reconnect once through another replica, nothing ends `session_lost`. |
| Warm pools | 2b | partial | `OPENBASE_WARM_POOLS` / `OPENBASE_WARM_POOL_SIZE` on Docker and Kubernetes; leader-run scaler (size, min, max, ratio, maxAge), claim by relabel on Kubernetes, `startPath` per session. Helm `sessions.warmPool`, operator `warmPool`; per-pool RuntimeClass allowed by the admission policy. Each pooled sandbox carries a settings fingerprint; stale ones are retired, never claimed. Claim p50 58-74 ms on kind ([benchmarks](../docs/benchmarks.md#kubernetes)). |
| Control-plane autoscaling | 2b | partial | Helm: HPA on CPU or a KEDA ScaledObject on live sessions per replica. Operator: HPA. Session-node capacity is the cluster autoscaler's. Render- and unit-tested only. |
| OpenTelemetry export (`OPENBASE_OTEL_*`) | 2 | done | Off by default. OTLP/HTTP traces (API → session.create → session.start → runtime start → session.ready; gateway.connect linked), low-cardinality metrics, log trace correlation and optional OTLP logs. Helm `telemetry` values, operator via `spec.env`, Compose overlay with Collector, Jaeger, Prometheus and Grafana. The session agent is not instrumented. See [docs/telemetry.md](../docs/telemetry.md). |

