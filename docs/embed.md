# Embed a live browser in your app

An app that runs agents (an ADE, a chat app, an internal tool) can show the
agent's browser inside its own page: the live screen, the agent's cursor and
clicks, the steps it takes, and a **Take control** button that lets the person
use the page and give it back. The pieces are:

- a **scoped embed token** your server mints with its API key, so the page
  never sees the key or the session's CDP URL;
- the **session activity stream**, typed and versioned events over SSE or
  WebSocket;
- **take control / give back**, which the agent sees over MCP;
- **`_meta.openbase`** on MCP results, so a host app finds the session the
  agent is using without parsing text;
- **`@afterfault/openbase-embed`** ([packages/embed](../packages/embed)), a
  `<openbase-browser>` element, a React wrapper and a headless `connect()`
  client, about 8.5 KB gzipped;
- **connected accounts**: a person signs in to a site once, and sessions that
  use the saved context start signed in.

[examples/embed-ade](../examples/embed-ade) puts all of it in one page.

![The embed example: a chat on the left, the live browser on the right](media/embed/embed-ade.gif)

## The 10-minute path

1. Let your app's origin load the live view. On the OpenBase server:

   ```sh
   export OPENBASE_LIVE_ALLOWED_ORIGINS=https://app.example.com
   ```

2. When your agent has a session, mint a token on your server. A **view**
   token watches; a **control** token can also take control.

   ```sh
   curl -X POST "$OPENBASE_URL/v1/x/sessions/$SESSION/embed-tokens" \
     -H "X-BB-API-Key: $OPENBASE_API_KEY" -H "Content-Type: application/json" \
     -d '{"scope":"control","ttlSeconds":900}'
   ```

   ```json
   {"sessionId":"...","scope":"control","token":"...","expiresAt":"...",
    "viewerUrl":"https://openbase.example.com/live/SESSION?live=...",
    "eventsUrl":"https://openbase.example.com/v1/x/sessions/SESSION/events?token=...",
    "eventsWsUrl":"wss://openbase.example.com/v1/x/sessions/SESSION/events/ws?token=..."}
   ```

   From a terminal: `openbase embed token SESSION [--control] [--ttl 15m] [--json]`.

3. Hand `viewerUrl` and `eventsUrl` to the page and drop in the element:

   ```html
   <script type="module" src="/openbase-embed.js"></script>
   <openbase-browser viewer-url="..." events-url="..." control steps theme="auto"></openbase-browser>
   ```

   Build `openbase-embed.js` with `bun run build` in `packages/embed`, or
   import `@afterfault/openbase-embed` from your bundler. In React:

   ```tsx
   import { OpenBaseBrowser } from "@afterfault/openbase-embed/react";

   <OpenBaseBrowser viewerUrl={links.viewerUrl} eventsUrl={links.eventsUrl} control steps
     onEvent={(e) => console.log(e.type, e.data)} />
   ```

