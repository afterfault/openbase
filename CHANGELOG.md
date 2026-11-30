# Changelog

All notable changes to OpenBase. Each release's notes are also in
[docs/releases/](docs/releases/). Pull requests add their notes as files in
[changes/](changes/README.md), which are moved here at release time.

## Unreleased

### Element targeting

- Selectors wait for their element: `click`, `hover`, `type`, `fill` and
  `select_option` look until a visible, clickable match appears, for up to 3
  seconds by default; `timeoutMs` sets the wait per call (at most 30000). An
  invalid selector still fails at once.
- Selectors search open shadow roots and same-origin iframes, for CSS, `text=`,
  `role=`, `:has-text()` and `nth=` alike. A selector that matches nothing on
  a page with cross-origin frames says so and gives their URLs.
- A click blocked by a cookie banner, consent box or modal names the buttons
  likely to close it, with refs, without clicking any of them. Elements inside
  shadow roots are no longer reported as covered by their own host.
- Text matching ignores the source of inline scripts and styles.
### Search and fetch

- The default SearXNG engines are now Yahoo, Yandex and Wikipedia's full-text
  search, chosen by measurement from datacenter addresses; Bing (unrelated
  results), Startpage and Mojeek (blocked) and the stock Wikipedia engine
  (fails on questions) are out.
- OpenBase checks each enabled engine at start-up and every
  `OPENBASE_SEARCH_PROBE_INTERVAL`, asks only the ones that answer, and shows
  each engine's state in `GET /healthz`. When nothing usable comes back,
  `/v1/search` answers `503` with each engine's reason instead of an empty
  or unrelated list. A search that answered with some engines down, or from
  the fallback, says so in `X-OpenBase-Search-Degraded`.
- Optional search providers with your own key: `OPENBASE_SEARCH_PROVIDER` =
  `exa`, `parallel`, `brave` or `tavily`, with SearXNG as the fallback when
  `OPENBASE_SEARCH_URL` is set too ([search](docs/search.md)).
- Fetch: the browser engine waits for in-browser bot checks to finish and for
  pages that render late; the http engine sends `Accept-Language` and retries
  refused or script-only pages once in the browser; `markdown` and `text`
  apply `OPENBASE_FETCH_MAX_BYTES` to the converted output
  ([fetch](docs/fetch.md)).
### Session start

- A session whose browser misses its start time, never answers its health
  check, or exits while starting gets a fresh sandbox instead of failing
  (`OPENBASE_SESSION_START_ATTEMPTS`, default 2). With the Docker runtime the
  start timeout grows with the host's load, up to
  `OPENBASE_SESSION_START_TIMEOUT_MAX` (default 4 × the start timeout).
- MCP `session_create` tries once more when the browser did not start, and
  then says how many creates it made and what to do next.
- A stack from `openbase up` keeps two browsers ready in a warm pool
  (`OPENBASE_WARM_POOL_SIZE=2` in its `.env`).
- MCP `tools/list` leaves out `evaluate` while the project has it off, and
  connected clients (the `openbase mcp` bridge included) are told to list
  their tools again when the setting changes.

### Docs and dashboard

- The README leads with what a coding agent can do with OpenBase, restores the
  feature, media, terminal and docs sections, and has a new hero recorded at
  1600 px from a scripted coding agent (`scripts/demos/hero-flow.mjs`). The
  session page header in the dashboard is one line with the status, and the
  facts sit in a single row.

### Embedding

- `GET /v1/x/sessions/{id}/events` (SSE, and `/events/ws`): a session's
  activity as typed, versioned events (`step.*`, `pointer`, `navigation`,
  `tab.*`, `dialog.*`, `hold.*`, `control.changed`, `session.expiring`,
  `session.ended`, `account.*`) with a per-session `seq`; resume with
  `Last-Event-ID` or `?after=`. Schemas in [spec/events/](spec/events/).
- `POST /v1/x/sessions/{id}/embed-tokens` mints `view` or `control` tokens
  that carry no API key or CDP URL; revoking a session's links closes open
  streams within about a second. `openbase embed token SESSION [--control] [--ttl 15m]`.
  A token is signed with its lifetime, and renewing it never goes past it.
  Tokens go in the `X-OpenBase-Embed-Token` header or a WebSocket
  subprotocol; streams are capped per token and per session
  (`OPENBASE_EVENT_STREAMS_PER_TOKEN`, `OPENBASE_EVENT_STREAMS_PER_SESSION`).
