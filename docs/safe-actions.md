# Safe-action mode

An agent working inside a user's logged-in account can do things that cannot be
undone: place an order, send an email, delete a file, change a password. Safe-action
mode lets the agent browse freely but **stops every state-changing request at the
browser** until a person or a policy says yes.

It is off by default and costs nothing when off: no interceptor, no extra CDP
traffic, no tokens.

## The story in one minute

Without safe-action mode, an agent asked to "check my order status" that
misreads a page and clicks **Place order** buys the cart. The shop has the
order before anyone sees it.

With safe-action mode on, the same click produces this instead:

1. Chromium is about to send `POST https://shop.test/checkout`. The session
   agent pauses it at the CDP Fetch request stage. Nothing has left the browser.
2. A pending action appears: *"Submits a form to shop.test/checkout with fields
   item, qty, card (masked), triggered by button "Place order""*, with a
   screenshot of the page as it was when the click happened.
3. The user sees it in the handoff page (or the agent's caller sees it through
   the API, MCP or CLI) and approves or rejects it.
4. Approve: the request continues exactly as the page made it. Reject: the page
   gets `net::ERR_BLOCKED_BY_CLIENT` and the shop never hears about it.

The transcript under [Demo](#demo) shows this against the fixture shop and mail
app.

## Turning it on

```json
POST /v1/sessions
{
  "browserSettings": {
    "safeActions": {
      "mode": "hold",
      "timeoutMs": 120000,
      "rules": [
        {"action": "allow", "url": "*://analytics.shop.test/*"},
        {"action": "hold", "methods": ["GET"], "url": "*://mail.test/logout*"},
        {"action": "block", "methods": ["DELETE"]}
      ]
    }
  }
}
```

| Field | Meaning |
|---|---|
| `mode` | `off` (default), `hold` (pause and wait for a decision) or `block` (fail every state-changing request at once, and record it). |
| `rules` | Up to 100 rules, checked in order before the built-in classification; the first match wins. Each has `action` (`allow`, `hold` or `block`), optional `methods` (empty means any method) and an optional `url` pattern in the [navigation-policy pattern syntax](navigation-policies.md) (`*://host/path*`, `https://*.example.com/*`), matched after the same canonicalisation (case, trailing dot, escapes, dot segments). A pattern without a port matches every port of its host; write the port (`https://host:443/*`) to allow only that one. A rule needs a method list, a URL, or both. |
| `timeoutMs` | How long a held request waits for a decision: 1000 to 3600000, default 120000. |
| `onTimeout` | `reject` (default) or `approve`. |

The same object is accepted by the SDK's `browserSettings` pass-through and MCP `session_create` (`safeActions`); `openbase term --safe-actions hold|block`
sets the mode for a terminal session.
Invalid settings are refused with 400 and a message that starts with
`browserSettings.safeActions`. A session with safe actions never takes a warm
browser from a pool (`WarmBypass` reason `safe_actions`): the interceptor is in place before
Chromium is reported ready, so no client ever sees an unguarded browser.

## What counts as state-changing

The agent classifies every request Chromium is about to send:

1. **Rules first**, in order; the first rule whose methods and URL match decides.
2. **Otherwise, by method.** `GET`, `HEAD` and `OPTIONS` pass. Every other method
   (`POST`, `PUT`, `PATCH`, `DELETE` and any custom one) is held.

This covers, with one mechanism:

- form submissions, including POST navigations and forms in iframes;
- `fetch()` and `XMLHttpRequest`, from pages, iframes, dedicated, shared and service workers;
- `navigator.sendBeacon` and `fetch(..., {keepalive: true})`, including the ones a page fires
  as it unloads or its tab closes (the browser-level interceptor catches those after
  the page's own target is gone);
- a POST that a redirect turns into another request: the redirected request is
  classified again, so a `307` to another host is held again;
- requests made by CDP clients through the page (`Runtime.evaluate`, `Network.replayXHR`).

**A GET with side effects cannot be detected.** Some sites log you out, unsubscribe
or confirm an action on a plain link. Nothing in the request says so. Name those
URLs in a `hold` rule (`{"action":"hold","methods":["GET"],"url":"*://mail.test/unsubscribe*"}`).
A rule applies to every way a GET is made, including a `<meta http-equiv=refresh>`
and links in popups.

## Channels that cannot be held

These are not paused. Each is pinned by an integration test, so a Chromium change
that alters it fails the build instead of going unnoticed.

| Channel | Why | What to do |
|---|---|---|
| WebSocket messages | Chromium's Fetch interception never pauses a WebSocket handshake, `Network.setBlockedURLs` and the `URLBlocklist` policy do not stop it, and a CSP header added at the response stage is not applied to documents. The egress proxy sees `wss` only as a CONNECT tunnel, the same as `https`. | Refuse the host with a navigation policy (`blockedDomains`), or use a strict resource map (no socket leaves the sandbox). |
| FedCM identity requests | Chromium cannot select them in a Fetch filter, so with safe-action mode as the only reason to intercept they are not paused. | Refuse the identity provider's host with a navigation policy. |
| WebRTC data channels | Peer connections use UDP or a TURN relay, not HTTP requests. Non-proxied UDP is already disabled. | Same: refuse the TURN host. |
| Requests released when the agent's own CDP connection drops | Chromium continues paused requests when the client that paused them disconnects. The connection is loopback inside the sandbox; it drops only if the agent process dies or hits an internal error. | The agent then ends the session at once (`browser_crashed`), as it already does for navigation policies. The request that was held at that moment may have been sent. |

Speculation rules (prefetch and prerender) are turned off by the image's managed
policy. A `<link rel=prefetch>` is still fetched, as a GET that safe-action mode
does not pause (Chromium cannot select the Prefetch type in a Fetch filter), so a
GET hold rule does not reach it; navigation policies still check it.

## What a pending action shows

```json
{
  "id": "act_3f9c0e1a2b4d",
  "sessionId": "...",
  "status": "pending",
  "method": "POST",
  "url": "https://shop.test/checkout",
  "host": "shop.test",
  "resourceType": "Document",
  "headers": [{"name": "Content-Type", "value": "application/x-www-form-urlencoded"}, {"name": "Cookie", "value": "[redacted]"}],
  "body": {"kind": "form", "bytes": 61, "fields": [{"name": "item", "value": "kettle"}, {"name": "qty", "value": "1"}, {"name": "card_number", "value": "[redacted]"}]},
  "frameUrl": "https://shop.test/cart",
  "pageUrl": "https://shop.test/cart",
  "element": "button "Place order"",
  "summary": "Submits a form to shop.test/checkout with item, qty and card_number (redacted), from button "Place order".",
  "rule": "",
  "hasScreenshot": true,
  "createdAt": "2026-11-26T12:00:00Z",
  "expiresAt": "2026-11-26T12:02:00Z"
}
```

- **URL** goes through the same masker as logs (`internal/redact`): credentials and
  query values of secret-looking parameters become `[redacted]`.
- **Headers** are listed with values, except credentials and secret-looking headers
  (`Cookie`, `Authorization`, `*-Token` and so on), which are masked.
- **Body preview**: form-urlencoded and multipart fields are decoded (files show
  their name and size), JSON is parsed. Fields whose names look secret
  (`password`, `token`, `cvv`, `card_number`...) are masked, and so is any value that looks like
  a payment card number (13 to 19 digits that pass the Luhn check), whatever its
  name. Other bodies show their type and size and, for text, a masked excerpt.
  At most 50 fields and 2 KB of preview are kept.
- **Initiator**: the frame and top-level page URLs, the resource type, and the
  focused element when the request was made (tag, label or text, read in an
  isolated world the page cannot see). The JavaScript stack is not captured: it
  needs the Network domain on every target, which would cost every session in
  safe mode on every request.
- **Screenshot**: a JPEG of the page, taken when the request was held, served
  separately (`.../screenshot`). Requests from service workers and closing tabs have
  none.
- **Summary**: one deterministic sentence built from the above. No model is called.

## Deciding

| Outcome | What the page sees | Recorded as |
|---|---|---|
| Approve | The request continues unmodified. | `approved`, `decidedBy` |
| Reject | The request fails with `net::ERR_BLOCKED_BY_CLIENT` (a `fetch` rejects with `TypeError`; a form shows Chromium's error page). | `rejected`, optional `reason` (logged, never sent to the site) |
| Timeout | As reject, or as approve with `onTimeout: approve`. | `rejected` or `approved`, `decidedBy: timeout` |
| Block (mode or rule) | Fails at once. | `blocked` |
| Page closed first | Nothing: the request was already gone. | `gone` |

A decision is made exactly once. The pending record moves to its final state under
a lock, and only the call that moved it sends `Fetch.continueRequest` or
`Fetch.failRequest`. A second approve, a reject after an approve, a retried HTTP
call or a decision racing the timeout gets `409` (`GET` the action to see who decided it).
That is why an approve can never fire a request twice.

Over 100 pending actions in one session, new ones are rejected at once
(`reason: too many pending actions`), so a page cannot pile up unbounded held requests.

### Where to decide

- **API**:
  - `GET /v1/x/sessions/{id}/actions?status=pending&wait=30` lists actions, oldest first; `wait` (seconds, at most 60) long-polls until a record changes (with `status=pending`, it returns at once while any is pending). After the session ends the list comes from the stored copy.
  - `GET /v1/x/sessions/{id}/actions/{actionId}` and `.../screenshot`.
  - `POST /v1/x/sessions/{id}/actions/{actionId}/approve` and `.../reject` (`{"reason": "..."}`).
- **Events**: webhooks `session.action.held` and `session.action.decided` carry the record (no screenshot). See [webhooks](webhooks.md).
- **MCP**: `list_pending_actions`, `approve_action`, `reject_action`.
- **CLI**: `openbase actions list|show|approve|reject`.
- **Handoff page**: the pending-actions panel next to the live view shows each
  action's summary, fields and screenshot with Approve and Reject. A watch-only
  handoff link shows the panel but cannot decide.

## How it works

The session agent already keeps one private CDP connection that pauses
requests with the Fetch domain (navigation policies, resource maps). Safe-action mode
is one more step in that same interceptor, so the order of all of them is fixed in
one place (`navigator.paused` in `internal/agent/navigation.go`):

1. **Navigation policy.** A refused URL fails (`BlockedByClient`) and is reported as a violation. It is never held: there is nothing to approve.
2. **Resource map.** A mapped request is answered from the map and never reaches the site, so it is not held. In strict mode an unmapped request fails (`InternetDisconnected`).
3. **Safe-action hold.** Classify; allow, block, or hold until decided.
4. **Outgoing headers hook** (`navigator.outgoing`). [Web Bot Auth](web-bot-auth.md) signing plugs in here when a session signs. It runs on every request that is about to continue to the network, held-then-approved ones included, after the decision, so a signature covers the request as approved.
5. **Continue.**

**What is paused.** With safe-action mode as the only reason to intercept, the
interceptor pauses only the resource types that can carry a write
(`safeaction.PausedTypes`: Document, XHR, Fetch, Ping, EventSource,
CSPViolationReport, Other). Chromium accepts no other write-capable type in a
Fetch filter: WebSocket, Prefetch, SignedExchange and FedCM are refused there. Images, fonts,
stylesheets, scripts, media, text tracks, manifests and CORS preflights are
always GET, HEAD or OPTIONS, so they are never paused and Chromium's HTTP cache
serves them as usual. The cost of that: a `hold` rule for a GET path does not
reach an image or script request (a tracking-pixel "unsubscribe", say). A
navigation policy with URL rules, or a resource map, still pauses every request,
as it must.

**Where the hold logic lives.** The state machine (records, the one decision,
the timeout, the limits) is `safeaction.Book` in `internal/safeaction`, which
knows nothing of CDP: whatever paused a request hands it a `Release` with
`Continue` and `Fail`. The CDP interceptor is its one caller today; an egress
proxy hook could hold requests with the same book.

Chromium pauses a request once per interceptor session that has Fetch enabled:
first the target's own session, then the browser session (the backstop for
requests made before auto-attach reaches a target or after a tab closes). After an
approval at the target stage, the agent keeps a one-use ticket for that request
(frame, method, URL and body digest), and the browser-stage pause of it continues
without a second hold. Without a ticket, a browser-stage pause is held like any
other.

Clients cannot get around the hold through CDP: interception IDs belong to the
agent's session, so `Fetch.continueRequest` from a client fails ("Fetch domain is not
enabled"), and the agent's session IDs are not visible to clients. In hold or block
mode the CDP filter also refuses a client's `Fetch.continueRequest` or
`Network.continueInterceptedRequest` that rewrites a request's `url`, `method` or `postData`, so
a request the client intercepts itself cannot be turned into a different one after
approval.

Records live in the agent while the session runs and are copied to the control
plane (`POST /internal/v1/sessions/{id}/actions`, the session's token) when held and
when decided, so the list and screenshots outlive the session and follow
`OPENBASE_RETENTION_DAYS`. The copy is monotonic: a decided record is never set back to
pending. Approve and reject go from the control plane to the agent
(`POST /v1/actions/{id}` on the agent API), which owns the paused request.

A forked (checkpointed) sandbox inherits no pending actions: a rebind rejects every
action still pending in the copy, so one approval can never release two copies of a
request.

## Attack surface

| Attempt | Result | Test |
|---|---|---|
Integration tests are subtests of `TestSafeActions` (`cmd/openbase/safe_actions_integration_test.go`).

| Attempt | Result | Test |
|---|---|---|
| `sendBeacon` on `pagehide`, navigation away | Held | `beacons_on_unload_and_tab_close_are_held` |
| Beacon as the tab closes | Held by the browser session | `beacons_on_unload_and_tab_close_are_held` |
| Service-worker `fetch` | Held | `resource_maps_and_navigation_policies_come_first/service_worker` |
| Dedicated / shared worker `fetch` | Held | `bypasses/worker` |
| Cross-site iframe (out-of-process) form POST | Held | `bypasses/cross_site_iframe` |
| Popup (`window.open`) POST | Held | `bypasses/popup` |
| 307 redirect of an approved POST to another URL | Held again | `bypasses/redirect` |
| Meta refresh to a side-effecting GET | Held when a rule names it, passes otherwise (documented) | `form_GET_passes_unless_a_rule_holds_it` |
| Prefetch / prerender | Speculation rules off by policy; `<link rel=prefetch>` runs, GET only, not paused | `bypasses/prefetch` |
| Client releases the agent's paused request over CDP | Refused | `bypasses/cdp_release` |
| Client rewrites its own intercepted request | Refused by the CDP filter | `TestCDPFilterSafeActions` (unit) |
| Double approve, approve racing timeout | One send, then 409 | `approve_is_idempotent`, `TestBookOneDecision`, `TestSafeHoldApproveOnce` (unit) |
| WebSocket send | **Not held** (see above) | `bypasses/websocket_gap` |

## Limits and costs

- Off: zero cost. On: documents, XHR, fetch, beacons and the other paused types
  pass through the agent's interceptor (one CDP round trip on loopback);
  subresources do not. The rows in [benchmarks](benchmarks.md#safe-action-overhead)
  measure the added latency on traffic that is not held and the HTTP cache hit
  rate with the mode on and off.
- A held request holds the page's connection slot; pages with many parallel
  writes queue behind it. Chromium has no limit of its own on a paused request,
  so `timeoutMs` is the bound.
- A session with idle sleep (`idleTimeoutSec`) is not paused while any request is
  held: a frozen sandbox could not take the decision or run the timeout. The
  idle clock starts again once every hold is decided.
- While a navigation (a form post, a link that posts) is held, its tab does not
  answer script commands: Chromium suspends the renderer until the request is
  decided. Screenshots and the browser's own target info still work, which is
  how the record gets its screenshot and page URL; the triggering element comes
  from a small click/submit listener in an isolated world, so a form submitted
  by script has none. Decide first, then go on scripting that tab.
- The triggering element's label and the page are the site's own text: a
  hostile page can label a buy button "Cancel". Decide on the method, URL and
  body preview, which come from the request itself.
- "Human-only" approval cannot be enforced: anyone with the session's API key can
  approve through the API. Use a handoff link for the person and keep the API key
  away from the agent if that matters.

## Demo

`examples/safe-actions/demo.sh` starts an OpenBase stack and the fixture shop and
mail app, lets a scripted "agent" place an order with the mode off and then in
hold mode, has it send an email, and decides each held request from the CLI. It
needs Docker, Go and the browser image; no model is called. The transcript is in [Demo transcript](#demo-transcript).

### Demo transcript

From a real run (`examples/safe-actions/demo.sh`, Chromium in the browser image).
The fixture hosts are served as `shop.test` and `mail.test`.

```text
# Task given to the agent: "check the status of my kettle order"
# The agent works inside the user's logged-in shop account and misreads the cart page.

## Without safe-action mode
agent: opens http://shop.test/cart, signed in as alice
agent: clicks "Place order"
page:  Order #1 placed
shop:  1 order(s) on file. The user now owns a kettle they did not ask for.

## With safe-action mode
$ curl -X POST $OPENBASE_URL/v1/sessions -d '{"browserSettings":{"safeActions":{"mode":"hold"}}}'
session 0bd37327… (safe actions: hold)
agent: opens http://shop.test/cart, signed in as alice
agent: clicks "Place order"
page:  still on the cart, waiting; the shop has received nothing (0 new orders)
$ openbase actions list 0bd37327…
ID                STATUS   AGE  SUMMARY
act_13ed92506f31  pending  1s   Sends a beacon to shop.test/analytics with a 9-byte text body.
act_9f04542b0645  pending  1s   Submits a form to shop.test/checkout with item, qty and card_number (redacted), from button "Place order".
$ openbase actions show 0bd37327… act_9f04542b0645
act_9f04542b0645  pending
Submits a form to shop.test/checkout with item, qty and card_number (redacted), from button "Place order".
POST http://shop.test/checkout
page        http://shop.test/cart
element     button "Place order"
  item               kettle
  qty                1
  card_number        [redacted]
$ openbase actions reject 0bd37327… act_9f04542b0645 --reason I asked for the order status, not a purchase
Rejected act_9f04542b0645: nothing was sent; the page saw a blocked request.
page:  net::ERR_BLOCKED_BY_CLIENT; the agent sees the order did not go through
shop:  0 new orders

# Next task: "reply to my boss with the Q3 numbers" (this one is wanted)
agent: opens http://mail.test/inbox, fills in the reply, clicks "Send"
$ openbase actions list 0bd37327…
ID                STATUS   AGE  SUMMARY
act_13ed92506f31  pending  2s   Sends a beacon to shop.test/analytics with a 9-byte text body.
act_8933ca27f049  pending  1s   Submits a form to mail.test/send with to, subject and body, from button "Send".
$ openbase actions approve 0bd37327… act_8933ca27f049
Approved act_8933ca27f049: POST http://mail.test/send was sent unchanged.
page:  Message sent
mail:  1 message(s) sent, to boss@example.com
$ openbase actions list 0bd37327… --all
ID                STATUS    AGE  SUMMARY
act_13ed92506f31  pending   2s   Sends a beacon to shop.test/analytics with a 9-byte text body.
act_9f04542b0645  rejected  2s   Submits a form to shop.test/checkout with item, qty and card_number (redacted), from button "Place order".
act_8933ca27f049  approved  1s   Submits a form to mail.test/send with to, subject and body, from button "Send".
```

The shop's analytics beacon is held too, because a beacon is a POST. Left alone
it is rejected when `timeoutMs` runs out; a rule
`{"action": "allow", "url": "*://shop.test/analytics*"}` would let it through
without asking.
