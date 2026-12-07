# Quickstart

Install the CLI, connect an agent immediately in zero-Docker local mode, or
start the full self-hosted OpenBase stack with Docker for warm pools, live
view, `@afterfault/openbase-embed`, saved logins and Browserbase-compatible APIs. These
are the same steps as the [README quickstart](../README.md#quickstart), with
more detail.

[![An agent app built on OpenBase: four agents, each in its own live Chromium session, embedded in the app; a person takes control of one to sign in, then gives it back](media/demos/hero.png)](media/demos/hero.mp4)

**Measured: 10.0 s from install to the first running session** on a warm
machine: Linux, Docker Engine, both images already pulled, and the release
served from localhost, so no download is in that time. Install 0.6 s,
`openbase up` 8.2 s, first `POST /v1/sessions` 1.1 s. Running `openbase up`
again on a running stack took 1.8 s. The first start on a new machine also
pulls the server and browser images, which takes a minute or two depending on
the network. How it was measured: [below](#how-the-time-was-measured).

## 1. Install

Pick any method — all download the same signed, SHA-256-verified binary:

```sh
# macOS and Linux (Homebrew)
brew install afterfault/tap/openbase

# Node / npm (try with npx or install globally; zero runtime dependencies)
npx @afterfault/openbase version
npm install -g @afterfault/openbase

# macOS and Linux (standalone installer, no sudo)
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
```

```powershell
# Windows (PowerShell, no admin rights)
irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex
```

**No Docker right now?** Skip straight to local mode — it uses the Chrome, Chromium, Edge or Brave already on your machine (or a cached Playwright Chromium) with zero server and zero API key ([local mode](local-mode.md)):

```sh
openbase connect claude-code --local   # or codex, cursor, gemini-cli, opencode, vscode, zed, ...
openbase connect --check claude-code
```

When you are ready for isolated Chromium sandboxes, warm 57 ms pools, `@afterfault/openbase-embed`, saved logins and CI `openbase verify`, continue to step 2 below.

Installed via `install.sh` as a normal user, the binary goes to `~/.local/bin`; if that is not
on your `PATH` yet, the installer says so, and `export PATH="$HOME/.local/bin:$PATH"`
fixes it for this shell.

The shell and PowerShell scripts and `@afterfault/openbase` all come from the same
release assets: each downloads `openbase_<os>_<arch>.tar.gz` (or `.zip` on Windows)
for your machine's own CPU (on an Apple Silicon Mac the arm64 build, also from a
terminal running under Rosetta) over HTTPS (TLS 1.2 or later), checks it against
the release's `SHA256SUMS` (refusing to install on a mismatch), and installs
without sudo. `OPENBASE_VERSION=v0.2.0` pins a release (it must be a release tag)
and `OPENBASE_INSTALL_DIR` picks the directory. Once the repository is public,
releases also carry a build provenance attestation:
`gh attestation verify openbase_linux_amd64.tar.gz --repo afterfault/openbase`. Windows binaries
(`openbase_windows_<arch>.zip`) are on the release page.

## 2. Start OpenBase

You need Docker: Docker Desktop, OrbStack or colima on macOS, Docker Engine with
Compose v2 on Linux. On a fresh Ubuntu or Debian machine, Docker's install
script sets up both:

```sh
curl -fsSL https://get.docker.com | sh
```

As a user other than root, also run `sudo usermod -aG docker "$USER"` and log
in again.

The images are published for linux/amd64 and linux/arm64, so on an Apple
Silicon Mac or an arm64 Linux host (such as AWS Graviton) the control plane
and the browser run natively, with no emulation and no Rosetta setting to
turn on. `up` pulls the build for Docker's own architecture, and pulls again
an image it finds locally for another one.

```sh
openbase up
```

`up` starts the control plane and Postgres with Docker Compose, pulls the
browser image, waits until the API answers, creates a project API key and
prints:

```text
OpenBase is running (openbase, ready in 8.2 s).

  API URL     http://127.0.0.1:8080
  API key     ob_...
  Dashboard   http://127.0.0.1:8080/dashboard/
  Admin key   ...  (dashboard sign-in)

The CLI saved this key; for SDKs and agents export it:

  export OPENBASE_API_KEY=ob_...
  export BROWSERBASE_API_KEY=ob_... BROWSERBASE_BASE_URL=http://127.0.0.1:8080
```

Run the export lines (or `eval "$(openbase up | grep '^  export')"`). The CLI
saves the URL and key in `~/.openbase/credentials.json` (mode 0600), so other
`openbase` commands need no flags. `up` is idempotent: run again, it reuses the
running stack and the same key.

`up` records the CLI version in the stack's `stack.json`. After you upgrade
the CLI, the next `up` moves the stack to the new release's compose file and
images (images you chose with `--image` or `--browser-image` are kept); a CLI
older than the stack refuses and says how to upgrade.

Check that a browser session starts and acts the way an agent does:

```sh
openbase demo
```

It opens a session, fills a form the CLI serves to the browser, reads the
result and closes the session, printing each step with its time (no internet or
account needed; [sample output](demo/boot.txt)). A full run on a clean machine,
from install to `openbase down`, is in [demo/quickstart.txt](demo/quickstart.txt).

`openbase down` stops the stack and keeps its data (contexts, recordings, keys);
`openbase down --volumes` deletes it too. `--port`, `--smtp-port` (the test
inbox, 2525 by default), `--image`, `--browser-image` and `--name` (a second,
separate stack) are optional. If
Docker is missing, not running or not reachable, `up` says which and how to fix
it before it changes anything.

## 3. Sign in to a site once

Agents often need a logged-in browser. Sign in yourself, once:

```sh
openbase login https://github.com/login
```

This opens a session on a persistent context and a live-view link in your
browser. Sign in there, press **Done**, and the CLI saves the context and
prints the snippet that reuses it. On a server with no desktop the CLI prints
the link instead (`could not open a browser; open the link above yourself`);
the link is on `127.0.0.1`, so forward the port first, from your own machine:
`ssh -L 8080:127.0.0.1:8080 <server>`, then open the link there.


```js
const session = await bb.sessions.create({
  browserSettings: { context: { id: "<context id>", persist: true } },
});
```

`--context NAME` names the profile (default: the site's host); running `login`
again with the same name reuses it. The context is saved only after you press
**Done**: if `login` is interrupted (Ctrl+C, the link expires, an error), the
session ends without saving and a context you saved before keeps its old
profile. Context names are unique within a project. `openbase contexts list` and
`openbase contexts delete <id|name>` manage them.

**Experimental:** `--import-from chrome --domain example.com` copies that
domain's cookies (and its subdomains', nothing else) from your local Chrome
profile instead of signing in by hand. It decrypts them with the OS key store
(Keychain, DPAPI or libsecret), shows which cookies it found (names, never
values), asks before writing them into the context, and never logs values.
Partitioned cookies (set for one embedding site) are left out. The server
stores the context encrypted with a key derived from its `OPENBASE_SECRET_KEY`
(`openbase up` keeps it in the stack's data volume), so whoever holds that
secret and the data can read the cookies. The import needs an `https://`
OpenBase URL, or a server on the same machine, because the values travel to it.
Chrome 127 and later on Windows encrypt cookies with an app-bound key that other
programs cannot read; the import then stops and says to sign in in the live view
instead.

## 4. Point your agent at it

### Coding agents (MCP)

```sh
openbase connect claude-code           # or codex, cursor, gemini-cli, vscode, ...
openbase connect --check claude-code   # starts the MCP server and opens a session
```

`connect` adds OpenBase to the tool's MCP config and keeps every other
setting. With no OpenBase server (no Docker, as on many Windows laptops),
`openbase connect claude-code --local` writes an entry that drives a Chrome on
your own machine instead ([local mode](local-mode.md)); it needs no key. At a
terminal it also offers to copy your logins from Chrome, Edge or Brave, for the
sites you tick, so the agent starts signed in ([setup](local-mode.md#sign-the-agent-in-at-setup)). [agents/SETUP.md](agents/SETUP.md#5-connect-your-agent-tool) lists every
client, and [mcp.md](mcp.md) every tool.

### Agent frameworks and SDKs

Runnable examples for LangGraph, CrewAI, the OpenAI Agents SDK, Anthropic tool
use, browser-use, Stagehand, Playwright, Puppeteer and MCP (Claude Code,
Cursor) are in [examples/](../examples/README.md); run them from a clone of this
repository (`git clone https://github.com/afterfault/openbase`). Each one
changes only the base URL, and CI runs all of them against `openbase up` with a
scripted model and a locally served page, so none needs an LLM key.

### Plain SDK code

#### Browserbase Node SDK with Playwright

```js
import Browserbase from "@browserbasehq/sdk";
import { chromium } from "playwright-core";

const bb = new Browserbase({
  apiKey: process.env.BROWSERBASE_API_KEY,
  baseURL: process.env.BROWSERBASE_BASE_URL,
});
const session = await bb.sessions.create();
const browser = await chromium.connectOverCDP(session.connectUrl);
const page = browser.contexts()[0].pages()[0];
await page.goto("https://example.com");
console.log(await page.title());
await browser.close();
await bb.sessions.update(session.id, { status: "REQUEST_RELEASE" });
```

#### Puppeteer

Replace the Playwright lines with:

```js
import puppeteer from "puppeteer-core";

const browser = await puppeteer.connect({ browserWSEndpoint: session.connectUrl });
const [page] = await browser.pages();
await page.goto("https://example.com");
console.log(await page.title());
await browser.disconnect();
```

#### Browserbase Python SDK

```python
import os
from browserbase import Browserbase
from playwright.sync_api import sync_playwright

bb = Browserbase(api_key=os.environ["BROWSERBASE_API_KEY"], base_url=os.environ["BROWSERBASE_BASE_URL"])
session = bb.sessions.create()
with sync_playwright() as p:
    browser = p.chromium.connect_over_cdp(session.connect_url)
    page = browser.contexts[0].pages[0]
    page.goto("https://example.com")
    print(page.title())
    browser.close()
bb.sessions.update(session.id, status="REQUEST_RELEASE")
```

The Python SDK also reads `BROWSERBASE_BASE_URL` from the environment, so
`Browserbase(api_key=...)` works once the variable is set.

#### Stagehand 4

Stagehand 4 passes its base URL explicitly; Stagehand 3 reads
`BROWSERBASE_BASE_URL` from the environment instead.

```js
import { browserbase, Stagehand } from "@browserbasehq/stagehand";

const browser = await browserbase.launch({
  apiKey: process.env.BROWSERBASE_API_KEY,
  baseUrl: process.env.BROWSERBASE_BASE_URL,
});
const stagehand = await Stagehand.create({
  browser,
  // act(), extract() and observe() call your own model provider:
  // model: { modelName: "openai/gpt-...", apiKey: process.env.OPENAI_API_KEY },
});
const [page] = await browser.context.pages();
await page.goto("https://example.com");
console.log(await page.title());
await browser.close();
```

Browserbase routes Stagehand's model calls through its own Model Gateway, which
an OpenBase key cannot use, so give Stagehand your own model key. Launching, attaching and page control need no model.

## Where the connect URL must point

Clients connect to the `connectUrl` returned by `POST /v1/sessions`. It is built
from `OPENBASE_CONNECT_URL` (default: `OPENBASE_PUBLIC_URL` with `ws`/`wss`).
Set it to the address your clients use: `ws://127.0.0.1:8080` on the host
itself, or your reverse proxy's `wss://` address in production.

Stagehand's extension, which runs inside the session's browser, connects to the
same URL. The session agent answers it inside the container (see
[ARCHITECTURE](ARCHITECTURE.md#connecting)), so this works for loopback
addresses and for any host name, `ws` or `wss`. The one shape it cannot serve is
a non-loopback IP literal such as `ws://10.0.0.5:8080`; use a host name instead.

## Run with Docker Compose directly

Without the CLI, download the compose bundle from the latest release:

```sh
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/openbase-compose.tar.gz | tar -xz
cd openbase
cp .env.example .env
docker compose up -d --wait
docker compose exec openbase cat /var/lib/openbase/admin-key
```

Sign in to <http://127.0.0.1:8080/dashboard/> with the admin key, open the
`default` project and create an API key under **API keys**, or with the CLI in
the container:

```sh
project=$(docker compose exec -T openbase openbase projects create --name first)
export BROWSERBASE_API_KEY=$(docker compose exec -T openbase openbase keys create --project "$project" --name first)
export BROWSERBASE_BASE_URL=http://127.0.0.1:8080
```

To stop it, run `docker compose down` in the same folder, then remove the
browser containers and networks the server started for sessions, which
Compose does not know about (`openbase down` does this for you):

```sh
docker ps -aq --filter label=openbase.network=openbase-sessions | xargs -r docker rm -f
docker network ls -q --filter label=openbase.network=openbase-sessions | xargs -r docker network rm
```

To build from source instead, run `make image` in a clone, set
`OPENBASE_BROWSER_IMAGE=openbase/browser:dev` in `deploy/compose/.env` and run
`docker compose up -d --build --wait` there.

## How the time was measured

On 2026-11-25, on a Linux host (Docker Engine, Compose v2) with both images
already present, one script timed each step with `date +%s.%N`:

1. `scripts/install.sh` from a release served on localhost (archive and
   checksum file as the release workflow builds them): 0.6 s. A real install
   adds the download of a few megabytes from GitHub.
2. `openbase up` until it printed the key: 8.2 s.
3. `POST /v1/sessions` with that key until the session was `RUNNING`: 1.1 s.

A second `openbase up` took 1.8 s and kept the key. `openbase down` then
`openbase up` kept the data (the earlier session was still readable), and
`openbase down --volumes` left no containers or volumes.
