<div align="center">

# OpenBase

**Browser infrastructure for AI agents and the apps built on them.**

Every agent gets its own real Chromium — zero-Docker on your laptop or isolated in Docker and Kubernetes.<br>
Watch live, take over and hand back inside your own app, and prove every run worked.

[![Release: v0.3.0](https://img.shields.io/badge/release-v0.3.0-2448c8)](docs/releases/v0.3.0.md)
[![License: AGPL-3.0 + Apache-2.0 SDKs](https://img.shields.io/badge/license-AGPL--3.0%20%7C%20Apache--2.0%20SDKs-2448c8)](#license)
[![Self-hosted: Local · Docker · Kubernetes](https://img.shields.io/badge/run-Local%20%C2%B7%20Docker%20%C2%B7%20Kubernetes-2448c8)](docs/choosing-a-runtime.md)
[![Protocol: MCP · CDP · Browserbase API](https://img.shields.io/badge/speaks-MCP%20%C2%B7%20CDP%20%C2%B7%20Browserbase%20API-2448c8)](docs/compatibility.md)

[Why OpenBase](#why-openbase) · [Quickstart](#quickstart) · [Architecture](#architecture) · [Platform](#platform) · [Embed](#put-the-browser-in-your-app) · [Compatibility](#works-with-what-you-already-use) · [Docs](#docs)

</div>

<p align="center">
  <strong>57 ms</strong> warm Chromium start &nbsp;·&nbsp;
  <strong>225 MiB</strong> per isolated session &nbsp;·&nbsp;
  <strong>26 / 30</strong> real retail, bank &amp; airline sites loaded &nbsp;·&nbsp;
  <strong>1-line</strong> Browserbase SDK drop-in
</p>

<a href="docs/media/demos/hero.mp4"><img src="docs/media/demos/hero.gif" width="100%" alt="An agent app built on OpenBase. Four agents each drive their own live Chromium session on a real site, all four embedded in the app. One reaches a sign-in; a person takes control in the embedded view, signs in and gives the browser back; the agent finishes and the run's steps and page snapshots appear beside it."></a>

<sub>Four agents, each in its own isolated Chromium on a real site, embedded inside an app with <code>@afterfault/openbase-embed</code>. One hits a sign-in; a person takes control, signs in and hands it back, and the agent finishes with step-by-step snapshots. Recorded live at 1.25x (scripted agents, no model; source in <a href="scripts/demos/fleet">scripts/demos/fleet</a> · <a href="docs/media/demos/hero.mp4">MP4</a>).</sub>

---

## Why OpenBase

Teams putting agents on the web hit one of two walls today:

1. **What agents have right now (local drivers & toy engines):** Playwright MCP and `agent-browser` drive a single browser on your host — and lightweight non-Chromium engines break on real SPAs, OAuth and cross-origin iframes. They fall apart the moment agents run in parallel, in cloud sandboxes, for hours, or for real users who need to watch and take over.
2. **Hosted browser APIs & bare container farms:** Cloud browser vendors hand you a remote CDP socket in someone else's cloud and stop there — leaving you to build load verdicts, recovery, site memory, human takeover, embeddable UI, safe-action approvals, home-exit networking and proof yourself, while routing your logins through a third party.

**OpenBase is the full browser infrastructure layer you own** — zero-Docker on a laptop, identical APIs at Kubernetes scale, with the agent control plane built in:

| What production agents & apps need | Local drivers (Playwright MCP, agent-browser) | Hosted browser APIs | OpenBase |
|---|---|---|---|
| **Isolation & scale** | One shared Chromium on the host | Remote Chromium in vendor cloud | Zero-Docker `--local` on a laptop, or 1 hardened Chromium container/Pod per session (**57 ms warm pool**) |
| **Real web compatibility** | Host browser (or partial non-Chromium engines) | Real Chromium | Real Chromium with out-of-process iframes, full Web APIs, virtual audio/camera and stealth |
| **Human-in-the-loop & embed** | Someone sitting at that machine | External debug URL | Live view, Take control / Hand back, handoff links, and **`@afterfault/openbase-embed`** (~8.5 KB, Apache-2.0) |
| **Agent control layer** | Raw DOM dumps; 404s or stale refs stall the run | Raw CDP socket; you build the rest | Load verdicts (ok / bot check / auth wall / rate limit), closest-ref recovery, site memory, compact diffs |
| **Continuity & self-healing** | Crashed tab or host kills the run | Limited session recovery | Failed sandboxes replaced, OOM tabs reload in place, logins checkpointed every 1 s, idle sleep/wake, failover |
| **Trust, approvals & proof** | The agent's own word | Session video only | Step snapshots, MP4 recordings, safe-action holds with signed receipts, CI `openbase verify` on PRs |
| **Real sites & localhost** | Works on localhost; data-centre bots blocked | Paid vendor proxies | `openbase tunnel` reaches localhost from cloud sessions; stealth + home exit loads **26/30** live sites ([benchmarks](docs/benchmarks.md#real-sites)) |
| **Protocols & lock-in** | MCP or Playwright only | Proprietary cloud & per-minute lock-in | Self-hosted (Docker / K8s) speaking **MCP**, **CDP**, **Playwright**, **Puppeteer**, **Stagehand** and **Browserbase API** |

---

## Quickstart

### Step 1: Try it in 15 seconds (zero Docker, zero server, zero API key)

Install via Homebrew, `npx`/`npm`, or the SHA-256-verified installer:

```sh
# macOS and Linux (Homebrew)
brew install afterfault/tap/openbase

# Node / npm — run directly or install globally (zero runtime dependencies, SHA-256 verified)
npx @afterfault/openbase connect claude-code --local
# npm install -g @afterfault/openbase

# Standalone installer (macOS / Linux, SHA-256 verified, no sudo)
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
```

```powershell
# Windows (PowerShell, SHA-256 verified, no admin rights)
irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex
```

Connect your agent in [local mode](docs/local-mode.md) — uses Chrome, Chromium or Edge already on your machine and reaches `localhost:3000` with no Docker and no key:

```sh
openbase connect claude-code --local   # or codex, cursor, gemini-cli, vscode, zed, ...
openbase connect --check claude-code
```

Or drive a local browser straight from the shell (`openbase b goto localhost:3000`, `openbase b snapshot -i`), or use the [Claude Code plugin](docs/claude-code.md) for skills and an in-chat live pane (`/plugin marketplace add afterfault/openbase` then `/plugin install openbase@openbase`).

### Step 2: Scale up to full browser infrastructure (Docker / Kubernetes)

When you need isolated Chromium sandboxes, **57 ms warm pools**, parallel cloud agents, **`@afterfault/openbase-embed`** live view + human takeover, saved encrypted logins, Browserbase-compatible APIs, or CI **`openbase verify`**:

```sh
openbase up                            # starts control plane, Postgres, warm Chromium pool and dashboard
openbase demo                          # end-to-end session check (no internet or account needed)
openbase connect claude-code           # point your agent at the stack (no --local)
```

Already using the Browserbase SDK? Point `baseURL` at OpenBase — zero code rewrite:

```ts
import Browserbase from "@browserbasehq/sdk";
import { chromium } from "playwright-core";

const bb = new Browserbase({ apiKey: process.env.OPENBASE_API_KEY, baseURL: "http://127.0.0.1:8080" });
const session = await bb.sessions.create();
const browser = await chromium.connectOverCDP(session.connectUrl);
```

For production clusters, deploy the [Helm chart](docs/kubernetes.md#helm-chart) or Kubernetes operator (with optional gVisor isolation):

```sh
helm install ob deploy/helm/openbase -n openbase --create-namespace \
  --set controlPlane.publicURL=https://browsers.example.com \
  --set ingress.enabled=true --set ingress.host=browsers.example.com
```

<details>
<summary>See <code>openbase demo</code> output (3.00 s end-to-end, no internet or account)</summary>

```text
$ openbase demo
[  OK  ] Reached OpenBase at http://127.0.0.1:18471 (ready) (3.5 ms)
[  OK  ] Started browser session 0671fe7a-6cf5-4259-b21c-756cea692ff1 (1.29 s)
[  OK  ] Connected to Chrome/156.0.8078.108 over CDP (11 ms)
[  OK  ] Opened http://openbase-demo.test/, a form page this CLI serves over CDP (351 ms)
[  OK  ] Typed into 2 fields and clicked Send; the form was posted (540 ms)
[  OK  ] Read the result: "Request sent for Ada Lovelace <ada@example.com>." (9.2 ms)
[  OK  ] Closed the session (status COMPLETED) (795 ms)
Browser ready in 1.31 s. All steps done in 3.00 s.
```

Full walkthrough with Python, Puppeteer, Stagehand and Docker Compose: [docs/quickstart.md](docs/quickstart.md).
Agents can also set OpenBase up autonomously using [docs/agents/SETUP.md](docs/agents/SETUP.md) or `/llms-full.txt` ([docs/llms/](docs/llms/)).

</details>

---

## Architecture

One control plane scales from a single laptop daemon to multi-node Kubernetes clusters — the protocol, tools and recovery model never change:

```text
  Coding agents · ADEs · Browserbase SDKs · Playwright · Puppeteer · Shell CLI
                            │  MCP · REST · CDP · SSE
                            ▼
 ┌───────────────────────────────────────────────────────────────────────────┐
 │  OpenBase Control Plane  (stateless Go binary · Postgres · blob storage)  │
 │  sessions · CDP gateway · verdicts · site memory · handoff · receipts     │
 └──────────────────┬───────────────────────────────────────┬────────────────┘
                    │ zero-Docker (--local)                 │ Docker / K8s / gVisor (openbase up / Helm)
          ┌─────────▼──────────┐                  ┌─────────▼──────────┐  ┌──────────────────┐
          │ Local Chromium     │                  │ Agent + Chromium   │  │ Agent + Chromium │  × N
          │ isolated contexts  │                  │ 57 ms warm · 225MB │  │ hardened sandbox │
          └────────────────────┘                  └────────────────────┘  └──────────────────┘
```

Measured on a shared 8-core server ([docs/benchmarks.md](docs/benchmarks.md)):
- **57 ms p50** warm-pool claim on Docker (**58 ms** on Kubernetes; **~1 s** cold start).
- **225 MiB** per complete isolated session (Chromium + display + agent; **4.56 sessions/GiB**).
- **Hardened by default:** non-root, all capabilities dropped, seccomp, read-only root, memory/CPU/PID limits, optional [gVisor](docs/kubernetes.md#gvisor).
- **Built for long-lived agents:** logins checkpointed every second, idle sleep/wake, OOM tab auto-reload, live sandbox replacement, and stateless MCP failover ([docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)).

---

## Platform

<table>
<tr>
<td width="50%" valign="top">

### 1. Isolated Browser Fleet
- **Local → Docker → Kubernetes** with the same CLI and APIs ([choosing a runtime](docs/choosing-a-runtime.md))
- **Saved encrypted logins** via `openbase login URL` — checkpointed every 1 s, reusable across sessions ([saved logins](docs/quickstart.md#3-sign-in-to-a-site-once))
- **Live session fork** (experimental) to branch a logged-in session into parallel workers ([architecture](docs/ARCHITECTURE.md#saved-contexts-keep-list-cookie-checkpoints-writer-leases-live-fork))
- **Idle sleep & wake** so paused sessions cost near-zero RAM ([idle sleep](docs/ARCHITECTURE.md#idle-sleep-and-the-usage-ledger))

</td>
<td width="50%" valign="top">

### 2. Agent-Native Control Plane
- **Load verdicts** on every navigation: `ok`, error page, bot check, sign-in wall or rate limit with `Retry-After` handling
- **Self-recovering selectors:** misses return closest elements with refs; 404s surface known working routes from project site memory
- **Compact context:** actions return diffs, not full DOM dumps; `openbase b` shell commands run in ~40 ms warm ([cli-browse](docs/cli-browse.md))
- **Built-in extras:** `openbase tunnel` to localhost, [Fetch](docs/fetch.md), [Search](docs/search.md), [Functions](docs/functions.md), [webhooks](docs/webhooks.md) and a [test inbox](docs/mcp.md#test-inbox)

</td>
</tr>
<tr>
<td width="50%" valign="top">

### 3. Human-in-the-Loop & Embed
- **`@afterfault/openbase-embed`** (~8.5 KB gzipped, Apache-2.0): `<openbase-browser>`, React wrapper and headless client with scoped tokens ([embed](docs/embed.md))
- **Take control / Give back:** agent receives `human_in_control` and resumes cleanly via `wait_for_human`
- **Handoff links** for sign-ins, 2FA and CAPTCHAs ([handoff](docs/mcp.md#human-handoff))
- **Terminal browser:** `openbase term` streams live sessions with mouse & keyboard into kitty, iTerm2, Windows Terminal or tmux ([terminal](docs/terminal.md))

</td>
<td width="50%" valign="top">

### 4. Stealth, Safety & Verifiable Proof
- **Stealth + home exit:** coherent Chrome-on-Windows fingerprint plus optional home-connection exit — **26/30** real retail, airline and bank sites load ([stealth](docs/stealth.md), [home exit](docs/home-exit.md))
- **Safe-action holds & signed receipts:** pause irreversible purchases, sends or deletes for policy/human approval ([safe actions](docs/safe-actions.md), [receipts](docs/receipts.md))
- **Proof on every run:** step snapshots, MP4 recordings, `check_page`, `visual_compare`, and GitHub PR [`openbase verify`](docs/verify.md)
- **Web Bot Auth, audio & camera:** cryptographic request signing ([Web Bot Auth](docs/web-bot-auth.md)), duplex PCM [audio](docs/audio.md), and virtual [camera](docs/camera.md)

</td>
</tr>
</table>

<table>
<tr>
<td width="50%"><a href="docs/media/demos/human-handoff.mp4"><img src="docs/media/demos/human-handoff.png" alt="A person signs in through the handoff page, then the agent continues"></a><br>
<b>Hand the browser to a person.</b> Sign in, press Done, and the agent continues in the same session. <a href="docs/media/demos/human-handoff.mp4">Watch</a></td>
<td width="50%"><img src="docs/media/demos/check-page.png" alt="check_page results at mobile, tablet and desktop"><br>
<b>One call catches layout &amp; runtime bugs.</b> <code>check_page</code> across mobile, tablet and desktop: failed requests, console errors, contrast and overflow.</td>
</tr>
<tr>
<td><a href="docs/media/demos/mcp-coding-agent.mp4"><img src="docs/media/demos/mcp-coding-agent.png" alt="A coding agent checks a local dev server through OpenBase MCP"></a><br>
<b>End-to-end verification.</b> Localhost tunnel, <code>check_page</code>, visual diff after an edit, and captioned flow recording. <a href="docs/media/demos/mcp-coding-agent.mp4">Watch</a></td>
<td><a href="docs/media/demos/terminal-wikipedia.mp4"><img src="docs/media/demos/terminal-wikipedia.png" alt="openbase term browsing Wikipedia in kitty"></a><br>
<b>A real browser in your terminal.</b> <code>openbase term</code> streams a session with full mouse and keyboard input. <a href="docs/media/demos/terminal-wikipedia.mp4">Watch</a></td>
</tr>
</table>

---

## Put the browser in your app

Embed each agent's live browser directly in an ADE, chat interface, or ops console using short-lived scoped tokens (your page never sees your API key or CDP URL):

```sh
openbase embed token SESSION_ID --control --ttl 15m --json   # or POST /v1/x/sessions/{id}/embed-tokens
```

```tsx
import { OpenBaseBrowser } from "@afterfault/openbase-embed/react";

<OpenBaseBrowser viewerUrl={links.viewerUrl} eventsUrl={links.eventsUrl} control steps theme="dark" />
```

Or drop in the framework-free web component (`<openbase-browser>`). See [docs/embed.md](docs/embed.md) and the complete [examples/embed-ade](examples/embed-ade) app.

### Built for

- **Agentic development environments (ADEs):** Give every branch agent its own isolated Chromium and localhost tunnel, embed the live view inside your IDE, and attach `check_page` + `openbase verify` proof to PRs.
- **Cloud sandboxes & autonomous fleets:** Keep heavyweight browsers out of sandboxes; attach over the network with encrypted logins, idle sleep/wake, navigation policies and home-exit routing.
- **Agent-native browsers:** Turn every browser tab into durable infrastructure — shared between humans and agents, resumable after your laptop closes, and auditable end to end.

---

## Works with what you already use

Every row is backed by automated tests in CI ([docs/compatibility.md](docs/compatibility.md)):

| Ecosystem | How it connects |
|---|---|
| **Coding agents (MCP)** | `openbase connect CLIENT` (add `--local` for zero Docker) — supports `claude-code` (or [plugin](docs/claude-code.md)), `claude-desktop`, `codex`, `cursor`, `gemini-cli`, `antigravity`, `windsurf`, `vscode`, `cline`, `roo`, `zed`, or `--print generic` / `/mcp` |
| **Agent frameworks** | [Runnable examples](examples/README.md) for LangGraph, CrewAI, OpenAI Agents SDK, Anthropic tool use, browser-use and Stagehand |
| **Browser drivers** | Playwright, Puppeteer and raw CDP over each session's WebSocket `connectUrl` |
| **Browserbase API & SDKs** | Drop-in Node & Python SDK compatibility via `baseURL`; verified by the [conformance suite](conformance/README.md) |
| **Self-hosting runtimes** | Local mode (zero Docker), Docker Compose (`openbase up`), Kubernetes ([Helm](docs/kubernetes.md#helm-chart) / [operator](docs/kubernetes.md#operator) / [gVisor](docs/kubernetes.md#gvisor)), [Modal](docs/runtimes/modal.md) |

---

## Docs

| Area | Guides |
|---|---|
| **Start** | [Quickstart](docs/quickstart.md) · [Local mode](docs/local-mode.md) · [Setup for agents](docs/agents/SETUP.md) · [Demos](docs/demos.md) · [Demo boot log](docs/demo/README.md) |
| **Coding agents** | [MCP server & tools](docs/mcp.md) · [Browse commands (`openbase b`)](docs/cli-browse.md) · [Claude Code plugin](docs/claude-code.md) · [PR verify](docs/verify.md) · [Terminal client](docs/terminal.md) |
| **Agent apps** | [Embed a live browser](docs/embed.md) · [Embed ADE example](examples/embed-ade) · [Connected accounts](docs/embed.md#connected-accounts) |
| **Logins, stealth & safety** | [Saved logins](docs/quickstart.md#3-sign-in-to-a-site-once) · [Stealth](docs/stealth.md) · [Safe actions](docs/safe-actions.md) · [Receipts](docs/receipts.md) · [Web Bot Auth](docs/web-bot-auth.md) · [Audio](docs/audio.md) · [Camera](docs/camera.md) |
| **Network & APIs** | [Home exit](docs/home-exit.md) · [Navigation policies](docs/navigation-policies.md) · [Deterministic runs](docs/deterministic-runs.md) · [Compatibility](docs/compatibility.md) · [Fetch](docs/fetch.md) · [Search](docs/search.md) · [Functions](docs/functions.md) · [Webhooks](docs/webhooks.md) · [Admin API](docs/admin-api.md) |
| **Operating & security** | [Choosing a runtime](docs/choosing-a-runtime.md) · [Kubernetes](docs/kubernetes.md) · [Configuration](docs/configuration.md) · [Observability](docs/observability.md) · [OpenTelemetry](docs/telemetry.md) · [Benchmarks](docs/benchmarks.md) · [Security model](docs/security-model.md) · [Privacy](docs/privacy.md) · [Encryption at rest](docs/encryption-at-rest.md) |
| **Project** | [Architecture](docs/ARCHITECTURE.md) · [Guardrails](docs/guardrails.md) · [Licensing](docs/licensing.md) · [v0.3.0 notes](docs/releases/v0.3.0.md) · [Changelog](CHANGELOG.md) |

---

## Contributing

```sh
make build              # control plane and agent binaries
make web                # dashboard
make image              # browser image
make test               # unit tests
make test-integration   # Postgres, Docker and Chromium
```

See [CONTRIBUTING.md](CONTRIBUTING.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), and [SECURITY.md](SECURITY.md) (for private vulnerability reports). OpenBase is in early preview (`v0.3.0`): core sessions, REST/CDP/Browserbase APIs, MCP, local mode, `openbase up`, Compose and Helm are ready to build on; experimental areas such as live fork, Functions, receipts (`v0`) and the dashboard may still evolve before `1.0`.

## License

| Component | License | What it means |
|---|---|---|
| Control plane, gateway, browser agent & CLI (`@afterfault/openbase`) | [AGPL-3.0-only](LICENSE-AGPL-3.0) | Free to run locally, in CI, and self-host internally; network-service modifications must be shared under AGPL |
| Embed SDK (`@afterfault/openbase-embed`), examples & Functions SDK | [Apache-2.0](LICENSE-APACHE-2.0) | Permissive — embed and ship directly in proprietary apps |
| Commercial license | [COMMERCIAL-LICENSE.md](COMMERCIAL-LICENSE.md) | Available for teams offering OpenBase as a hosted service or needing non-AGPL terms |

Full directory map: [LICENSE](LICENSE) and [docs/licensing.md](docs/licensing.md). Contributions require the [CLA](CLA.md).

OpenBase is an independent project by [Afterfault](https://github.com/afterfault) and is not affiliated with Browserbase, Inc. "Browserbase" and "Stagehand" are trademarks of their owner.
