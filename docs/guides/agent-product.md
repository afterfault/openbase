# Build OpenBase into your agent product or ADE

You ship an app that runs agents for other people: an agentic development
environment, a research assistant, a back-office automation tool. Each agent
needs its own browser, your users want to watch it work and step in, and
your customers may not accept their sessions going to a third-party browser
cloud. OpenBase is the browser server you run next to your app.

## Use case

An ADE runs a coding agent per branch. Each agent opens its branch's preview
in its own OpenBase session, and the ADE shows that browser live in the
agent's panel. When the agent reaches a login, the user presses **Take
control**, signs in, and gives the browser back; the agent's next click
carries on from there. The run's steps, screenshots and recording are kept
as proof for the pull request.

## How the pieces fit

```text
 your users' browsers ──(embed token, view or control)──► OpenBase live view
         ▲                                                       ▲
         │ your UI                                               │
 your backend ──(API key)──► OpenBase server ◄──(MCP or CDP)── your agents
```

- **Your backend** holds the OpenBase API key, creates sessions or lets the
  agent create them, and mints short-lived embed tokens.
- **Your agents** drive the browser over MCP (`/mcp`, Streamable HTTP) or CDP
  (Playwright, Puppeteer, raw WebSocket).
- **Your UI** shows the live browser with a scoped token; it never sees the
  API key or the CDP URL.

## Setup

1. Run a server ([Run OpenBase for a team](self-hosting.md) covers Docker,
   Compose and Kubernetes):

   ```sh
   openbase up
   ```

2. Give each customer or workspace its own project and key, so their
   sessions and saved logins stay apart. With `OPENBASE_ADMIN_KEY` set on
   the server, your backend can do it over the [admin API](../admin-api.md):

   ```sh
   curl -s -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" -H 'Content-Type: application/json' \
     -d '{"name":"acme"}' https://openbase.example.com/v1/x/admin/projects
   curl -s -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" -H 'Content-Type: application/json' \
     -d '{"name":"acme-agents"}' https://openbase.example.com/v1/x/admin/projects/$PROJECT/keys
   ```

   The second call returns the key once. On the server itself,
   `openbase projects create --name NAME` and
   `openbase keys create --project ID --name NAME` do the same.

3. Connect your agents, in whichever way fits your stack.

   **MCP** (any agent that loads MCP servers):

   ```json
   {
     "mcpServers": {
       "openbase": {
         "type": "http",
         "url": "https://openbase.example.com/mcp",
         "headers": { "Authorization": "Bearer <OPENBASE_API_KEY>" }
       }
     }
   }
   ```

   `session_create` results carry `_meta.openbase` with the session id, the
   live view URL and a 15-minute view token, so your app can show the agent's
   browser without parsing tool text ([the `_meta`
   contract](../embed.md#the-_meta-contract)).

   **CDP** (your own Playwright or Puppeteer code). OpenBase speaks the
   Browserbase v1 API, so the usual SDK works with one changed line
   ([examples/node/playwright.mjs](../../examples/node/playwright.mjs), run
   in CI):

   ```js
   import Browserbase from "@browserbasehq/sdk";
   import { chromium } from "playwright-core";

   const bb = new Browserbase({ apiKey: process.env.OPENBASE_API_KEY, baseURL: "https://openbase.example.com" });
   const session = await bb.sessions.create();
   try {
     const browser = await chromium.connectOverCDP(session.connectUrl);
     const page = browser.contexts()[0].pages()[0];
     await page.goto("https://example.com");
   } finally {
     await bb.sessions.update(session.id, { status: "REQUEST_RELEASE" });
   }
   ```

4. Show the browser in your UI. Allow your app's origin on the server
   (`OPENBASE_LIVE_ALLOWED_ORIGINS=https://app.example.com`), mint a token on
   your backend, and hand the page only the links:

   ```sh
   curl -X POST "https://openbase.example.com/v1/x/sessions/$SESSION/embed-tokens" \
     -H "X-BB-API-Key: $OPENBASE_API_KEY" -H "Content-Type: application/json" \
     -d '{"scope":"control","ttlSeconds":900}'
   ```

   ```html
   <script type="module" src="/openbase-embed.js"></script>
   <openbase-browser viewer-url="..." events-url="..." control steps theme="auto"></openbase-browser>
   ```

   Build `openbase-embed.js` with `bun run build` in
   [packages/embed](../../packages/embed) and serve it as a static file.
   [examples/embed-ade](../../examples/embed-ade/README.md) is a complete
   chat-plus-browser page in about 200 lines.

   > **Note on the npm package.** `@afterfault/openbase-embed` 0.1.0 exports
   > its TypeScript sources, so it loads through a bundler (Vite, webpack,
   > Bun) in the browser, but not in plain Node or in server-side rendering:
   > the element extends `HTMLElement` as the module loads. Until a release
   > ships compiled files, use the built script above, or import it only on
   > the client (for example `await import("@afterfault/openbase-embed")`
   > inside an effect).

## Benefits

- **Your customers' data stays with you.** Sessions, recordings and saved
  logins live on servers you run, per project, encrypted at rest.
- **A browser per agent.** Each session is its own hardened Chromium
  container, so agents never share a tab or a login.
- **People in the loop.** Take control and give back, `handoff` links,
  and [safe actions](../safe-actions.md) that hold a payment or a send for a
  person's decision.
- **Proof, not claims.** Recordings, per-step screenshots and
  [receipts](../receipts.md) your product can show next to the agent's
  answer.
- **No per-session bill.** You pay for the machines; long runs and CI cost
  the same as short ones.

See [Embed a live browser](../embed.md) for the event stream, control and
connected accounts.
