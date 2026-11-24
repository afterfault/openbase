# Quickstart

Run OpenBase on one Linux host and point existing Browserbase code at it. Every
example on this page was run against a local install; only the base URL and the
API key differ from the same code against Browserbase.

## 1. Start OpenBase

You need Docker Engine with Docker Compose v2. From the repository root:

```sh
make image
cd deploy/compose
cp .env.example .env
docker compose up -d --build --wait
curl -fsS http://127.0.0.1:8080/readyz
```

## 2. Create a project and an API key

```sh
project=$(docker compose exec -T openbase openbase projects create --name first)
export BROWSERBASE_API_KEY=$(docker compose exec -T openbase openbase keys create --project "$project" --name first)
export BROWSERBASE_BASE_URL=http://127.0.0.1:8080
```

The key is shown once. OpenBase stores only its hash.

## 3. Point your client at it

### Browserbase Node SDK with Playwright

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

### Puppeteer

Replace the Playwright lines with:

```js
import puppeteer from "puppeteer-core";

const browser = await puppeteer.connect({ browserWSEndpoint: session.connectUrl });
const [page] = await browser.pages();
await page.goto("https://example.com");
console.log(await page.title());
await browser.disconnect();
```

### Browserbase Python SDK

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

### Stagehand 4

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
an OpenBase key cannot use, so give Stagehand your own model key (see
[DECISIONS](DECISIONS.md)). Launching, attaching and page control need no model.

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
