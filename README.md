<div align="center">

# OpenBase

**Browser infrastructure for AI agents and the apps built on them.**

Every agent gets its own real Chromium, on your machines or in your cloud.
People watch it live, take over and hand it back, inside your own app, and
every run leaves proof.

[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-2448c8)](docs/licensing.md)
[![MCP server](https://img.shields.io/badge/MCP-server-2448c8)](docs/mcp.md)
[![Self-hosted: Local, Docker or Kubernetes](https://img.shields.io/badge/self--hosted-Local%20%7C%20Docker%20%7C%20Kubernetes-2448c8)](docs/choosing-a-runtime.md)
[![Early preview: v0.3.10](https://img.shields.io/badge/early%20preview-v0.3.10-2448c8)](#early-preview)
[![afterfault/openbase MCP server](https://glama.ai/mcp/servers/afterfault/openbase/badges/score.svg)](https://glama.ai/mcp/servers/afterfault/openbase)

[**Live demo**](https://openbase.afterfault.com/demo) · [Quickstart](#quickstart) · [What you get](#what-you-get) · [Why OpenBase](#why-openbase) · [Embed it](#put-the-browser-in-your-app) · [How it works](#how-it-works) · [Docs](#docs) · [Self-hosting](#self-hosting) · [Discussions](https://github.com/afterfault/openbase/discussions)

</div>

<a href="docs/media/demos/hero.mp4"><img src="docs/media/demos/hero.gif" width="100%" alt="An agent app built on OpenBase. Four agents each drive their own live Chromium session on a real site, all four embedded in the app. One reaches a sign-in; a person takes control in the embedded view, signs in and gives the browser back; the agent finishes and the run's steps and page snapshots appear beside it."></a>

<sub>An agent app built on OpenBase, recorded on a live stack and played at 1.25x: four agents, each in its own Chromium on a real site, embedded with <code>@afterfault/openbase-embed</code>. One needs a sign-in; a person takes control, signs in and hands the browser back, and the run's steps appear. The agents are scripted (no model); the app is <a href="scripts/demos/fleet">scripts/demos/fleet</a>. <a href="docs/media/demos/hero.mp4">MP4</a></sub>

## Quickstart

Want to see it with nothing installed? Try the [live demo](https://openbase.afterfault.com/demo) to open real Chromium sessions in your browser and watch an agent work.

### 1. Try it in 15 seconds (no Docker, no server, no key)

Install the CLI with Homebrew, `npx`/`npm`, or the checksum-verified installer:

```sh
# macOS and Linux (Homebrew)
brew install afterfault/tap/openbase

# Node: runs the release binary after checking its SHA-256 (or npm install -g @afterfault/openbase)
npx @afterfault/openbase connect claude-code --local

# macOS and Linux installer (SHA-256 checked, no sudo)
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
```

```powershell
# Windows (PowerShell, SHA-256 verified, no admin rights)
irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex
```

Connect your agent in [local mode](docs/local-mode.md): it drives the Chrome,
Chromium, Edge or Brave already on your machine (or a Playwright Chromium in
its cache), opens `localhost:3000` directly, and needs no Docker or API key:

```sh
openbase connect claude-code --local   # or codex, cursor, gemini-cli, opencode, vscode, zed, ...
openbase connect --check claude-code
```

`connect` also installs the `openbase` skill and adds a short "use OpenBase for
browser work" section to the agent's instructions file (`CLAUDE.md`,
`AGENTS.md`, `GEMINI.md`), so the agent reaches for it without being told.
`--no-skill` and `--no-rule` leave them out; `--remove` takes everything out.
The skill alone installs with `npx skills add afterfault/openbase`.

Or drive a local browser straight from the shell (`openbase b goto localhost:3000`,
`openbase b snapshot -i`). In Claude Code, the [OpenBase plugin](docs/claude-code.md)
adds skills, a status line and a live browser pane beside the chat
(`/openbase view`):

```text
/plugin marketplace add afterfault/openbase
/plugin install openbase@openbase
/reload-plugins
```

### 2. Scale up to full browser infrastructure (Docker or Kubernetes)

Run the stack when you want a Chromium per session in its own container or
Pod, warm pools that start a session in 57 ms, many agents in the cloud at
once, the live browser embedded in your product, saved encrypted logins, the
Browserbase-compatible API or `openbase verify` in CI:

```sh
openbase up                    # starts control plane, Postgres, warm Chromium pool and dashboard
openbase demo                  # runs a real session end to end (no internet or account)
openbase connect claude-code   # switch your agent from --local to the stack
```

Or keep your Browserbase code and change one line, the base URL:

```js
import Browserbase from "@browserbasehq/sdk";
import { chromium } from "playwright-core";

const bb = new Browserbase({ apiKey: process.env.OPENBASE_API_KEY, baseURL: "http://127.0.0.1:8080" });
const session = await bb.sessions.create();
const browser = await chromium.connectOverCDP(session.connectUrl);
```

<details>
<summary>See <code>openbase demo</code> output (3.00 s end to end, no internet needed)</summary>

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

The demo page is served by the CLI itself. Open the dashboard address `openbase up`
printed to watch sessions live; `openbase down` stops everything and keeps the
data. Full walkthrough with Python, Puppeteer, Stagehand and Docker Compose:
[docs/quickstart.md](docs/quickstart.md). Agents can also set OpenBase up by
themselves with [docs/agents/SETUP.md](docs/agents/SETUP.md) or `/llms-full.txt`
([docs/llms/](docs/llms/)).

</details>

## What you get

- **A real browser per agent.** Each session is its own Chromium in its own
  container or Pod, ready in 57 ms from a warm pool or about 1 s cold
  ([benchmarks](docs/benchmarks.md#warm-claim-at-core-sprint-2)). Drive it
  over MCP, CDP (Playwright, Puppeteer) or the Browserbase-compatible API.
- **Watch it, take over, hand it back.** Every session has a live view. A
  person can take control mid-task; the agent waits, then carries on from
  where they left the page ([live view](docs/observability.md#live-view),
  [control](docs/embed.md#control)).
- **Put the browser in your own app.** `@afterfault/openbase-embed` adds the live
  screen, the agent's cursor and steps, and a Take control button to any page,
  with scoped tokens so the page never sees your API key ([embed](docs/embed.md)).
- **Proof of every run.** Every tool call is saved as a step with a snapshot of
  the page. Sessions keep their recording (with MP4 downloads), console and
  network logs, and approved actions get a signed receipt
  ([observability](docs/observability.md), [receipts](docs/receipts.md)).
- **Sessions that recover on their own.** A browser that fails to start gets a
  fresh sandbox, idle sessions sleep and wake on the next call, logins are
  saved every second, and an MCP client carries on when a server replica dies
  ([architecture](docs/ARCHITECTURE.md)).

## Why OpenBase

Most agents today browse through one of two things: a local driver pointed at
one browser on the host (Playwright MCP, agent-browser, or experimental
non-Chromium engines that break on real apps, OAuth and iframes), or a hosted
browser API that hands you a remote CDP socket in someone else's cloud and
stops there.

Local drivers are fine for one agent on one laptop. Agents now run in the
cloud, many at once, for hours and for other people, and hosted CDP sockets
leave you to build verdicts, site memory, human takeover, embeddable UI, safe
actions, recovery and proof yourself. OpenBase is the browser infrastructure
layer built for that, from zero-Docker local mode up to Kubernetes on your own
machines.

| What an agent needs | A local driver (Playwright MCP, agent-browser) | Hosted browser APIs | OpenBase |
|---|---|---|---|
| Its own browser | One Chromium on the host, shared by whatever runs there | A remote Chromium in a vendor's cloud | Zero-Docker `--local` on a laptop, or a Chromium per session in its own container or Pod (57 ms warm pool) |
| To run where the agent runs | A desktop and Chromium installed next to every agent | Vendor-hosted cloud; logins leave your network | Runs on your machines or Kubernetes; agents connect over MCP or CDP, and reach localhost through `openbase tunnel` |
| A person in the loop | Someone sitting at that machine | An external debug URL | Live view, take over and hand back, handoff links, and `@afterfault/openbase-embed` inside your own app |
| To know what a page really is | A page, to interpret alone | Raw CDP; the agent interprets alone | Every load gets a verdict: ok, error page, bot check, sign-in wall or rate limit (it waits out `Retry-After` and retries) |
| To recover from wrong guesses | A failed selector or a 404 | A failed selector or a 404 | A miss names the closest elements with refs; a 404 lists the pages other agents of the project reached on that site |
| A small context | Page dumps the agent must re-read | Page dumps the agent must re-read | Actions report what changed; the `browse` profile serves 21 tools in half the tool-list size |
| To survive failures | A crashed browser ends the run | Limited session recovery | A failed sandbox is replaced, an out-of-memory tab reloads without ending the session, and MCP carries on when a replica dies |
| To be believed | The agent's own account | Session video only | Every step saved with a page snapshot, MP4 recordings, safe-action holds with signed receipts, `openbase verify` on PRs |
| To be let in | A headless default | Data-centre IPs or paid vendor proxies | [Stealth](docs/stealth.md) at no extra price: your own login, connection and a desktop Chrome identity; through a home exit, 26 of 30 large retail, airline, hotel and bank pages loaded clean ([benchmarks](docs/benchmarks.md#real-sites)) |

### Building an agentic development environment

An ADE runs many coding agents side by side, each on its own branch, and
every one of them needs to open the app it is changing and show you the
result. OpenBase gives each agent its own browser and each branch its own dev
server through a tunnel, so agents never share a tab or a login. Your ADE
embeds the live view with `@afterfault/openbase-embed`, so people watch agents
work and take control from inside your product. `check_page`, `visual_compare`
and `openbase verify` turn "I think it works" into screenshots, recordings and
receipts attached to the change. It speaks MCP and CDP, so it works with
Claude Code, Codex, Cursor, Gemini CLI and anything else that does.

### Cloud computers and sandboxed agents

A cloud sandbox has no display, no GPU and a data-centre address, and
installing a browser in every sandbox makes each one heavier and slower to
start. With OpenBase the sandbox keeps none of that: its agent connects to a
browser over the network, sessions sleep when idle and wake on the next call,
logins are saved and encrypted, and a proxy or home exit decides which address
sites see. A sandbox's own dev server is one `openbase tunnel` away.

### What a browser on this infrastructure looks like

When every tab is a session on infrastructure, a browser changes shape: any
tab can be handed to an agent and taken back, keeps working while your laptop
is closed, can be watched live by someone else, and leaves a record of what
happened in it. The browser you see becomes a thin client over sessions that
people and agents share. OpenBase is the infrastructure underneath that kind
of browser.

## Put the browser in your app

An agent app (an ADE, a chat app, an internal tool) can show each agent's
browser in its own page. Your server mints a short-lived token for the
session, and the page drops in one element:

```sh
openbase embed token SESSION_ID --control --ttl 15m --json   # or POST /v1/x/sessions/{id}/embed-tokens
```

```html
<script type="module" src="/openbase-embed.js"></script>
<openbase-browser viewer-url="..." events-url="..." control steps theme="dark"></openbase-browser>
```

Or in React with `@afterfault/openbase-embed` (Apache-2.0, ~8.5 KB gzipped,
no runtime dependencies):

```tsx
import { OpenBaseBrowser } from "@afterfault/openbase-embed/react";

<OpenBaseBrowser viewerUrl={links.viewerUrl} eventsUrl={links.eventsUrl} control steps theme="dark" />
```

The element shows the live screen, the agent's cursor and steps, and Take
control / Give back; while a person holds control, the agent's actions return
`human_in_control` and `wait_for_human` waits for the browser to come back.
[docs/embed.md](docs/embed.md) has the 10-minute path, the event stream and
connected accounts; [examples/embed-ade](examples/embed-ade) puts it all in one
page.

## What agents can do with it

- **Test what they build.** `check_page` loads a page at mobile, tablet and
  desktop sizes and reports failed requests, console errors, contrast and
  overflow, with a screenshot of each. `visual_compare` catches layout changes
  against a saved baseline ([MCP tools](docs/mcp.md#tools)).
- **Drive it from the shell.** `openbase b goto localhost:3000`, `openbase b snapshot -i`,
  `openbase b click @e3`: short commands that drive a browser on your own
  machine, each agent in its own context, about 40 ms per warm command
  ([browse commands](docs/cli-browse.md)).
- **Reach your localhost.** `openbase tunnel 3000` lets a remote session open
  your dev server at `http://localhost:3000`, with hot reload
  ([tunnels](docs/mcp.md#testing-a-local-dev-server)).
- **Watch, take over and hand off.** Click or type in the live view to take
  over, or let the agent send a handoff link for sign-ins and CAPTCHAs; when
  you press Done, the agent continues in the same browser
  ([live view](docs/observability.md#live-view), [handoff](docs/mcp.md#human-handoff)).
- **Sign in once.** `openbase login URL` opens a live view; you sign in and the
  profile is saved, encrypted, for later sessions
  ([saved logins](docs/quickstart.md#3-sign-in-to-a-site-once)).
- **Browse as your own Chrome.** Stealth sessions carry your login, locale and
  time zone in one consistent desktop Chrome identity, type and click with
  real key and pointer events, and leave through your own connection with a
  [home exit](docs/home-exit.md). When a site asks for a person, you get a
  link ([stealth](docs/stealth.md)).
- **Stop before anything irreversible.** Safe-action mode holds a request that
  would buy, send or delete until a person or a policy approves it, and a
  signed receipt records what was approved
  ([safe actions](docs/safe-actions.md), [receipts](docs/receipts.md)).
- **Prove a pull request works.** Every session keeps console, network and CDP
  logs plus MP4 recordings (`record_flow`). `openbase verify` runs a short YAML
  check in a real session and posts screenshots, video, timings and claims on
  the pull request ([verify](docs/verify.md), [observability](docs/observability.md)).
- **Hear, speak and identify.** Virtual speaker and microphone stream duplex
  PCM [audio](docs/audio.md); a virtual [camera](docs/camera.md) feeds frames
  without prompts; [Web Bot Auth](docs/web-bot-auth.md) signs requests so sites
  and CDNs can verify which agent is visiting.

<table>
<tr>
<td width="50%"><a href="docs/media/demos/human-handoff.mp4"><img src="docs/media/demos/human-handoff.png" alt="A person signs in through the handoff page, then the agent continues"></a><br>
<b>Hand the browser to a person.</b> The person signs in, presses Done, and the
agent carries on in the same session. <a href="docs/media/demos/human-handoff.mp4">Watch</a></td>
<td width="50%"><img src="docs/media/demos/check-page.png" alt="check_page results at mobile, tablet and desktop"><br>
<b>One call finds the bugs.</b> <code>check_page</code> output at three sizes:
failed requests, console errors, contrast and overflow.</td>
</tr>
<tr>
<td><a href="docs/media/demos/mcp-coding-agent.mp4"><img src="docs/media/demos/mcp-coding-agent.png" alt="A coding agent checks a local dev server through OpenBase MCP"></a><br>
<b>A full check, end to end.</b> Tunnel, <code>check_page</code>, a visual diff after
an edit, and a captioned recording of sign-up. <a href="docs/media/demos/mcp-coding-agent.mp4">Watch</a></td>
<td><a href="docs/media/demos/terminal-wikipedia.mp4"><img src="docs/media/demos/terminal-wikipedia.png" alt="openbase term browsing Wikipedia in kitty"></a><br>
<b>A real browser in your terminal.</b> <code>openbase term</code> streams a session
into kitty, iTerm2, Windows Terminal or tmux and takes mouse and keyboard.
<a href="docs/media/demos/terminal-wikipedia.mp4">Watch</a></td>
</tr>
</table>

Also included: [Fetch](docs/fetch.md) (any page as clean markdown) and
[Search](docs/search.md) with no paid keys, [Functions](docs/functions.md) (your
automation code, run next to the browser), [webhooks](docs/webhooks.md),
[navigation policies](docs/navigation-policies.md),
[deterministic runs](docs/deterministic-runs.md) and a
[test inbox](docs/mcp.md#test-inbox) for sign-up emails.

## How it works

```text
 coding agent, SDK, Playwright                you, in a web browser
           │  MCP · REST · CDP                │  dashboard · live view
           ▼                                  ▼
┌──────────────────────────────────────────────────────────┐
│ control plane: REST API, CDP gateway, MCP, live view     │──▶ Postgres, blob storage
└───────────────────┬─────────────────────────────┬────────┘
                    │ zero-Docker (--local)       │ one sandbox per session (Docker / K8s)
          ┌─────────▼────────┐          ┌─────────▼────────┐ ┌──────────────────┐
          │ local Chromium   │          │ agent + Chromium │ │ agent + Chromium │
          │ isolated context │          │ container or Pod │ │ container or Pod │
          └──────────────────┘          └──────────────────┘ └──────────────────┘
```

A stateless control plane serves the REST API, MCP, the live view and a CDP
WebSocket gateway. In server mode each session runs in its own hardened
sandbox, where a small agent supervises Chromium and passes authenticated CDP
traffic to it; in local mode the same tools drive isolated contexts on your
machine with no Docker. Postgres is the system of record; blob storage holds
contexts, files and recordings. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
covers the session lifecycle, isolation and the failure model.

## Self-hosting

| Where | How |
|---|---|
| Your laptop (zero Docker) | `openbase connect CLIENT --local`, or `openbase b` from the shell ([local mode](docs/local-mode.md)) |
| Your laptop or one server | `openbase up` (Docker Compose underneath), or the [compose bundle](docs/quickstart.md#run-with-docker-compose-directly) on its own |
| Kubernetes | The [Helm chart](docs/kubernetes.md#helm-chart) (`deploy/helm/openbase`) or the [operator](docs/kubernetes.md#operator), with optional [gVisor](docs/kubernetes.md#gvisor) |
| Any cloud | Either of the above on AWS, GCP, Azure, Modal or bare metal; [choosing a runtime](docs/choosing-a-runtime.md) compares them |

```sh
helm install ob deploy/helm/openbase -n openbase --create-namespace \
  --set controlPlane.publicURL=https://browsers.example.com \
  --set ingress.enabled=true --set ingress.host=browsers.example.com
```

Measured on a shared 8-core server ([benchmarks](docs/benchmarks.md)):

- **Fast starts.** From a warm pool a session is running in 57 ms at p50 on
  Docker and 58 ms on Kubernetes; a cold start takes about 1 s on Docker
  ([warm claim](docs/benchmarks.md#warm-claim-at-core-sprint-2),
  [Kubernetes](docs/benchmarks.md#create-latency-cold-vs-warm)).
- **Small sessions.** A whole session (Chromium, display and agent) uses about
  225 MiB on a small page, 4.56 sessions per GiB
  ([sessions per GiB](docs/benchmarks.md#sessions-per-gib)).
- **Isolated by default.** One hardened container or Pod per session: non-root,
  all capabilities dropped, seccomp, read-only root, memory, CPU and PID limits,
  optionally under gVisor
  ([isolation](docs/ARCHITECTURE.md#isolation-and-security-boundaries)).
- **Logins that survive.** Contexts save cookies, site storage and open tabs,
  checkpointed every second while a session runs. A running, logged-in session
  can be forked into new ones (experimental)
  ([saved contexts](docs/ARCHITECTURE.md#saved-contexts-keep-list-cookie-checkpoints-writer-leases-live-fork)).
- **Idle sleep.** A session with no client traffic can pause and wake on the
  next message ([idle sleep](docs/ARCHITECTURE.md#idle-sleep-and-the-usage-ledger)).

## Works with what you already use

Each row has a passing test; [docs/compatibility.md](docs/compatibility.md)
names the test for each.

| You use | How it connects |
|---|---|
| Claude Code | `openbase connect claude-code` (add `--local` for zero Docker), or the [plugin](docs/claude-code.md) |
| Codex, Cursor, Gemini CLI, Claude Desktop, Antigravity, Windsurf, VS Code (Copilot), Cline, Roo Code, Zed | `openbase connect CLIENT` (add `--local` for zero Docker); `--check` verifies the configured server |
| Any other MCP client | `openbase connect --print generic`, stdio (`openbase mcp`), or Streamable HTTP (`/mcp`) |
| LangGraph, CrewAI, OpenAI Agents SDK, Anthropic tool use, browser-use, Stagehand | [examples/](examples/README.md), run in CI with no model key |
| Playwright, Puppeteer, raw CDP | the session's CDP WebSocket URL |
| Browserbase API and SDKs (Node, Python) | change `baseURL`; checked by a [conformance suite](conformance/README.md) |

## Early preview

v0.3.10 is an early preview. Ready to build on: sessions over the REST API and
CDP, the Browserbase-compatible API, local mode, the MCP server and its tools,
`openbase up`, and the Docker Compose and Helm installs. May still change
before 1.0: `@afterfault/openbase-embed` and its activity events (versioned, `v: 1`),
connected accounts, Functions, the dashboard, the receipt format (version 0)
and everything marked experimental, such as live fork. Changes are listed in
the [changelog](CHANGELOG.md).

## Docs

| Topic | Read |
|---|---|
| **Start** | [Quickstart](docs/quickstart.md) · [Local mode](docs/local-mode.md) · [Setup for agents](docs/agents/SETUP.md) · [Demos](docs/demos.md) · [Demo boot log](docs/demo/README.md) |
| **Guides** | [All guides](docs/guides/README.md) · [T3 Code](docs/guides/t3-code.md) · [Coding agents](docs/guides/coding-agents.md) · [Your personal agent](docs/guides/personal-agent.md) · [Your agent product or ADE](docs/guides/agent-product.md) · [AgentRun](docs/guides/agentrun.md) · [A team server](docs/guides/self-hosting.md) |
| **Coding agents** | [MCP server and tools](docs/mcp.md) · [Browse commands](docs/cli-browse.md) · [Claude Code plugin](docs/claude-code.md) · [Verify a pull request](docs/verify.md) · [Terminal client](docs/terminal.md) |
| **Agent apps** | [Embed a live browser](docs/embed.md) · [Embed example](examples/embed-ade) · [Connected accounts](docs/embed.md#connected-accounts) |
| **Logins and people** | [Saved logins](docs/quickstart.md#3-sign-in-to-a-site-once) · [Stealth](docs/stealth.md) · [Safe actions](docs/safe-actions.md) · [Receipts](docs/receipts.md) · [Web Bot Auth](docs/web-bot-auth.md) · [Audio](docs/audio.md) · [Camera](docs/camera.md) |
| **Network** | [Home exit](docs/home-exit.md) · [Navigation policies](docs/navigation-policies.md) · [Deterministic runs](docs/deterministic-runs.md) |
| **APIs** | [Compatibility](docs/compatibility.md) · [Fetch](docs/fetch.md) · [Search](docs/search.md) · [Functions](docs/functions.md) · [Webhooks](docs/webhooks.md) · [Admin API](docs/admin-api.md) |
| **Running it** | [Choosing a runtime](docs/choosing-a-runtime.md) · [Kubernetes](docs/kubernetes.md) · [Modal](docs/runtimes/modal.md) · [Configuration](docs/configuration.md) · [Browser image](docs/browser-image.md) |
| **Operating it** | [Observability](docs/observability.md) · [OpenTelemetry](docs/telemetry.md) · [Sandbox debugging](docs/sandbox-debugging.md) · [Benchmarks](docs/benchmarks.md) · [Agent task suite](docs/tasks.md) |
| **Security** | [Security model](docs/security-model.md) · [Privacy](docs/privacy.md) · [Encryption at rest](docs/encryption-at-rest.md) |
| **Project** | [Architecture](docs/ARCHITECTURE.md) · [Guardrails](docs/guardrails.md) · [Licensing](docs/licensing.md) · [v0.3.10 notes](docs/releases/v0.3.10.md) · [Changelog](CHANGELOG.md) |

## Community and contact

- **Questions, ideas and what you are building:** start a thread in [GitHub Discussions](https://github.com/afterfault/openbase/discussions) or open an [issue](https://github.com/afterfault/openbase/issues).
- **Wiring OpenBase into an agent app or want hosted access:** email [yashas@afterfault.com](mailto:yashas@afterfault.com).

## Contributing

```sh
make build              # control plane and agent binaries
make web                # dashboard
make image              # browser image
make test               # unit tests
make test-integration   # Postgres, Docker and Chromium
```

Contributions are welcome: start with [CONTRIBUTING.md](CONTRIBUTING.md) and the
[code of conduct](CODE_OF_CONDUCT.md). Report security issues privately as
described in [SECURITY.md](SECURITY.md). For a security review, start with the
[security model](docs/security-model.md).

## License

The server and the `openbase` CLI (`@afterfault/openbase`) are licensed under
the [AGPL-3.0](LICENSE-AGPL-3.0). `@afterfault/openbase-embed`, the examples
and the Functions SDK are licensed under [Apache-2.0](LICENSE-APACHE-2.0). A
[commercial license](COMMERCIAL-LICENSE.md) is available for organizations that
want to use or offer OpenBase without the AGPL's obligations. [LICENSE](LICENSE)
maps every directory to its license and [docs/licensing.md](docs/licensing.md)
explains which one you need. Contributions are accepted under the [CLA](CLA.md).

OpenBase is an independent project by [Afterfault](https://github.com/afterfault)
and is not affiliated with Browserbase, Inc. "Browserbase" and "Stagehand" are
trademarks of their owner.
