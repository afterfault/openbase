# OpenBase in one page

## Who it is for

Teams whose agents act inside their users' logged-in accounts: support agents
that work a customer's admin console, ops and back-office agents that file,
refund and reconcile, and personal agents that run errands in someone's email,
bank or shop.

## The problem

Inside a logged-in account, one wrong click buys, sends or deletes. Those
agents need a real browser with the user's session in it, a way to keep that
session without handing out passwords, a record of every step they took, and a
stop before anything they cannot take back.

## What OpenBase does

- **Saved logins.** `openbase login URL` opens a live view of a
  browser. A person signs in once; the cookies are saved, encrypted, as a
  context that later sessions start with. When the agent reaches a step it must
  not do alone, it hands the browser to a person with a link and carries on
  after Done.
- **Session and audit logs.** Every session keeps console, network and CDP
  logs and, when asked, a recording with MP4 downloads. For MCP agents, every
  tool call is stored as a step with redacted input, output, timing and a
  screenshot, and exported as JSONL.
- **Safe-action mode (coming).** Stops the agent before it buys, sends or
  deletes, and asks a person first.
- **Web Bot Auth (coming).** Agents sign their requests, so the sites they
  visit can verify which agent is acting.
- **Isolation and your own infrastructure.** One sandbox per session (a
  hardened container or Pod, optionally under gVisor), on your laptop or one
  machine with Docker, your Kubernetes cluster, or your own Modal account. Sessions, logins and recordings
  stay in your Postgres and storage.

## What OpenBase does not do

No fingerprint spoofing, no CAPTCHA solving, no bot evasion. OpenBase
identifies agents honestly (Web Bot Auth, coming) and works with your own
proxies.

## Works with everything you already use

Claude Code, Codex, Cursor, Gemini CLI, Antigravity, Windsurf, VS Code
(Copilot), Cline, Roo Code and Zed connect with one command,
`openbase connect CLIENT`. Agent frameworks (LangGraph, CrewAI, the OpenAI
Agents SDK, Anthropic tool use, browser-use, Stagehand) and Playwright,
Puppeteer and raw CDP work as they are. Code written for the Browserbase API
runs by changing the base URL. Each of these has a passing test:
[compatibility.md](compatibility.md).

## Runs where you need it

Your laptop or one machine with Docker for the fastest single sessions (a
warm-pool session in about 40 ms), your own Kubernetes cluster, or your own
Modal account to burst to 90+ sessions, measured at about \$0.11 of Modal
compute per browser-hour, with checkpoint and fork. OpenBase is open source
software you run; there is no hosted service to sign up for. Measured numbers:
[choosing-a-runtime.md](choosing-a-runtime.md).

## Also included

Live view with human takeover, `check_page` and visual comparison for coding
agents, a browser in your terminal (`openbase term`), Fetch and Search,
Functions, webhooks and deterministic runs from stored responses.

## Status

Pre-release and open source (Apache 2.0). What works today is tracked endpoint
by endpoint in [spec/COVERAGE.md](../spec/COVERAGE.md).
