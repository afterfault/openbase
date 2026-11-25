# OpenBase

**Self-hosted cloud browsers for AI agents, compatible with the Browserbase API.**

OpenBase gives every agent session its own isolated Chromium, reachable over the
Chrome DevTools Protocol, with persistent logins, file transfer, live view and
replay. It implements Browserbase's v1 API, so code written for Browserbase,
including Stagehand and browser-use, runs on your own infrastructure by changing
the base URL.

```ts
import { browserbase, Stagehand } from "@browserbasehq/stagehand";

const browser = await browserbase.launch({
  apiKey: process.env.OPENBASE_API_KEY,
  baseUrl: "https://openbase.internal.example.com", // the only change
});
```

> **Status: pre-release.** OpenBase is under active development and not ready
> for production use. The section below tracks what works today; everything
> else is planned. Follow the repository for the first release.

## Why OpenBase

- **Drop-in compatible.** The Browserbase Node and Python SDKs, Stagehand,
  browser-use, Playwright and Puppeteer connect without code changes beyond the
  endpoint. Compatibility is enforced by a conformance suite that runs the same
  scripts against both services.
- **Observability included.** Live view with human takeover, session replay,
  console, network and CDP logs ship in the open-source build.
- **Your infrastructure.** One node with `docker compose`, or a Kubernetes
  fleet with warm pools and autoscaling. Sessions, contexts and recordings stay
  in your Postgres and your object storage.
- **Isolated by default.** One sandbox per session: hardened containers or Pods,
  optionally under gVisor, with Firecracker on the roadmap. Kubernetes installs
  use the Helm chart or the operator; see [docs/kubernetes.md](docs/kubernetes.md).

## Roadmap

| Phase | Scope | Gate |
| --- | --- | --- |
| 0 | Sessions API, CDP gateway, browser image, extensions, single node | Stagehand quickstart runs with only the base URL changed |
| 1 | Contexts, uploads and downloads, proxies, live view with takeover, replay, logs, dashboard, `docker compose up` install | 10 real-world agent tasks succeed within 5 points of Browserbase with Stagehand and browser-use |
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

## Watch and drive sessions from a terminal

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

OpenBase is licensed under the [Apache License 2.0](LICENSE).

OpenBase is an independent project by [Afterfault](https://github.com/afterfault)
and is not affiliated with Browserbase, Inc. "Browserbase" and "Stagehand" are
trademarks of their owner.