- Take control and give back: while a person holds the browser, driving MCP
  tools return `human_in_control` at once; `wait_for_human` without a
  `handoffId` waits for them, and `control_state` shows the holder. A
  running tool stops at its next step, and CDP clients get a
  `human_in_control` error for commands that act on the page (or a retryable
  `human_in_control_unknown` error when the holder cannot be read).
- MCP results carry `_meta.openbase` (session id; on `session_create` and
  `session_use` also viewer and events URLs and a view token).
- `@openbase/embed` (`packages/embed`, Apache-2.0): `<openbase-browser>`,
  `<openbase-connect>`, React wrappers and a headless `connect()` client,
  about 8.5 KB gzipped.
- Connected accounts: `POST /v1/x/accounts/connect`, `GET` and
  `DELETE /v1/x/accounts`, and the MCP tools `account_connect`,
  `account_wait`, `accounts_list` and `account_delete`: a person signs in
  once and sessions with the saved context start signed in.
- [docs/embed.md](docs/embed.md) and [examples/embed-ade](examples/embed-ade).

### Privacy and isolation

- A privacy setting per project and session (`standard`, `strict`): stored
  frames and screenshots have form fields painted over, inside closed shadow
  roots too; `strict` stores no recording or screenshot. See
  [docs/privacy.md](docs/privacy.md).
- Stored objects are encrypted under a key per project, local or in the
  project's own Vault transit engine, and bound to their object id; deleting
  a project destroys its keys. Unencrypted objects are refused unless
  `OPENBASE_ALLOW_UNSEALED_BLOBS` is set for an upgrade. See
  [docs/encryption-at-rest.md](docs/encryption-at-rest.md).
- The CDP log keeps parameters only of known commands; `perf_trace` HARs keep
  no request bodies, and only timings under `strict`; MCP steps never keep
  typed or chosen values.
- `POST /v1/x/links/revoke` ends every live-view, recording and handoff link
  of a project at once.
