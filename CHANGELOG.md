# Changelog

All notable changes to OpenBase. Each release's notes are also in
[docs/releases/](docs/releases/).

## Unreleased

### Docs and dashboard

- The README leads with what a coding agent can do with OpenBase, restores the
  feature, media, terminal and docs sections, and has a new hero recorded at
  1600 px from a scripted coding agent (`scripts/demos/hero-flow.mjs`). The
  session page header in the dashboard is one line with the status, and the
  facts sit in a single row.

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
