# Works with everything you already use

You reach OpenBase the way you already reach a browser: as an MCP server inside
a coding agent, from an agent framework, over the Chrome DevTools Protocol, or
through the Browserbase API and SDKs by changing the base URL.
This page lists every surface and the test that proves it. A row is "works"
only when a test that exercises it passes; everything else says "not yet".

Where the proof is a CI job, it runs on every pull request in
[`.github/workflows/ci.yml`](../.github/workflows/ci.yml):

- **conformance**: `make conformance`, the [conformance suite](../conformance/README.md)
  against a fresh local stack.
- **integration**: `make test-integration` (Postgres, Docker and Chromium).
- **examples**: [`examples/smoke.sh`](../examples/smoke.sh) against `openbase up`,
  every framework driven by a scripted stand-in model, so no LLM key is used;
  then [`scripts/agent-setup-test.sh`](../scripts/agent-setup-test.sh), which
  follows [agents/SETUP.md](agents/SETUP.md) on a clean Ubuntu container.
- **go**: lint and unit tests.

## APIs and protocols

| Surface | Status | Proof |
|---|---|---|
| Browserbase API v1 and its Node (`@browserbasehq/sdk` 2.28.0) and Python SDKs: change the base URL | works; endpoint coverage in [spec/COVERAGE.md](../spec/COVERAGE.md) | conformance: every case in [What the cases assert](../conformance/README.md#what-the-cases-assert), including "Official Python SDK creates, retrieves and releases using base_url"; integration: `TestControlPlane`; examples: `langgraph`, `crewai`, `openai-agents`, `anthropic` and `browser-use` create their sessions with the Python SDK |
| Raw REST with no SDK | works | examples: `cdp` ([cdp.ts](../examples/node/cdp.ts)) creates and releases its session with plain `fetch` |
| Raw CDP over WebSocket | works | integration: `TestBrowserGateway/raw_CDP_extensions_and_sandbox`, `TestBrowserGateway/64_MiB_CDP_message`; examples: `cdp`; conformance: "Legacy CDP WebSocket upgrade authenticates by API key and session ID" |
| Playwright (`connectOverCDP`, `playwright-core` 1.58.2) | works | conformance: "Playwright navigates and debug plus CDP logs describe the navigation"; examples: `playwright`; integration: `TestBrowserGateway/Playwright_and_Puppeteer` |
| Puppeteer (`puppeteer-core` 24.37.5) | works | conformance: "Puppeteer navigates and a client disconnect completes a non-keepAlive session"; examples: `puppeteer` |
| MCP over stdio (`openbase mcp`) | works | integration: `TestMCP/stdio_bridge`, `TestConnect`; examples: `mcp` (stdio bridge with the key `openbase up` saved) |
| MCP over Streamable HTTP (`/mcp`) | works | integration: `TestMCP` (every tool), `TestConnect/streamable_http`; examples: `mcp` (the Claude Code and Cursor configs) |
| `/llms.txt`, `/llms-full.txt` | works | go: `TestLLMSFullIsCurrent` in `docs/llms`; examples: the agent setup test fetches `/llms.txt` from the stack |
| `advancedStealth` | works: stealth mode for personal sessions, with challenge detection ([stealth.md](stealth.md)) | go: `TestResolveStealth`, `TestChallengeDetector` (every vendor on real Chromium); bench: [benchmarks.md](benchmarks.md#stealth) |
| Captcha solving (`solveCaptchas`), fingerprint `os`, `verified`, ad blocking | refused with `400`: OpenBase does not solve CAPTCHAs, and stealth sets the browser's identity itself | [spec/COVERAGE.md](../spec/COVERAGE.md) |
| Your own proxies (`proxies` on a session, or `OPENBASE_PROXY_POOL`) | works | [spec/COVERAGE.md](../spec/COVERAGE.md) |

## Agent frameworks

| Framework | Status | Proof |
|---|---|---|
| Stagehand 4 (`@browserbasehq/stagehand` 4.4.0) | works (browser path; model calls are yours) | conformance: "Stagehand 4 browserbase.launch and model-free Stagehand.create, pages and title"; examples: `stagehand` |
| browser-use | works | examples: `browser-use` |
| LangGraph | works | examples: `langgraph` |
| CrewAI | works | examples: `crewai` |
| OpenAI Agents SDK (function tools) | works | examples: `openai-agents` |
| OpenAI Chat Completions or Responses function calling without the Agents SDK | not yet (no test; the same tool code works, but nothing checks it) | none |
| Anthropic tool use (Messages API) | works | examples: `anthropic` |

## Coding agents and IDEs (`openbase connect`)

`openbase connect CLIENT` writes OpenBase's MCP server into the tool's own
config file ([agents/SETUP.md](agents/SETUP.md), [mcp.md](mcp.md#connect-a-client)).
Every client below has golden-file, merge, idempotence, removal and
malformed-file tests in [`internal/connect`](../internal/connect) (go job),
and `TestConnect` (integration job) writes each config and then opens and
releases a real session through it the way the tool would start it.

| Client | Status | Extra proof |
|---|---|---|
| Claude Code | works | `scripts/connect-e2e.sh`: `claude mcp list` lists and connects the server (run by hand on Linux, see below); on Windows, `claude -p` with the `.mcp.json` that `openbase connect claude-code --project` wrote created a session, navigated, took a snapshot and released it (run by hand) |
| Codex CLI | works | `scripts/connect-e2e.sh`: `codex mcp list` and `codex mcp get` show it; on Windows, `codex mcp get` shows the `.codex/config.toml` entry that `openbase connect codex --project` wrote, and `openbase connect --check codex --project` opened and released a session through it (run by hand) |
| Gemini CLI | works | `scripts/connect-e2e.sh`: `gemini mcp list` lists and connects it |
| Cursor | works (config) | the agent setup test (examples job) connects Cursor and runs `openbase connect --check cursor`; Cursor itself is not launched in CI |
| Claude Desktop, Antigravity, Windsurf, VS Code (Copilot), Cline, Roo Code, Zed | works (config) | config format from each tool's docs (linked in [mcp.md](mcp.md#where-each-tool-keeps-its-config)); the tools themselves are not launched in CI |
| Any other MCP client | `openbase connect --print generic` | prints the standard `mcpServers` entry |

`scripts/connect-e2e.sh` needs the three CLIs installed, so it is not part of
CI. Its last run is recorded in the pull request that added it.

## CLI and runtimes

| Surface | Status | Proof |
|---|---|---|
| `openbase` CLI (`up`, `down`, `login`, `connect`, `mcp`, `term`, ...) | works | integration: `TestOnboard`, `TestConnect`, `TestTerminalClient`; examples: every run starts with `openbase up` |
| Installer (`install.sh`) | works on Ubuntu, Debian and Alpine | installer job: `scripts/install-test.sh` |
| Docker runtime (one host, `openbase up` or Compose) | works | integration and examples jobs run on it; measured in [benchmarks.md](benchmarks.md#speed) |
| Kubernetes runtime (Helm chart, operator) | partly proven | go job: `internal/runtime/kubernetes` unit tests (hardened Pods, NetworkPolicy, watch, node loss); kubernetes job: chart lint and template, CRD check. The kind end-to-end workflow ([k8s-e2e.yml](../.github/workflows/k8s-e2e.yml)) exists but has **not yet passed in CI**; the numbers in [benchmarks.md](benchmarks.md#kubernetes) come from runs by hand |
| Modal runtime | works, not in CI | go job: `internal/runtime/modal` unit tests; the real-Modal tests in `internal/runtime/modal/integration_test.go` need a Modal token, so CI skips them; the measured runs are in [benchmarks.md](benchmarks.md#modal) |

Picking between them: [choosing-a-runtime.md](choosing-a-runtime.md).