- MCP clients sharing a key see and drive their own sessions by default:
  `sessions_list all=true` and `session_use force=true` reach the others. See
  [docs/mcp.md](docs/mcp.md#session-owners).
- [docs/security-model.md](docs/security-model.md) lists each boundary and
  the CI test that checks it.

### Receipts (v0)

- A person's approval of a held safe action now gets a signed receipt once the
  site answers: who approved it and when, what they were shown, the request,
  the order ID when one is found, and the agent's choice, sealed before the
  request left the browser. Signed with the project's Web Bot Auth key.
- `GET /v1/x/sessions/{id}/receipts`, `DELETE .../receipts/{receiptId}`,
  `PUT .../actions/{actionId}/choice` and `openbase receipts list|show|verify|delete`;
  verify needs a key you trust (`--key`, `--directory` or `--expect-agent`) and
  works offline with a saved key. See [docs/receipts.md](docs/receipts.md).
- Action records carry `shownDigest`. An approval that passes it back is refused
  (`409`) when the record changed since it was shown, and a held request's
  fields are fixed once stored. The live view and `openbase actions approve`
  send it (`actions approve --shown DIGEST`).

### Stealth mode for personal sessions

- Personal sessions (a context from `openbase login`, a context created with
  `personal: true`, or `browserSettings.mode: "personal"`) run in stealth mode
  by default: no automation flags, Chrome's own brands in User-Agent Client
  Hints, a desktop screen and work area the window fits on, and the person's
  locale and time zone. `browserSettings.stealth` (or Browserbase's
  `advancedStealth`) turns it on or off for any session, and
  `/v1/x/stealth/settings` sets a project's default and default proxies
  ([stealth](docs/stealth.md)).
- Stealth sessions never sign with Web Bot Auth; asking for both is refused.
  Automation sessions sign as before.
- The bandwidth diet relays a stealth session's traffic untouched, so the TLS
  fingerprint a site sees is Chromium's own.
- External proxies accept `socks5` and `https` with credentials, and a
  `geolocation` that sets a stealth session's time zone and locale.
- CAPTCHA and bot-challenge detection (Cloudflare and Turnstile, reCAPTCHA,
  hCaptcha, DataDome, HUMAN): `session.challenge.detected` and
  `.resolved` webhooks, `GET /v1/x/sessions/{id}/challenges` with screenshots
  and boxes, and the MCP `list_challenges` tool. OpenBase does not solve
  them; the agent hands the step to a person (`handoff`, `wait_for_human`),
  and `browserSettings.solveCaptchas` is still refused with `400`.
- MCP `session_create` takes `stealth`, `mode` and `humanInput` and resolves
  stealth the same way as `POST /v1/sessions`.
- `openbase verify`, the eval tasks and the bench create their sessions with
  `mode: "automation"`, so they never run in stealth.
- `browserSettings.humanInput` paces the MCP tools' clicks, typing and
  scrolling like a person.
- `bench/stealth` compares sessions with stealth off and on
  ([results](docs/benchmarks.md#stealth)).

### Agents

- Safe actions over MCP: a click (or other page tool) whose request is held
  now returns within about a second with `request held: <action id> (<method>
  <url>), awaiting a decision`, instead of waiting for the whole hold. The
  action stays in `list_pending_actions` until it is decided or times out,
  and the next call to the session reports a timeout or a decision made
  elsewhere. `navigate` does the same, and `record_flow` stops at the
  first held page load and reports `recorded N of M steps`. New
  `decide_action` tool (`decision=approve|reject`).
- A rejected or timed-out page load (a form post, a link) shows a "Request
  blocked" page that says nothing was sent, instead of Chromium's error page.
- New MCP `drag` tool: onto an element or by `dx`/`dy` pixels, with real
  mouse events and HTML5 drag-and-drop events for pages that use them,
  inside iframes too. A target out of view is scrolled to with the mouse
  wheel during the drag; when it cannot be reached, or the drop cannot be
  confirmed, `drag` says so. `record_flow` takes `drag` steps.
- Sessions created without a viewport, and warm pools that name none, now
  open at 1280x800 (was 1024x768), where most sites show their desktop layout.
- The MCP `replay` tool is now `recording`.

## v0.1.0 (first release)

OpenBase is an open-source browser for AI agents: each session runs in its
own Chromium on your machine, your Kubernetes cluster or your Modal account,
and agents reach it through the Browserbase API, MCP or raw CDP.

### Install and first run

- `install.sh` installs the CLI on macOS and Linux (amd64, arm64) and checks
  it against the release's `SHA256SUMS`; it never uses sudo. Windows zips are
  attached to the release.
- `openbase up` starts the control plane, Postgres and the browser image with
  Docker Compose, creates an API key and saves it for the other commands.
  `openbase down` stops it and keeps the data.
- `openbase demo` runs a timed session against a form page the CLI serves to
  the browser, so it needs no internet or account.
- A dashboard at `/dashboard/` shows sessions, the live browser, recordings
  and agent runs.

### Logins that persist

- `openbase login URL` opens a live view; a person signs in once and the
  profile is saved, encrypted, as a context that later sessions start with.
- Contexts keep a chosen list of profile files, write cookie checkpoints during
  a session, and hold a lease so two writers never overwrite each other.
- Experimental: `--import-from chrome --domain example.com` copies one site's
  cookies from your local Chrome profile.
- Human handoff: at a step the agent must not do, it sends a person a link; the
  person acts in the same browser, presses Done, and the agent carries on.

### Live fork (experimental, Docker)

- `POST /v1/sessions/{id}/fork` copies a running session's cookies, open tabs
  and top-frame local and session storage into 1 to 50 new sessions while the
  source keeps running. Ten forks answered in 262 to 293 ms with a warm pool of
  10.

### Signed agent identity

- Web Bot Auth: sessions can sign their requests with HTTP Message Signatures
  (RFC 9421) and a `Signature-Agent` header, with a key directory that
  verifiers such as Cloudflare fetch. `openbase botauth` manages keys and
  settings.

### Proof of each run

- `openbase verify CHECK_FILE` runs a short YAML check in a real session and
  writes screenshots, timings, console errors, failed requests and a claims
  manifest. The GitHub Action posts the result on the pull request.
- Every session keeps console, network and CDP logs, and recordings with MP4
  downloads. For MCP agents, each tool call is stored as a step with redacted
  input and output, timing and a screenshot, exportable as JSONL.
- Deterministic runs, wire timing, crash reports, a stats timeline,
  `openbase explain-slow SESSION_ID` and OpenTelemetry export.

### Safe-action mode

- Off by default. When on, the browser pauses each state-changing request
  (a form post, a purchase, a delete) until a person or a policy approves it.
  Pending actions show in the handoff page, the API, MCP and
  `openbase actions list|show|approve|reject`.
- The hold-and-approve protocol has a TLA+ model (`spec/tla`) that CI checks
  with TLC on every change; [safe actions](docs/safe-actions.md) lists what it
  proves and the one case it does not cover.

### Bandwidth diet

- `browserSettings.diet`: with `agent`, the page's own site (the registrable
  domain of each page the session opens) connects directly with Chromium's own
  TLS and nothing on it is cut. Third-party ad and tracker hosts are refused.
  On other third-party hosts the diet drops prefetches, prerenders, web fonts,
  video, audio and images over 256 KiB; `strict` also drops their images and
  web manifests. Documents, scripts, fetch/XHR and POST responses always pass
  whole.
- On the third-party hosts it intercepts, the proxy sends the origin the same
  TLS and HTTP/2 handshake the session's Chromium sent it. Bot-check and
  captcha services are never intercepted.
- Bytes are counted per session (`GET /v1/x/sessions/{id}/bandwidth`).
  Measured savings on 50 public pages: [benchmarks](docs/benchmarks.md#bandwidth-diet).

### For agents and frameworks

- MCP server over stdio (`openbase mcp`) or Streamable HTTP (`/mcp`).
- `openbase connect CLIENT` adds it to Claude Code, Codex, Cursor, Gemini CLI,
  Antigravity, Windsurf, VS Code (Copilot), Cline, Roo Code or Zed, and
  `openbase connect --check CLIENT` starts it the way the tool would and opens
  and releases a session.
- Browserbase API and SDK compatibility (Node and Python), checked by a
  conformance suite; examples for LangGraph, CrewAI, the OpenAI Agents SDK,
  Anthropic tool use, browser-use, Stagehand, Playwright and Puppeteer.
- `/llms.txt` and `/llms-full.txt` on every server, and
  [docs/agents/SETUP.md](https://github.com/afterfault/openbase/blob/main/docs/agents/SETUP.md)
  for agents that set OpenBase up themselves.
- `openbase term` streams a live session into a terminal (kitty, iTerm2,
  sixel or truecolor) and sends it your mouse and keyboard.
- `openbase tunnel PORT` makes a local dev server reachable from a session.

### Platform APIs

- Fetch (any page as markdown, with or without a browser), Search, Functions
  (your automation code run next to the browser), webhooks and secrets.
- Contexts, uploads, downloads, extensions, CA certificates, proxies (per
  session or a pool), navigation policies and an egress proxy per session.

### Runtimes

- Docker on one machine, Kubernetes (operator, Helm chart, warm pools,
  autoscaling, replicas, optional gVisor), or your own Modal account.
- On Docker, a session with `idleTimeoutSec` is frozen while no client uses it
  and resumes on the next connection. A sandbox watchdog and a usage ledger per
  project.

### License

- The server and CLI are AGPL-3.0. The examples and the Functions SDK are
  Apache-2.0. A commercial license is available; see
  [docs/licensing.md](https://github.com/afterfault/openbase/blob/main/docs/licensing.md).

### Release files

- CLI archives for macOS, Linux and Windows (amd64, arm64), each with
  `LICENSE`, `NOTICE` and `THIRD_PARTY_NOTICES`; `install.sh`; the
  Docker Compose bundle; the Helm chart; the operator manifests, CRDs and
  admission policy; one `SHA256SUMS` over all of them.
- Images on GHCR, tagged `v0.1.0`: `ghcr.io/afterfault/openbase`,
  `ghcr.io/afterfault/openbase-browser` and
  `ghcr.io/afterfault/openbase-functions`. `images.txt` lists each one with its
  digest.

### Known limits

- The images are built for linux/amd64 only in this release.
- The browser is Debian 13's Chromium 156.0.8078.108, which receives Debian's
  security updates.