4. If the agent speaks MCP, you may not need step 2 at all: `session_create`
   and `session_use` results carry a 15-minute view token in
   `_meta.openbase` (see [below](#the-_meta-contract)).

## API

| Endpoint | Auth | What it does |
|---|---|---|
| `POST /v1/x/sessions/{id}/embed-tokens` `{scope, ttlSeconds}` | API key | Mints a `view` or `control` token (30 s to 24 h, default 15 min) for a running session; `409` once it ended |
| `GET /v1/x/sessions/{id}/events` | key or token | The activity stream over SSE |
| `GET /v1/x/sessions/{id}/events/ws` | key or token | The same events over WebSocket, one JSON envelope per message |
| `GET`/`POST /v1/x/sessions/{id}/control` `{holder, by}` | API key | Reads or sets who controls the browser |
| `GET`/`POST /live/{id}/control?live=TOKEN` `{holder, by}` | token | The same for the embedded page; `POST` needs a control token |
| `GET /live/{id}/tabs`, `POST /live/{id}/tabs/{pageId}/owner` `{owner}` | token | Who owns each tab; take, release or give one ([tab ownership](tab-ownership.md)); `POST` needs a control token |
| `POST /live/{id}/annotations` `{pageId, x, y, width?, height?, note?}` | control token | Sends what a person pointed at to the agents ([pointing things out](tab-ownership.md#pointing-things-out)) |
| `POST /v1/x/sessions/{id}/links/revoke` | API key | Ends every live and embed link of the session, open streams included |
| `POST /v1/x/accounts/connect` `{url, name?, contextId?}` | API key | Starts a sign-in a person finishes in an embedded browser |
| `GET /v1/x/accounts/connect/{id}?live=TOKEN` | key or token | The sign-in's state |
| `POST /v1/x/accounts/connect/{id}/done`, `.../cancel` | control token | The person finished, or gave up |
| `GET /v1/x/accounts` | API key | Connected accounts: context, domains, last used; never cookie values |
| `DELETE /v1/x/accounts/{contextId}` | API key | Deletes the account's context and saved sign-in |

A token goes in the `X-OpenBase-Embed-Token` header wherever a header can
be set, on the events, live and sign-in endpoints alike. A browser WebSocket
can't set headers, so it sends the token as a subprotocol: offer
`["openbase.live", "openbase.token." + token]` and the server answers with
`openbase.live`. `EventSource` can send neither, so the URLs in the
response also carry the token as `?token=` (the live endpoints take
`?live=`). OpenBase does not log request URLs; if a proxy in front of it
does, have it drop the `token` and `live` query parameters. An embed token
reaches only the session it was minted for.

At most 10 activity streams can be open at once per token and 50 per session,
on each server (`OPENBASE_EVENT_STREAMS_PER_TOKEN`,
`OPENBASE_EVENT_STREAMS_PER_SESSION`); past that a new stream gets `429`.
A client that stops reading for 10 seconds is disconnected.

## Activity events

Every event has one envelope:

```json
{"v":1,"seq":42,"type":"pointer","time":"2026-11-29T10:00:00.123Z","sessionId":"...","data":{"tab":"T1","action":"click","x":640,"y":400}}
```

`seq` increases by one per event of the session. On SSE it is the event's
`id`, so a browser `EventSource` resumes by itself with `Last-Event-ID`;
any client can pass `?after=SEQ`. The server keeps the last 1000 events of a
session, so a client that was away for longer starts from the oldest one kept.
When the session ends the stream sends `session.ended` and then an `end`
event (WebSocket: close code `4000`); when its token is revoked it sends
`revoked` (`4001`), and when the token reaches the end of its lifetime,
`expired` (`4002`). New optional fields may appear in version 1; ignore what you don't
know. The JSON Schemas are in [spec/events/](../spec/events/).

| Type | Data |
|---|---|
| `step.started` | `stepId`, `tool`, `args`: an MCP tool call began. Typed, run or written text is replaced by its length |
| `step.finished` | the same, plus `durationMs`, `ok`, `error`/`errorCode` (such as `human_in_control`) and `page` (URL, title, status, verdict); secret values masked |
| `pointer` | `tab`, `pageId`, `action` (`move`, `down`, `up`, `click`, `drag`, `scroll`), `x`, `y` in CSS pixels of the page |
| `navigation` | `tab`, `pageId`, `url`, `title`, `status` |
| `tab.opened`, `tab.activated`, `tab.closed` | `tab`, `pageId`, `url`, `title` |
| `dialog.opened`, `dialog.closed` | `tab`, `pageId`, `kind`, `message`; `accepted` |
| `hold.pending`, `hold.resolved` | a [safe action](safe-actions.md) waiting for a person, and its outcome: `actionId`, `status`, `method`, `host`, `summary` |
| `control.changed` | `holder` (`agent` or `human`), `previous`, `by` |
| `tab.owner` | `pageId`, `owner` (`human`, `agent:<name>` or `""`), `previous`, `private`, `by`, `via`, `forced` |
| `annotation.created` | `id`, `pageId`, `by`, `note`, `ref`, `role`, `name`, `path` |
| `session.expiring` | `expiresInMs`, `expiresAt`: about a minute before the session's timeout |
| `session.ended` | `reason`, `status` |
| `account.connected`, `account.failed`, `account.cancelled` | `connectId`, `contextId`, `domains`; `error` |
| `passkey.requested`, `passkey.ended` | a page's [passkey request](passkeys.md) for the person in control: `requestId`, `kind` (`create`, `get`), `rpId`, `origin`, `crossOrigin`, `tab`, `pageId`, `expiresAt`; `outcome` (`completed`, `declined`, `refused`, `expired`, `canceled`, `unanswered`, `failed`) |

`tab` is the id MCP tools show (`t1`); `pageId` is the id of the same tab in
the live view (`GET /live/{id}/pages`, the screencast's `pageId`). Pointer
events come from the agent's mouse actions, so an app can draw the
agent's cursor over a screencast of its own too.

## Control

Either the agent or a person holds the browser; the agent does when a session
starts.

- **Take control.** A control token's page posts `{"holder":"human","by":"Ana"}`
  to `/live/{id}/control` (the element's button does this). The stream sends
  `control.changed`, and the page's mouse and keyboard go to the browser.
- **While a person holds it,** every driving MCP tool (`navigate`, `click`,
  `type`, `fill`, `press`, `tabs open` and the rest) returns at once with
  an error whose text starts `human_in_control:` and whose structured content
  is `{"error":"human_in_control","sessionId","holder","by","since","next":["wait_for_human","retry"]}`.
  Read-only tools (`snapshot`, `screenshot`, `extract`, `session_info`,
  `console_logs`) keep working, so the agent can watch what the person does.
- **The agent waits** with `wait_for_human` and no `handoffId`: it returns
  when the person gives control back (with MCP progress notifications every
  10 seconds), or says the agent already has control. `control_state` and
  `session_info` show the holder.
- **Give back.** The page posts `{"holder":"agent"}`; your server can do the
  same with its key on `/v1/x/sessions/{id}/control`. The stream sends
  `control.changed` and the agent's next call goes through.

A view token can never take control or send input; its `POST` gets `403`.

**Passkeys.** In a session created with `browserSettings.passkeys`, a page's
passkey request goes to the person holding control, who answers it with their
own authenticator from the element's card; while the agent holds control it
is refused. See [passkeys](passkeys.md).

**Other clients are held off too.** While a person holds control, a CDP client
connected through the session's `connectUrl` (Playwright, Puppeteer) gets a
CDP error whose message starts `human_in_control:` for every command that
acts on the page: `Input.*`, `Page.navigate`, `Page.reload`,
`Runtime.evaluate`, `Runtime.callFunctionOn`, DOM changes such as
`DOM.setAttributeValue` or `DOM.setFileInputFiles`, and
`Target.createTarget`/`closeTarget`. Reading commands (`DOM.getDocument`,
`Page.captureScreenshot`, `Target.getTargets`, events) keep working. If
OpenBase cannot check who holds control (its database is unreachable), those
same commands get a CDP error starting `human_in_control_unknown:` with
`data` `"retryable"`: retry after a short wait. A
driving MCP tool that is already running when the person takes control (a
slow `navigate`, `fill`, `record_flow`, `check_page`) stops at its next
step, within about a second, and returns `human_in_control`. The REST API has
no endpoints that act on the page, so there is nothing to hold off there.

## Security model

- **Tokens carry no secrets.** An embed token is signed by the server and
  names one session, a scope and an expiry. It never contains or leads to the
  API key or the session's CDP URL, and the responses that mint it don't
  either.
- **Scopes.** `view`: watch the screen, read the pages list and the events.
  `control`: also send input, take and give back control, and finish or
  cancel a sign-in.
- **Revocation.** `POST /v1/x/sessions/{id}/links/revoke` (or
  `/v1/x/links/revoke` for a whole project) ends every link of the session:
  open event streams and screens close within about a second, and later
  requests get `401`. Ending the session ends them too.
- **Origins.** Pages can embed the live view only from
  `OPENBASE_LIVE_ALLOWED_ORIGINS`; other origins get `403` on the events,
  pages and control endpoints.
- **Expiry and open views.** A token is signed with the lifetime it was
  minted with. An open view renews its token as it polls the pages list, and
  each renewal has the same scope and lasts 15 minutes, but never past that
  lifetime: a `ttlSeconds: 30` token stops working 30 seconds after it was
  minted, renewed or not, and its open streams and screens close then. A
  live-view link (from `GET /v1/sessions/{id}/debug`) lasts 15 minutes and an
  open view can renew it for up to 24 hours. Keep `ttlSeconds` short and mint a
  new token when a page loads.
- **What events say.** `step.started` never carries typed or chosen values;
  `step.finished` masks secret values the call used.

## The `_meta` contract

MCP results carry `_meta.openbase`, so a host app can attach to the session
an agent is using without parsing tool text.

| Result | `_meta.openbase` |
|---|---|
| `session_create`, `session_use` | `sessionId`, `viewerUrl`, `eventsUrl`, `embedToken` (view scope, 15 minutes), `embedTokenExpiresAt` |
| every driving tool | `sessionId` |
| a page that asks to sign in | also `connectRequest`: `{url, reason}`, a hint to offer `account_connect` |

The token in `_meta` is view-only: an app that lets the person take control
mints a control token with its own key. Fields may be added; none will be
removed in this version.

## Connected accounts

A person signs in to a site once inside an embedded browser; the sign-in is
saved to a context of the project, and every session created with that
context starts signed in. It is portable: the context belongs to the project,
not to the app that started the sign-in, so any app or agent with the
project's key can use it.

1. `POST /v1/x/accounts/connect {"url":"https://github.com/login"}` (or the
   MCP tool `account_connect`) starts a session on the sign-in page and
   returns `connectId`, `contextId`, `viewerUrl`, `eventsUrl` and
   `doneUrl` with a control token.
2. Show it with `<openbase-connect viewer-url events-url done-url site>`. The
   element takes control for the person and has **Done** and **Cancel**.
3. On **Done** the sign-in is saved (`pending` → `saving` → `connected`);
   the stream sends `account.connected` with the domains that now have
   cookies, and the element fires `openbase-connected`. **Cancel** sends
   `account.cancelled` and removes a context the sign-in created. A sign-in
   not finished in 30 minutes fails.
4. `GET /v1/x/accounts` (MCP `accounts_list`) lists each account with its
   domains and when it was last used; cookie values never leave the server.
   `DELETE /v1/x/accounts/{contextId}` (MCP `account_delete`) deletes it.

Agents wait for a person with `account_wait connectId=...`. An account is
visible only to its project: another project's key gets `404`.

## The component

`<openbase-browser>` shows the screencast of the active tab, the agent's
cursor with a ripple on each click, a top bar with the URL and control state,
banners (a safe action waiting, an open dialog, the session about to expire,
ended, a person in control), and with `steps` a list of the agent's steps.

| Attribute | |
|---|---|
| `viewer-url`, `events-url` | from the token response or `_meta` |
| `control` | show **Take control** / **Give back**, **Take tab** / **Release tab** when tabs are owned, and **Point** (needs a control token) |
| `steps` | show the step list |
| `person` | the name sent as `by` when taking control |
| `theme` | `light` (default), `dark` or `auto` |

It fires `openbase-event` (each activity event), `openbase-state`
(connection state), `openbase-control` (holder changes) and
`openbase-annotation` (an annotation it sent), and has `setControl(holder)`,
`toggleControl()`, `setTabOwner(pageId, owner)`, `toggleTab()`,
`setPointing(on)` and `annotate({x, y, width?, height?}, note)`. Each tab
shows its owner when tabs are owned. Style it with CSS custom
properties such as `--ob-bg`, `--ob-surface`, `--ob-text`, `--ob-muted`,
`--ob-accent` and `--ob-font`; it loads no fonts. The headless client:

```ts
import { connect } from "@afterfault/openbase-embed";

const conn = connect(eventsUrl, token);
conn.on("step.finished", (e) => console.log(e.data.tool, e.data.ok));
conn.on("control.changed", (e) => console.log("held by", e.data.holder));
await conn.closed; // "ended", "revoked", "unauthorized" or "closed"
```

It reconnects with backoff, resumes from the last `seq` without duplicates,
and stops on `401`, `403` or `404`.

## In a terminal

Three commands show a session live without a web page. The
[Claude Code plugin](claude-code.md) draws its pane with them, and any other
terminal tool can do the same.

| Command | What it prints |
|---|---|
| `openbase embed status [--json]` | the server URL, whether it is reachable, and the running sessions with their dashboard links |
| `openbase embed watch SESSION [--cells COLSxROWS] [--png WIDTH] [--jpeg WIDTH] [--fps N]` | one JSON object per line: `hello` (`graphics`, `server`), `ready` (`viewerUrl`), `page`, `event` (each [activity event](#activity-events)), `frame` (`width`, `height`, and the picture as base64 `png` or `jpeg`, or as character cells: `cols`, `rows`, `cells`), `error`, and `end` (`reason`) when the session ends |
| `openbase embed frame [--cells COLSxROWS] [--png WIDTH] [--jpeg WIDTH]` | one `frame` line for a PNG or JPEG read on stdin, such as a `screenshot` result |

`watch` mints a view token with this machine's key, keeps it in memory and
never prints the key; it sends at most `--fps` frames a second (default 4).
