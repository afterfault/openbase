# OpenBase

**Browsers for agents that work inside your users' logged-in accounts. Runs on your laptop, your Kubernetes cluster or Modal.**

Support, ops, back-office and personal agents sign in to real accounts and act
for a person. There, one wrong click buys, sends or deletes. OpenBase runs each
of those sessions in its own isolated Chromium on your infrastructure, keeps
the logins safe between runs, and records what the agent did.

[![License: AGPL-3.0-only](https://img.shields.io/badge/license-AGPL--3.0--only-blue)](docs/licensing.md)
[![Examples and Functions SDK: Apache-2.0](https://img.shields.io/badge/examples%20%26%20SDK-Apache--2.0-blue)](docs/licensing.md)
[![Commercial license available](https://img.shields.io/badge/commercial%20license-available-lightgrey)](COMMERCIAL-LICENSE.md)

<a href="docs/media/demos/hero.mp4"><img src="docs/media/demos/hero.gif" width="100%" alt="An agent script creates an OpenBase session with the Browserbase SDK and shops a bookstore while the dashboard shows the browser live"></a>

<sub>An agent script (left) opens a session and works through a real bookstore;
the OpenBase dashboard (right) shows the same browser live.
[MP4](docs/media/demos/hero.mp4) · [how this was made](scripts/demos/README.md)</sub>

- **Saved logins.** `openbase login URL` opens a live view; a person signs in
  once and the cookies are saved, encrypted, as a context that later sessions
  start with. At a step the agent must not do, it hands the browser to a person
  and carries on after Done ([human handoff](docs/mcp.md#human-handoff)).
- **Session and audit logs.** Console, network and CDP logs, session
  recordings with MP4 downloads, and for MCP agents every tool call as a step
  with redacted input, output, timing and a screenshot
  ([observability](docs/observability.md)).
- **Safe-action mode** (coming): stop the agent before it buys, sends or
  deletes, and ask a person first.
- **Web Bot Auth.** Agents sign their requests, so sites and CDNs such as
  Cloudflare can verify which agent is visiting
  ([web-bot-auth](docs/web-bot-auth.md)).
- **Runs where you choose.** Your laptop or one machine with Docker, your
  Kubernetes cluster, or your own Modal account; sessions, contexts and
  recordings stay in your Postgres and storage.
  One sandbox per session: hardened containers or Pods, optionally under gVisor.

OpenBase identifies agents honestly. It does **not** do fingerprint spoofing,
CAPTCHA solving or bot evasion; it supports your own proxies
(`proxies` on a session, or a pool for the whole server).

> **Status: pre-release.** OpenBase is under active development and not ready
> for production use. [spec/COVERAGE.md](spec/COVERAGE.md) tracks what works
> today; everything else is planned.

## Works with everything you already use

Each of these has a passing test; the full list, with the test for each row,
is [docs/compatibility.md](docs/compatibility.md).

| You use | How it connects |
|---|---|
| Claude Code, Codex, Cursor, Gemini CLI, Antigravity, Windsurf, VS Code (Copilot), Cline, Roo Code, Zed | `openbase connect CLIENT` adds the MCP server to the tool's config |
| Any other MCP client | MCP over stdio (`openbase mcp`) or Streamable HTTP (`/mcp`) |
| LangGraph, CrewAI, OpenAI Agents SDK, Anthropic tool use, browser-use, Stagehand | [examples/](examples/README.md), run in CI with no model key |
| Playwright, Puppeteer, raw CDP | the session's CDP WebSocket URL |
| Browserbase API and SDKs (Node, Python) | change the base URL; checked by a [conformance suite](conformance/README.md) |
| Docker, Kubernetes, Modal | [choosing a runtime](docs/choosing-a-runtime.md) |

## OpenBase for agents

An agent can set OpenBase up by itself:

- [docs/agents/SETUP.md](docs/agents/SETUP.md): install, start, connect and
  verify, as exact commands with the output each prints, and a troubleshooting
  table of real error messages. A test follows it on a clean Ubuntu container
  on every change.
- `/llms.txt` and `/llms-full.txt` on every OpenBase server (also in
  [docs/llms/](docs/llms/)): the docs an agent needs, in one fetch.
- `openbase connect --check CLIENT` proves the connection: it starts the MCP
  server exactly as the tool would and opens and releases a session.

## Quickstart

Install to first session took 10 s on a warm machine, with both images already pulled and the release served locally; a first run also downloads the images ([how it was measured](docs/quickstart.md#how-the-time-was-measured)).

```sh
# 1. Install the CLI (macOS, Linux; checksum-verified, no sudo)
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh

# 2. Start OpenBase with Docker; prints the API URL, API key and dashboard
openbase up
eval "$(openbase up | grep '^  export')"

# 3. Sign in to a site once, in a live view; saves a reusable context
openbase login https://github.com/login

# 4. Give your coding agent the browser (claude-code, codex, cursor, gemini-cli, ...)
openbase connect claude-code && openbase connect --check claude-code

# 5. Or run an agent: any Browserbase code, with the base URL changed
#    (the examples are in this repository, so clone it first)
git clone https://github.com/afterfault/openbase && cd openbase/examples/langgraph && uv run main.py
```

`openbase down` stops it (data is kept). Examples for LangGraph, CrewAI, the
OpenAI Agents SDK, Anthropic tool use, browser-use, Stagehand, Playwright,
Puppeteer and MCP (Claude Code, Cursor) are in [examples/](examples/README.md);
the full walkthrough is [docs/quickstart.md](docs/quickstart.md).

## See it run

`openbase demo` starts a browser session on your OpenBase server and has it act
the way an agent does, printing each step with the time it took:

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

The page is a local form that the CLI serves to the browser over CDP, so the
demo needs no internet and no account. Every time is measured during the run;
`openbase demo --json` prints the same timings for scripts and benchmarks. The
log above is [`docs/demo/boot.txt`](docs/demo/boot.txt), recorded on an 8-vCPU
Linux VM ([details](docs/demo/README.md)); [`docs/demos.md`](docs/demos.md#boot-log-openbase-demo)
explains each step.

To prove a pull request works before anyone reads the code, `openbase verify`
runs a short YAML check in a session and writes screenshots, timings, console
errors, failed requests and a claims manifest; the GitHub Action posts them on
the pull request ([docs/verify.md](docs/verify.md)).

## See it working

<table>
<tr>
<td width="50%"><a href="docs/media/demos/human-handoff.mp4"><img src="docs/media/demos/human-handoff.png" alt="A person signs in through the handoff page, then the agent continues"></a><br>
<b>Hand the browser to a person.</b> At a sign-in the agent must not do, it sends
a link; the person signs in, presses Done, and the agent carries on in the same
session. <a href="docs/media/demos/human-handoff.mp4">Watch</a></td>
<td width="50%"><img src="docs/media/demos/runs-verdict.png" alt="The dashboard's runs panel with a grader verdict"><br>
<b>A record of every run.</b> Each agent run lists its steps, outcome and grader
verdicts next to the live browser.</td>
</tr>
</table>

## Also included

<table>
<tr>
<td width="50%"><a href="docs/media/demos/mcp-coding-agent.mp4"><img src="docs/media/demos/mcp-coding-agent.png" alt="A coding agent checks a local dev server through OpenBase MCP"></a><br>
<b>Coding agents test what they build.</b> A local dev server is tunnelled into a
browser session; the agent checks it at three viewports, compares it with a
baseline after an edit and proves sign-up works with a captioned MP4.
<a href="docs/media/demos/mcp-coding-agent.mp4">Watch</a></td>
<td width="50%"><img src="docs/media/demos/check-page.png" alt="check_page tool output at mobile, tablet and desktop, laid out for this page"><br>
<b>One call finds the bugs.</b> <code>check_page</code> reports failed requests,
console errors, contrast and overflow at three viewports, with a screenshot of each.
<i>The check_page tool's output (a real result, laid out for this page).</i></td>
</tr>
<tr>
<td><a href="docs/media/demos/terminal-wikipedia.mp4"><img src="docs/media/demos/terminal-wikipedia.png" alt="openbase term browsing Wikipedia in kitty"></a><br>
<b>A real browser in your terminal.</b> <code>openbase term</code> streams a session
into kitty and takes mouse and keyboard. <a href="docs/media/demos/terminal-wikipedia.mp4">Watch</a></td>
<td><a href="docs/media/demos/fetch-search.mp4"><img src="docs/media/demos/fetch-search.png" alt="Fetch and Search API calls with curl"></a><br>
<b>Fetch and Search.</b> Any page as clean markdown, with or without a browser,
and ranked web results, with no paid keys. <a href="docs/media/demos/fetch-search.mp4">Watch</a></td>
</tr>
</table>

Also: [Functions](docs/functions.md) (your automation code, run on the
server next to the browser), [webhooks](docs/webhooks.md) and
[deterministic runs](docs/deterministic-runs.md). More screenshots and clips:
[`docs/demos.md`](docs/demos.md).

### Watch and drive sessions from a terminal

`openbase term` streams a live session into your terminal and sends your mouse
and keyboard to the page. It picks the best graphics protocol the terminal
supports (kitty, iTerm2 inline images, sixel, or truecolor half blocks), works
inside tmux, and runs in PowerShell on Windows. `--readonly` watches an agent
at work, and one key takes control.

```sh
openbase term https://example.com      # new session, released on exit
openbase term --readonly --session ID  # watch an agent-driven session
```

![openbase term in kitty](docs/media/term/linux-kitty.png)

![openbase term in Windows Terminal](docs/media/term/windows-terminal-input.png)

See [`docs/terminal.md`](docs/terminal.md) for keys, renderers and the
terminals it was verified in.

## Roadmap

| Phase | Scope | Gate |
| --- | --- | --- |
| 0 | Sessions API, CDP gateway, browser image, extensions, single node | Stagehand quickstart runs with only the base URL changed |
| 1 | Contexts, uploads and downloads, proxies, live view with takeover, session recordings, logs, dashboard, `docker compose up` install | 10 real-world agent tasks succeed within 5 points of Browserbase with Stagehand and browser-use |
| 2 | Kubernetes operator and Helm chart, warm pools, autoscaling, gVisor isolation, navigation policies, OpenTelemetry | Load and chaos tests on a reference cluster |
| 3 | MCP server, eval hooks for agent runs | Agents drive sessions directly |
| 4 | Functions, Fetch, Search, webhooks, secrets: see [`docs/functions.md`](docs/functions.md), [`docs/fetch.md`](docs/fetch.md), [`docs/search.md`](docs/search.md), [`docs/webhooks.md`](docs/webhooks.md) | Each runs end to end in the integration suite |

The full endpoint-by-endpoint plan is in [`spec/COVERAGE.md`](spec/COVERAGE.md).

## How it works

A stateless control plane serves the REST API and a CDP WebSocket gateway. Each
session runs in its own sandbox, where a small agent supervises Chromium and
proxies authenticated CDP traffic to it. Postgres is the system of record; blob
storage holds extensions, browser contexts, files and recordings. See
[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) for the design, the session
lifecycle, the isolation boundaries and the failure model.

## Development

```sh
make build              # control plane and agent binaries
make image              # browser image
make test               # unit tests
make test-integration   # Postgres, Docker and Chromium
make conformance        # full local stack plus the conformance suite
```

Contributions are welcome: start with [`CONTRIBUTING.md`](CONTRIBUTING.md).
Report security issues privately as described in [`SECURITY.md`](SECURITY.md).

## License

The server and everything that runs as the service, including the `openbase`
program, is licensed under the [GNU Affero General Public License v3.0
only](LICENSE-AGPL-3.0). The examples and the Functions SDK are licensed under
the [Apache License 2.0](LICENSE-APACHE-2.0), so you can copy them into your own
code. [`LICENSE`](LICENSE) maps every directory to its license.

Afterfault also offers a [commercial license](COMMERCIAL-LICENSE.md) for
organizations that want to use or offer OpenBase without the AGPL's
obligations. [`docs/licensing.md`](docs/licensing.md) explains which one you
need. Contributions are accepted under the [CLA](CLA.md).

OpenBase is an independent project by [Afterfault](https://github.com/afterfault)
and is not affiliated with Browserbase, Inc. "Browserbase" and "Stagehand" are
trademarks of their owner.
