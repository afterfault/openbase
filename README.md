<div align="center">

# OpenBase

**Browser infrastructure for AI agents and the apps built on them.**

Every agent gets its own real Chromium, on your machines or in your cloud.
People watch it live, take over and hand it back, inside your own app, and
every run leaves proof.

[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-2448c8)](docs/licensing.md)
[![MCP server](https://img.shields.io/badge/MCP-server-2448c8)](docs/mcp.md)
[![Self-hosted: Docker or Kubernetes](https://img.shields.io/badge/self--hosted-Docker%20%7C%20Kubernetes-2448c8)](docs/choosing-a-runtime.md)
[![Early preview: v0.2.0](https://img.shields.io/badge/early%20preview-v0.2.0-2448c8)](#early-preview)

[Start in 15 seconds](#start-in-15-seconds) · [Why OpenBase](#why-openbase) · [Quickstart](#quickstart) · [Embed it](#put-the-browser-in-your-app) · [Use it from your agent](#use-it-from-your-agent) · [Docs](#docs) · [Self-hosting](#self-hosting)

</div>

<a href="docs/media/demos/hero.mp4"><img src="docs/media/demos/hero.gif" width="100%" alt="An agent app built on OpenBase. Four agents each drive their own live Chromium session on a real site, all four embedded in the app. One reaches a sign-in; a person takes control in the embedded view, signs in and gives the browser back; the agent finishes and the run's steps and page snapshots appear beside it."></a>

<sub>An agent app built on OpenBase, recorded on a live stack and played at 1.25x: four agents, each in its own Chromium on a real site, embedded with <code>@afterfault/openbase-embed</code>. One needs a sign-in; a person takes control, signs in and hands the browser back, and the run's steps appear. The agents are scripted (no model); the app is <a href="scripts/demos/fleet">scripts/demos/fleet</a>. <a href="docs/media/demos/hero.mp4">MP4</a></sub>

<a id="try-it-in-claude-code"></a>

## Start in 15 seconds

### Step 1: Try it now (zero Docker, zero server, zero API key)

Install the CLI with Homebrew, `npx`/`npm`, or the checksum-verified installer:

```sh
# macOS and Linux (Homebrew)
brew install afterfault/tap/openbase

# Or run directly with Node / npm (downloads & SHA-256 verifies the binary)
npx @afterfault/openbase connect claude-code --local
# npm install -g @afterfault/openbase

# Or standalone installer (macOS / Linux, SHA-256 verified, no sudo)
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
```

```powershell
# Windows (PowerShell, SHA-256 verified, no admin rights)
irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex
```

Connect your agent in [local mode](docs/local-mode.md) — it uses the Chrome, Chromium or Edge already on your machine, reaches `localhost:3000` directly, and needs no Docker or key:

```sh
openbase connect claude-code --local    # or codex, cursor, gemini-cli, vscode, zed, ...
openbase connect --check claude-code
```

Or drive a local browser directly from your shell (`openbase b goto localhost:3000`, `openbase b snapshot -i`), or install the [Claude Code plugin](docs/claude-code.md) for skills and a live browser pane beside the chat (`/plugin marketplace add afterfault/openbase` then `/plugin install openbase@openbase`).

### Step 2: Scale up to full browser infrastructure (Docker / Kubernetes)

When you need isolated Chromium sandboxes, **57 ms warm pools**, parallel cloud agents, **`@afterfault/openbase-embed`** live view and human takeover inside your own product, saved encrypted logins, Browserbase-compatible APIs, or CI **`openbase verify`** on pull requests:

```sh
openbase up                             # starts control plane, Postgres, warm Chromium pool and dashboard
openbase demo                           # end-to-end session check (no internet or account)
openbase connect claude-code            # point your agent at the full stack (or use REST / CDP / SDKs)
```

For production clusters, deploy the [Helm chart](docs/kubernetes.md#helm-chart) or Kubernetes operator with optional gVisor isolation.

## What you get

- **A real browser per agent.** Each session is its own Chromium in its own
  container or Pod, ready in 57 ms from a warm pool or about 1 s cold
  ([benchmarks](docs/benchmarks.md#warm-claim-at-core-sprint-2)). Drive it
  over MCP, CDP (Playwright, Puppeteer) or the Browserbase-compatible API.
- **Watch it, take over, hand it back.** Every session has a live view. A
  person can take control mid-task; the agent waits, then carries on from
  where they left the page ([live view](docs/observability.md#live-view),
  [control](docs/embed.md#control)).
- **Put the browser in your own app.** `@afterfault/openbase-embed` adds the live screen,
  the agent's cursor and steps, and a Take control button to any page, with
  scoped tokens so the page never sees your API key ([embed](docs/embed.md)).
- **Proof of every run.** Every tool call is saved as a step with a snapshot of
  the page. Sessions keep their recording (with MP4 downloads), console and
  network logs, and approved actions get a signed receipt
  ([observability](docs/observability.md), [receipts](docs/receipts.md)).
- **Sessions that recover on their own.** A browser that fails to start gets a
  fresh sandbox, idle sessions sleep and wake on the next call, logins are
  saved every second, and an MCP client carries on when a server replica dies
  ([architecture](docs/ARCHITECTURE.md)).

## Why OpenBase

Today, teams running browser agents hit one of two walls:

1. **What agents have right now (local drivers & lightweight engines):** Tools like Playwright MCP or `agent-browser` drive a single host Chromium on your laptop (or experimental non-Chromium engines that break on real SPAs, OAuth and cross-origin iframes). That breaks down the moment agents run in parallel, in cloud sandboxes, for hours, or for end users who need to watch and take over.
2. **Hosted browser APIs & bare container farms:** Cloud browser services give you a remote Chromium over CDP, and stop there — leaving you to build page verdicts, site memory, human takeover, embeddable UI, safe-action approvals, home-exit networking, recovery and PR proof yourself, while sending sessions and logins through someone else's cloud.

OpenBase is **the browser infrastructure layer** that works from zero-Docker local mode up to Kubernetes fleets on your own machines, with the agent control layer built in:

| What agents & apps need | Local drivers (Playwright MCP, agent-browser) | Hosted browser APIs | OpenBase |
|---|---|---|---|
| **Isolation & scale** | One Chromium on the host, shared by whatever runs there | Remote Chromium in a vendor's cloud | Zero-Docker `--local` on a laptop, or 1 hardened Chromium container/Pod per session on your infra (**57 ms warm pool**) |
| **Real web compatibility** | Real host browser (or partial non-Chromium engines) | Real Chromium | Real Chromium with out-of-process iframe support, full Web APIs, audio/camera and stealth |
| **Human in the loop & embed** | Someone sitting at that laptop | External debug URL | Live view, Take control / Hand back, handoff links, and **`@afterfault/openbase-embed`** (~8.5 KB) inside your own app |
| **Agent intelligence layer** | Raw page dumps; crashes or 404s derail the run | Raw CDP socket; you build the rest | Automatic load verdicts (ok / bot check / auth wall / rate limit), closest-ref recovery, site memory, compact diffs |
| **Survival & continuity** | A crashed tab or host kills the run | Limited session persistence | Failed sandboxes replaced, OOM tabs reload in place, logins checkpointed every second, idle sleep/wake, live failover |
| **Trust & proof** | The agent's own word | Session video only | Step-by-step snapshots, MP4 recordings, safe-action holds with signed receipts, CI `openbase verify` on PRs |
| **Access to real sites & localhost** | Works on localhost; data-centre bots blocked elsewhere | Data-centre or paid vendor proxies | `openbase tunnel` reaches your localhost from cloud sessions; stealth + home exit loads 26/30 real retail/airline/bank sites ([benchmarks](docs/benchmarks.md#real-sites)) |
| **Compatibility & lock-in** | MCP or Playwright only | Proprietary cloud; vendor pricing | Self-hosted (Docker / K8s) with MCP, raw CDP, Playwright, Puppeteer, Stagehand, and **Browserbase-compatible API** |

### Building an agentic development environment

An ADE runs many coding agents side by side, each on its own branch, and
every one of them needs to open the app it is changing and show you the
result. OpenBase gives each agent its own browser and each branch its own dev
server through a tunnel, so agents never share a tab or a login. Your ADE
embeds the live view with `@afterfault/openbase-embed`, so people watch agents work and
take control from inside your product. `check_page`, `visual_compare` and
`openbase verify` turn "I think it works" into screenshots, recordings and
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

## Early preview

v0.2.0 is an early preview. Ready to build on: sessions over the REST API and
CDP, the Browserbase-compatible API, the MCP server and its tools,
`openbase up`, and the Docker Compose and Helm installs. May still change
before 1.0: the embed package and its activity events (versioned, `v: 1`),
connected accounts, Functions, the dashboard, the receipt format (version 0)
and everything marked experimental, such as live fork. Changes are listed in
the [changelog](CHANGELOG.md).

## Quickstart

### Zero-Docker local mode (fastest way to start)

```sh
# 1. Install (Homebrew, npm/npx, or checksum-verified shell script)
brew install afterfault/tap/openbase
# or: npm install -g @afterfault/openbase   (or run directly via: npx @afterfault/openbase ...)
# or: curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh

# 2. Connect your coding agent with no server and no Docker
openbase connect claude-code --local   # or codex, cursor, gemini-cli, vscode, zed, ...
openbase connect --check claude-code
```

### Full self-hosted stack (Docker / warm pools / dashboard / SDKs)

Needs Docker (Docker Desktop, OrbStack or colima on macOS; Docker Engine with
Compose v2 on Linux, which `curl -fsSL https://get.docker.com | sh` installs on
Ubuntu and Debian):

```sh
# 1. Start OpenBase; prints the API URL, an API key and the dashboard address
openbase up

# 2. Watch a browser session act the way an agent does
openbase demo

# 3. Point your coding agent at the stack (or use Playwright, Puppeteer, or Browserbase SDKs)
openbase connect claude-code
openbase connect --check claude-code
```

In Claude Code, the [OpenBase plugin](docs/claude-code.md) adds the same tools
plus skills that check UI changes in a browser, test flows and record proof for
pull requests, a live pane of the browser beside the chat (`/openbase view`),
and a status line. Install it instead of `openbase connect claude-code`:

```text
/plugin marketplace add afterfault/openbase
/plugin install openbase@openbase
```

`openbase demo` prints each step with the time it took:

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

The demo page is served by the CLI itself, so it needs no internet and no
account. Open the dashboard address that `openbase up` printed to watch
sessions live. `openbase down` stops everything and keeps the data.

On a clean Ubuntu 24.04 machine these steps took 0.7 s to install, 21 s for
`openbase up` and 2.2 s for `openbase demo`, with the images already
downloaded ([transcript](docs/demo/quickstart.txt)); a first run also downloads
the images. Windows binaries are on the
[releases page](https://github.com/afterfault/openbase/releases). The full
walkthrough, with SDK snippets, is [docs/quickstart.md](docs/quickstart.md).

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

The element shows the live screen, the agent's cursor and steps, and Take
control / Give back; while a person holds control, the agent's actions return
`human_in_control` and `wait_for_human` waits for the browser to come back.
There is a React wrapper and a headless client too, about 8.5 KB gzipped.
[docs/embed.md](docs/embed.md) has the 10-minute path, the event stream and
connected accounts; [examples/embed-ade](examples/embed-ade) puts it all in one
page.

## Use it from your agent

`openbase connect CLIENT` adds OpenBase to your tool's MCP config, keeping
every other setting, and `--check` proves it works by starting the server the
way the tool would and opening a session.

| Tool | Command |
|---|---|
| Claude Code | `openbase connect claude-code`, or the [plugin](docs/mcp.md#claude-code-plugin), which adds a skill |
| Codex, Cursor, Gemini CLI, Antigravity, Windsurf | `openbase connect codex` (or `cursor`, `gemini-cli`, `antigravity`, `windsurf`) |
| VS Code (Copilot), Cline, Roo Code, Zed | `openbase connect vscode` (or `cline`, `roo`, `zed`) |
| Any other MCP client | `openbase connect --print generic`, or Streamable HTTP at `/mcp` |

Then ask your agent for something that needs a browser, for example: "Open
localhost:3000, sign up with a test email and tell me what breaks." The tools
cover sessions, reading pages, acting on them, checking, proving, handing off
to a person, tunnels and safe actions; [docs/mcp.md](docs/mcp.md#tools) lists
every one.

To reach a dev server on your machine from a session, run
`openbase tunnel 3000` next to it; the agent attaches the tunnel and opens
`http://localhost:3000`.

Agents can also set OpenBase up by themselves:
[docs/agents/SETUP.md](docs/agents/SETUP.md) has exact commands with the output
each prints and a table of real error messages, and every OpenBase server
serves `/llms.txt` and `/llms-full.txt` (also in [docs/llms/](docs/llms/)).

## What agents can do with it

Give your coding agent (Claude Code, Codex, Cursor or any MCP client) a real
browser. It can open your app, click through it, find what is broken and show
you proof, while you watch the same browser live.

- **Test what it builds.** `check_page` loads a page at mobile, tablet and
  desktop sizes and reports failed requests, console errors, contrast and
  overflow, with a screenshot of each. `visual_compare` catches layout changes
  against a saved baseline ([MCP tools](docs/mcp.md#tools)).
- **Drive it from the shell.** `openbase b goto localhost:3000`, `openbase b snapshot -i`, `openbase b click @e3`:
  short commands that drive a browser on your own machine, each agent in its
  own context, about 40 ms per warm command ([browse commands](docs/cli-browse.md)).
- **Reach your localhost.** `openbase tunnel 3000` lets a session open your dev
  server at `http://localhost:3000`, with hot reload
  ([tunnels](docs/mcp.md#testing-a-local-dev-server)).
- **Watch, and take over.** The dashboard shows every session live. Click or
  type in the page to take over; watching never keeps a session running
  ([live view](docs/observability.md#live-view)).
- **Hand off to a person.** At a step the agent must not do, such as a sign-in
  or a CAPTCHA, it sends a link. A person finishes the step, presses Done, and
  the agent carries on in the same browser ([handoff](docs/mcp.md#human-handoff)).
- **Sign in once.** `openbase login URL` opens a live view; you sign in and the
  profile is saved, encrypted, for later sessions
  ([saved logins](docs/quickstart.md#3-sign-in-to-a-site-once)).
- **Look like your own browser.** Stealth sessions present as Chrome on
  Windows, with Chrome's own brands, a desktop screen, your login, locale and
  time zone, and no automation flags; a home exit gives them your address.
  When a page still shows a CAPTCHA, the agent is told and hands that step to
  you ([stealth](docs/stealth.md)).
- **Keep a record.** Sessions keep console, network and CDP logs and
  recordings with MP4 downloads. `record_flow` makes a captioned MP4 and GIF of
  a flow, and every MCP tool call is saved as a step of a run
  ([observability](docs/observability.md)).
- **Prove a pull request works.** `openbase verify` runs a short YAML check in a
  real session and writes screenshots, video, timings, errors and a claims
  file. The GitHub Action posts them on the pull request ([verify](docs/verify.md)).
- **Stop before anything irreversible.** Safe-action mode holds a request that
  would buy, send or delete until a person or a policy approves it, and a
  signed receipt records what was approved
  ([safe actions](docs/safe-actions.md), [receipts](docs/receipts.md)).
- **Browse from home.** A home exit sends a server's sessions out through your
  own laptop or home connection, so sites see that address
  ([home exit](docs/home-exit.md)).
- **Hear and speak.** Audio sessions have a virtual speaker and microphone:
  stream what pages play as raw PCM, or send audio into the microphone so a
  web call or voice app hears the agent ([audio](docs/audio.md)). A virtual
  camera shows an image, a looping video or frames you push, and pages get
  the camera and microphone without prompts ([camera](docs/camera.md)).
- **Say who the agent is.** Sessions can sign their requests with Web Bot Auth,
  so sites and CDNs such as Cloudflare can check which agent is visiting
  ([Web Bot Auth](docs/web-bot-auth.md)).
- **Run it on your own machines.** One command on a laptop, Docker Compose on a
  server, or the Helm chart on Kubernetes. Sessions, logins and recordings stay
  in your Postgres and storage ([self-hosting](#self-hosting)).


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

## Docs

| Topic | Read |
|---|---|
| **Start** | [Quickstart](docs/quickstart.md) · [Setup for agents](docs/agents/SETUP.md) · [Demos](docs/demos.md) · [Demo boot log](docs/demo/README.md) |
| **Coding agents** | [MCP server and tools](docs/mcp.md) · [Browse commands](docs/cli-browse.md) · [Claude Code plugin](docs/claude-code.md) · [Verify a pull request](docs/verify.md) · [Terminal client](docs/terminal.md) |
| **Agent apps** | [Embed a live browser](docs/embed.md) · [Embed example](examples/embed-ade) · [Connected accounts](docs/embed.md#connected-accounts) |
| **Logins and people** | [Saved logins](docs/quickstart.md#3-sign-in-to-a-site-once) · [Stealth](docs/stealth.md) · [Safe actions](docs/safe-actions.md) · [Receipts](docs/receipts.md) · [Web Bot Auth](docs/web-bot-auth.md) · [Audio](docs/audio.md) · [Camera](docs/camera.md) |
| **Network** | [Home exit](docs/home-exit.md) · [Navigation policies](docs/navigation-policies.md) · [Deterministic runs](docs/deterministic-runs.md) |
| **APIs** | [Compatibility](docs/compatibility.md) · [Fetch](docs/fetch.md) · [Search](docs/search.md) · [Functions](docs/functions.md) · [Webhooks](docs/webhooks.md) · [Admin API](docs/admin-api.md) |
| **Running it** | [Choosing a runtime](docs/choosing-a-runtime.md) · [Kubernetes](docs/kubernetes.md) · [Modal](docs/runtimes/modal.md) · [Configuration](docs/configuration.md) · [Browser image](docs/browser-image.md) |
| **Operating it** | [Observability](docs/observability.md) · [OpenTelemetry](docs/telemetry.md) · [Sandbox debugging](docs/sandbox-debugging.md) · [Benchmarks](docs/benchmarks.md) · [Agent task suite](docs/tasks.md) |
| **Security** | [Security model](docs/security-model.md) · [Privacy](docs/privacy.md) · [Encryption at rest](docs/encryption-at-rest.md) |
| **Project** | [Architecture](docs/ARCHITECTURE.md) · [Guardrails](docs/guardrails.md) · [Licensing](docs/licensing.md) · [v0.3.0 notes](docs/releases/v0.3.0.md) · [Changelog](CHANGELOG.md) |

## How it works

```text
 coding agent, SDK, Playwright          you, in a web browser
           │  MCP · REST · CDP          │  dashboard · live view
           ▼                            ▼
┌──────────────────────────────────────────────────────┐
│ control plane: REST API, CDP gateway, MCP, live view │──▶ Postgres, blob storage
└───────────────────────────┬──────────────────────────┘
                            │  one sandbox per session
  ┌──────────────────┐ ┌──────────────────┐ ┌──────────────────┐
  │ agent + Chromium │ │ agent + Chromium │ │ agent + Chromium │  container or Pod
  └──────────────────┘ └──────────────────┘ └──────────────────┘
```

A stateless control plane serves the REST API, MCP, the live view and a CDP
WebSocket gateway. Each session runs in its own sandbox, where a small agent
supervises Chromium and passes authenticated CDP traffic to it. Postgres is the
system of record; blob storage holds contexts, files and recordings.
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) covers the session lifecycle,
isolation and the failure model.

## Self-hosting

| Where | How |
|---|---|
| Your laptop or one server | `openbase up` (Docker Compose underneath), or the [compose bundle](docs/quickstart.md#run-with-docker-compose-directly) on its own |
| Kubernetes | The [Helm chart](docs/kubernetes.md#helm-chart) (`deploy/helm/openbase`) or the [operator](docs/kubernetes.md#operator), with optional [gVisor](docs/kubernetes.md#gvisor) |
| Any cloud | Either of the above on AWS, GCP, Azure or bare metal; [choosing a runtime](docs/choosing-a-runtime.md) compares them |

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
| Claude Code, Codex, Cursor, Gemini CLI, Antigravity, Windsurf, VS Code (Copilot), Cline, Roo Code, Zed | `openbase connect CLIENT` adds the MCP server to the tool's config |
| Any other MCP client | MCP over stdio (`openbase mcp`) or Streamable HTTP (`/mcp`) |
| LangGraph, CrewAI, OpenAI Agents SDK, Anthropic tool use, browser-use, Stagehand | [examples/](examples/README.md), run in CI with no model key |
| Playwright, Puppeteer, raw CDP | the session's CDP WebSocket URL |
| Browserbase API and SDKs (Node, Python) | change the base URL; checked by a [conformance suite](conformance/README.md) |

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

The server and the `openbase` CLI are licensed under the
[AGPL-3.0](LICENSE-AGPL-3.0). The examples and the Functions SDK are licensed
under [Apache-2.0](LICENSE-APACHE-2.0). A [commercial license](COMMERCIAL-LICENSE.md)
is available for organizations that want to use or offer OpenBase without the
AGPL's obligations. [LICENSE](LICENSE) maps every directory to its license and
[docs/licensing.md](docs/licensing.md) explains which one you need.
Contributions are accepted under the [CLA](CLA.md).

OpenBase is an independent project by [Afterfault](https://github.com/afterfault)
and is not affiliated with Browserbase, Inc. "Browserbase" and "Stagehand" are
trademarks of their owner.
