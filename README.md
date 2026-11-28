# OpenBase

**An open-source browser for AI agents. Logins persist across sessions, a
logged-in session forks into many copies, agents carry a signed identity, and
every run can produce proof of what happened.**

OpenBase runs each agent session in its own Chromium, on your laptop, your own
servers or any cloud (AWS, GCP, Azure or bare metal), with Docker or Kubernetes.
It speaks the Browserbase API, MCP and raw CDP, so existing agent code only
changes its base URL.

- **Logins that persist.** `openbase login URL` opens a live view; a person
  signs in once and the profile is saved, encrypted, as a context that later
  sessions start with ([quickstart](docs/quickstart.md#3-sign-in-to-a-site-once)).
- **Signed agent identity.** Sessions can sign their requests with Web Bot Auth, so
  sites and CDNs such as Cloudflare can check which agent is visiting
  ([web-bot-auth](docs/web-bot-auth.md)).
- **Proof of every run.** `openbase verify` runs a short YAML check in a real
  session and writes screenshots, timings, console errors, failed requests and
  a claims manifest; a GitHub Action posts them on the pull request
  ([verify](docs/verify.md)). Sessions also keep console, network and CDP logs
  and recordings ([observability](docs/observability.md)).
- **Holds before irreversible steps.** Safe-action mode pauses a state-changing
  request in the browser until a person or a policy approves it
  ([safe actions](docs/safe-actions.md)).
- **Lighter page loads.** The bandwidth diet refuses ad and tracker hosts and
  drops other sites' prefetches, fonts, media and large images; the page's own
  site loads untouched ([bandwidth diet](docs/browser-image.md#bandwidth-diet)).

OpenBase identifies agents honestly. It does **not** do fingerprint spoofing,
CAPTCHA solving or bot evasion.

<a href="docs/media/demos/hero.mp4"><img src="docs/media/demos/hero.gif" width="100%" alt="An agent script creates an OpenBase session with the Browserbase SDK and shops a bookstore while the dashboard shows the browser live"></a>

## Browser infrastructure

Every number below is from [benchmarks](docs/benchmarks.md) or the release
notes, measured on a shared 8-core VPS.

- **Fast starts.** From a warm pool, a session is running in 57 ms at p50 and
  answers its first CDP command in 66 ms (Docker). On Kubernetes a warm claim
  takes 58 ms (runc) or 74 ms (gVisor). A cold create, with no pool, takes about
  0.9 to 1.1 s on Docker and 1.6 s on Kubernetes
  ([warm claim](docs/benchmarks.md#warm-claim-at-core-sprint-2),
  [Kubernetes](docs/benchmarks.md#create-latency-cold-vs-warm),
  [cold create](docs/benchmarks.md#against-main)).
- **Live fork (experimental).** `POST /v1/sessions/{id}/fork` copies a running,
  logged-in session (cookies, open tabs, top-frame local and session storage)
  into up to 50 new ones while it keeps running. Ten forks answered in 262 to
  293 ms with a warm pool of 10 on Docker
  ([how it works](docs/ARCHITECTURE.md#saved-contexts-keep-list-cookie-checkpoints-writer-leases-live-fork),
  [v0.1.0 notes](docs/releases/v0.1.0.md)).
- **Saved contexts and cookie checkpoints.** A context keeps cookies, site
  storage, saved logins and open tabs between sessions. While a session runs,
  its agent checks the cookie jar every second and saves it, encrypted, when it
  changes, so a killed sandbox loses only about the last second of cookies
  ([saved contexts](docs/ARCHITECTURE.md#saved-contexts-keep-list-cookie-checkpoints-writer-leases-live-fork)).
- **Idle sleep.** With `idleTimeoutSec`, a session with no client traffic is
  paused, and the next client message or connection wakes it and gets its
  answer (Docker runtime;
  [idle sleep](docs/ARCHITECTURE.md#idle-sleep-and-the-usage-ledger)).
- **Density.** A whole session container (Chromium, virtual display and agent)
  uses about 225 MiB on a small page, 4.56 sessions per GiB
  ([sessions per GiB](docs/benchmarks.md#sessions-per-gib)). Ten sessions on a
  heavy page used about 253 MiB each
  ([memory and scale](docs/benchmarks.md#memory-and-scale)).
- **Deterministic runs.** A resource map stores a site's responses once and
  answers later sessions from them inside Chromium, with the original URLs, so
  an eval or test sees the same pages every time
  ([deterministic runs](docs/deterministic-runs.md)).
- **Isolation.** One sandbox per session: a hardened container or Pod
  (non-root, all capabilities dropped, seccomp, read-only root, memory, CPU and
  PID limits), optionally under gVisor. On Kubernetes a NetworkPolicy admits
  only the control plane to a session and blocks private ranges
  ([isolation](docs/ARCHITECTURE.md#isolation-and-security-boundaries),
  [gVisor](docs/kubernetes.md#gvisor)).

## Quickstart (5 minutes)

You need Docker (Docker Desktop, OrbStack or colima on macOS; Docker Engine with
Compose v2 on Linux).

```sh
# 1. Install the CLI (macOS, Linux; checksum-verified, no sudo)
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"   # if the installer asks you to

# 2. Start OpenBase; prints the API URL, an API key and the dashboard address
openbase up

# 3. Watch a browser session act the way an agent does
openbase demo

# 4. Give your coding agent the browser (claude-code, codex, cursor, gemini-cli, ...)
openbase connect claude-code
openbase connect --check claude-code
```

`openbase down` stops it and keeps the data. On a clean Ubuntu 24.04 machine
these commands took 0.7 s to install, 21 s for `openbase up` and 2.2 s for
`openbase demo`, with the images already downloaded
([transcript](docs/demo/quickstart.txt)). A first run also downloads the images.
Windows binaries are on the [releases page](https://github.com/afterfault/openbase/releases).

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

The page is served by the CLI itself, so the demo needs no internet and no
account ([recording details](docs/demo/README.md)). Next steps: sign in to a site
once with `openbase login https://github.com/login`, then point any Browserbase
code at OpenBase. The full walkthrough is [docs/quickstart.md](docs/quickstart.md).

## Docs

| Topic | Read |
|---|---|
| Install, start, sign in once, connect an agent | [quickstart](docs/quickstart.md), [for agents](docs/agents/SETUP.md) |
| Safe actions: hold a request until someone approves | [safe-actions](docs/safe-actions.md) |
| Web Bot Auth: signed agent identity | [web-bot-auth](docs/web-bot-auth.md) |
| Verify: proof that a change works | [verify](docs/verify.md) |
| Guardrails: bug classes the code makes hard to write | [guardrails](docs/guardrails.md) |
| Bandwidth diet: lighter page loads | [browser-image](docs/browser-image.md#bandwidth-diet), [measured savings](docs/benchmarks.md#bandwidth-diet) |
| MCP server and tools | [mcp](docs/mcp.md) |
| Run it on your own servers or any cloud | [choosing a runtime](docs/choosing-a-runtime.md), [kubernetes](docs/kubernetes.md) |
| Design and failure model | [ARCHITECTURE](docs/ARCHITECTURE.md) |
| What changed in each release | [CHANGELOG](CHANGELOG.md) |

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
| Your servers or any cloud (AWS, GCP, Azure, bare metal) | Docker or Kubernetes; [choosing a runtime](docs/choosing-a-runtime.md) |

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

The server and the `openbase` CLI are licensed under the
[AGPL-3.0](LICENSE-AGPL-3.0). The examples and the Functions SDK are licensed
under [Apache-2.0](LICENSE-APACHE-2.0). A [commercial license](COMMERCIAL-LICENSE.md)
is available for organizations that want to use or offer OpenBase without the
AGPL's obligations. [`LICENSE`](LICENSE) maps every directory to its license and
[docs/licensing.md](docs/licensing.md) explains which one you need.
Contributions are accepted under the [CLA](CLA.md).

OpenBase is an independent project by [Afterfault](https://github.com/afterfault)
and is not affiliated with Browserbase, Inc. "Browserbase" and "Stagehand" are
trademarks of their owner.