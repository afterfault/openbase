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
   shows a "Request blocked" page and the shop never hears about it.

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
| `onTimeout` | `reject` (default) or `approve`. Every pending record carries it, and the panel, MCP and CLI say which one will happen. `approve` is refused with 403 when the project has a [minimum](#project-minimum) that does not allow it. |
| `screenshots` | `true` (default) takes a screenshot of the page with each held request; `false` takes none (see [What a pending action shows](#what-a-pending-action-shows)). |
| `mandates` | Up to 10 [mandate](mandates.md) IDs: a held payment whose amount is read from structured data is approved when one of them covers it, the budget charged first; anything else is held as usual. Only with `mode` `hold`, and not with `onTimeout` `approve`. |
| `mcpApprove` | `false` (default): MCP's `approve_action` refuses, so an agent driving the session over MCP cannot approve its own held requests; it can list and reject them. `true` lets it approve, unless the project has a [minimum](#project-minimum) that does not allow it (403). |

The same object is accepted by the SDK's `browserSettings` pass-through and MCP `session_create` (`safeActions`); `openbase term --safe-actions hold|block`
sets the mode for a terminal session.
Invalid settings are refused with 400, and settings the project's
[minimum](#project-minimum) does not allow with 403; both messages start with
`browserSettings.safeActions`. A session with safe actions never takes a warm
browser from a pool (`WarmBypass` reason `safe_actions`): the interceptor is in place before
Chromium is reported ready, so no client ever sees an unguarded browser.

## Project minimum

Everything above is chosen by whoever creates the session. That is usually the
agent, holding the project API key, so on its own a session setting cannot be the
line: the agent can create its next session with no `safeActions`, with `mode:
off`, with an `allow` rule for every URL, with `onTimeout: approve`, or with
`mcpApprove: true` and approve its own requests over MCP.

A project's **minimum hold policy** is set by the operator, never with a project
API key: with the [admin API](admin-api.md#minimum-hold-policy) for one project, or
with `OPENBASE_SAFE_ACTIONS_MINIMUM` for every project that has no minimum of its
own ([configuration](configuration.md)). Every session of the project gets the
minimum merged with what its request asks for, and the request can only tighten it.

| Field | Meaning |
|---|---|
| `mode` | Required. `off`: sessions choose their own holds (the two settings below still apply). `hold` or `block`: every session holds (or blocks) at least what this policy would, whatever its request says. |
| `rules` | Optional, `hold` and `block` only: the minimum's own rules, in the [session rules' form](#turning-it-on). An `allow` rule here is the operator's exemption (an analytics endpoint, say). |
| `allowMcpApprove` | `false` (default): a session created with `mcpApprove: true` is refused with 403. |
| `allowOnTimeoutApprove` | `false` (default): a session created with `onTimeout: approve` is refused with 403. |

How a session request meets a minimum in mode `hold` or `block`:

| Session request | Result |
|---|---|
| No `safeActions`, or `mode: off` | The session gets the minimum: its mode and rules, timeout 120 s, `onTimeout: reject`. |
| Its own policy | It keeps its policy, and every request gets the stricter verdict of the session's policy and the minimum's (block over hold over allow). Its rules can add holds and blocks, but an `allow` rule cannot release a request the minimum holds. The record's `rule` is `minimum` or `minimum.rules[N]` when the minimum decided. |
| `mcpApprove: true` or `onTimeout: approve` | 403 unless the minimum allows it. |
| A `minimum` field of its own | 400: only the operator sets it. |

The minimum applies to every way a session starts: `POST /v1/sessions`, MCP
`session_create`, the SDKs, live forks and checkpoint forks. A session keeps the
policy it started with, so a changed minimum applies to sessions created after
the change. A stored minimum that a later release no longer accepts stops new
sessions of the project with 409 rather than letting them start without it.

A checkpoint fork restores its source's browser, so it gets the source
session's own policy with the project's current minimum on top, and the
restored session agent enforces that from the fork's start. A fork that the
restored browser cannot hold with is refused rather than started on the
source's policy: 403 when the minimum holds and the source session held
nothing, or when the source's own settings (`mcpApprove`, `onTimeout: approve`)
fall below the minimum, and a failed fork when the minimum holds GET requests
that the source's interceptor did not pause. Start a new session or a live fork
instead.

The session image enforces the minimum. One older than the control plane does
not, so a session with a minimum does not start on it: the create fails with
a reason saying to update the session image.

**Default.** Without a minimum (no admin setting and no
`OPENBASE_SAFE_ACTIONS_MINIMUM`), sessions choose their own holds exactly as
before, so existing integrations keep working. `openbase up` says so when it
starts a stack.

**Locking it down.** To require holds in every session of a project and keep
approvals with people:

```sh
curl -s -X PUT -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" \
  -d '{"mode":"hold"}' http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT/safe-actions
```

For every project of a server at once, start it with
`OPENBASE_SAFE_ACTIONS_MINIMUM='{"mode":"hold"}'`. A minimum of `{"mode":"off"}`
holds nothing itself but still stops sessions from approving their own requests
over MCP or on timeout. In mode `hold` every form post, sign-in included, waits
for a decision; exempt what needs no person with `allow` rules in the minimum.

The minimum covers what a session is created with. It does not change who can
decide: any API key of the project can still approve a held request through the
API (`POST .../actions/{actionId}/approve`), so an agent that can make that call with its key can approve there.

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
A rule applies to every way a GET is made: links, a `<meta http-equiv=refresh>`,
popups, and subresources (images, scripts, stylesheets, `<link rel=prefetch>`).
A rule that can hold a GET, HEAD or OPTIONS request makes the interceptor pause
every request type (see [How it works](#how-it-works)).

**Method overrides.** A request whose `X-HTTP-Method-Override`, `X-HTTP-Method`
or `X-Method-Override` header, or `_method` query parameter, asks the site to
treat it as another method is classified as the stricter of the two, and the
record carries a warning saying so. A client's `Fetch.continueRequest` that adds
one of those headers is refused (see below).

## Channels that cannot be held

These are not paused. Each is pinned by an integration test, so a Chromium change
that alters it fails the build instead of going unnoticed.

| Channel | Why | What to do |
|---|---|---|
| WebSocket messages | Chromium's Fetch interception never pauses a WebSocket handshake, `Network.setBlockedURLs` and the `URLBlocklist` policy do not stop it, and a CSP header added at the response stage is not applied to documents. The egress proxy sees `wss` only as a CONNECT tunnel, the same as `https`. | Refuse the host with a navigation policy (`blockedDomains`), or use a strict resource map (no socket leaves the sandbox). |
| FedCM identity requests | Chromium cannot select them in a Fetch filter, so with safe-action mode as the only reason to intercept they are not paused. | Refuse the identity provider's host with a navigation policy. |
| WebRTC data channels | Peer connections use UDP or a TURN relay, not HTTP requests. Non-proxied UDP is already disabled. | Same: refuse the TURN host. |
| Requests released when the agent's own CDP connection drops | Chromium continues paused requests when the client that paused them disconnects. The connection is loopback inside the sandbox; it drops only if the agent process dies or hits an internal error. A page cannot drop it: the interceptor's connection never enables `Runtime` or `Page`, so no console message or page event reaches it, and the click watcher runs on a connection of its own (a page that floods that one costs only element labels). A page can still exhaust its browser's memory (a console message of tens of megabytes can be enough within a small session memory limit): Chromium is then killed and the session ends as a crash, and its paused requests die with it. | The agent then ends the session at once (`browser_crashed`), as it already does for navigation policies. The request that was held at that moment may have been sent. |

Speculation rules (prefetch and prerender) are turned off by the image's managed
policy. A `<link rel=prefetch>` is still fetched, as a GET. Without a GET hold
rule it is not paused (Chromium cannot select the Prefetch type in a Fetch
filter); with one, every request is paused and the rule holds it. Navigation
policies check it either way.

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
  At most 50 fields and 2 KB of preview are kept; `fieldsOmitted` counts the
  fields left out, and the summary says "and N more fields". A JSON body with
  more after its first value, or a form body containing `;` (which some servers
  also split on), sets `trailingData`, shown as a warning: the server may read
  fields the preview does not list.
- **What is not shown**: `headersOmitted` counts headers past the listed ones,
  and `warnings` lists what the request asks of the site beyond its method and
  URL (a method override, say). The live panel shows every listed field and
  header (behind "N more"); MCP's text lists them all.
- **Initiator**: the frame and top-level page URLs, the resource type, and the
  focused element when the request was made (tag, label or text, read in an
  isolated world the page cannot see). The JavaScript stack is not captured: it
  needs the Network domain on every target, which would cost every session in
  safe mode on every request.
- **Screenshot**: a JPEG of the page, taken when the request was held, served
  separately (`.../screenshot`) and kept for the retention period. It shows the
  page as it looks, so what is typed in it, a card number included, is in the
  picture: the masking above covers the record, not the screenshot. A held
  navigation suspends the page's scripts, so values cannot be hidden before the
  capture. Set `"screenshots": false` to take none. Requests from service
  workers and closing tabs have none.
- **Describing**: `"describing": true` while the initiator and the screenshot
  are still being read, for up to about two and a half seconds after the hold. The record then
  changes once more, so the live panel enables Approve, and `openbase actions
  approve` answers, only after that. A decision over the API does not have to
  wait unless it names the record (`shownDigest`).
- **Summary**: one deterministic sentence built from the above. No model is called.
- **Transaction**: in a session with [mandates](mandates.md), a payment whose
  amount was read from the request's structured data (`kind`, `source`,
  `origin`, `amount`, `currency`, and `x402` for an x402 payment); the
  summary ends with "It pays 42.50 USD (checkout-json).". A request that looks
  like a payment whose amount is ambiguous gets a warning instead.

## Deciding

| Outcome | What the page sees | Recorded as |
|---|---|---|
| Approve | The request continues unmodified. | `approved`, `decidedBy` |
| Reject | A page or frame load (a form post, a link) is answered with a `403` "Request blocked" page that says the request was stopped and nothing was sent; the site is never contacted. Any other request fails with `net::ERR_BLOCKED_BY_CLIENT` (a `fetch` rejects with `TypeError`). | `rejected`, optional `reason` (logged, never sent to the site) |
| Timeout | As reject, or as approve with `onTimeout: approve`. | `rejected` or `approved`, `decidedBy: timeout` |
| Block (mode or rule) | Fails at once. | `blocked` |
| Page closed first | Nothing: the request was already gone. | `gone` |
| Session ended first (closed, failed, lost, or its replica died) | The request fails, or nothing when the browser is already gone. | Before the end is recorded, the control plane seals the agent: every pending action is `rejected` (`decidedBy: session_end`) and new holds are refused, so no timer approves a request after the end. What an agent left pending because it could not be reached is closed by the control plane about 30 seconds after the session ends: `rejected`, or `gone` with `onTimeout: approve` (the request can no longer be sent), `decidedBy: session_end`. Either way `session.action.decided` is sent once for each. |

A decision is made exactly once. The pending record moves to its final state under
a lock, and only the call that moved it sends `Fetch.continueRequest` or
the refusal (`Fetch.failRequest`, or the blocked page for a page load). A second approve, a reject after an approve, a retried HTTP
call or a decision racing the timeout gets `409` (`GET` the action to see who decided it).
That is why an approve can never fire a request twice.

Over 100 pending actions in one session, new ones are rejected at once
(`reason: too many pending actions`), so a page cannot pile up unbounded held requests.

### Where to decide

- **API**:
  - `GET /v1/x/sessions/{id}/actions?status=pending&wait=30` lists actions, oldest first; `wait` (seconds, at most 60) long-polls until a record changes (with `status=pending`, it returns at once while any is pending). After the session ends the list comes from the stored copy.
  - `GET /v1/x/sessions/{id}/actions/{actionId}` and `.../screenshot`.
  - `POST /v1/x/sessions/{id}/actions/{actionId}/approve` and `.../reject` (`{"reason": "..."}`). An approve may name the record it approves, `{"shownDigest": "..."}` from the record as served; a record that changed since is refused with `409` ([receipts](receipts.md#what-an-approval-names)). A held request's fields are fixed once stored.
- **Events**: webhooks `session.action.held` and `session.action.decided` carry the record (no screenshot). See [webhooks](webhooks.md).
- **MCP**: `list_pending_actions`, `decide_action` (`decision=approve|reject`; approving only with `mcpApprove: true`), and the older `approve_action` and `reject_action`. An action whose request is held does not wait for the decision: `click`, `press`, `navigate` and the other page tools return within about a second with `request held: <action id> (<method> <url>), awaiting a decision; ...` and when it will time out. `record_flow` stops at the first step whose page load is held and returns the held line, `recorded N of M steps` and the recording up to that step. While a held page load is pending, page tools on that session refuse and name the action. The connection remembers what it was told is held, and the next call to the session reports what became of it: a timeout (`... timed out with no decision and was rejected: nothing was sent`) or a decision made elsewhere.
- **CLI**: `openbase actions list|show|approve|reject`.
- **Local mode**: the local browser daemon holds every tab it runs as the person's own policy file (`~/.openbase/local/safe-actions.json`, the same object; without it nothing is held) says, `openbase b` sessions included. A local session's `safeActions` can only make that stricter: its `mcpApprove` and `onTimeout: "approve"` apply only when the person's file allows them. `openbase b pending [--all]` lists the holds; `openbase b approve <id>` and `reject <id>`, and `approve_action` when allowed, open a confirmation page on the machine's screen, where the person decides. The agent can always reject. Local records are kept in memory only, with no screenshots, element labels, webhooks or receipts. See [local mode](local-mode.md#safe-actions).
- **Receipts**: when the project has a Web Bot Auth key, each approval a person
  makes (API, live view or handoff link) gets a signed [receipt](receipts.md)
  once the site answers, with the order ID when one can be found:
  `openbase receipts list|show|verify|delete`.
- **Handoff page**: the pending-actions panel next to the live view shows each
  action's summary, fields and screenshot with Approve and Reject. On a link
  the agent made, Approve needs a project API key unless the session has
  `mcpApprove`. So does the session's signing key where the project's
  `evaluate` setting hands it to the agent. A watch-only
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

**What is paused.** With safe-action mode as the only reason to intercept, and
no rule that can hold a GET, HEAD or OPTIONS request, the interceptor pauses
only the resource types that can carry a write
(`safeaction.PausedTypes`: Document, XHR, Fetch, Ping, EventSource,
CSPViolationReport, Other). Chromium accepts no other write-capable type in a
Fetch filter: WebSocket, Prefetch, SignedExchange and FedCM are refused there. Images, fonts,
stylesheets, scripts, media, text tracks, manifests and CORS preflights are
always GET, HEAD or OPTIONS, so they are never paused and Chromium's HTTP cache
serves them as usual. A rule that can hold those methods (a `hold` or `block`
rule with GET, HEAD or OPTIONS, or with no methods) makes it pause every
request, so the rule also reaches an image, script, stylesheet or prefetch (a
tracking-pixel "unsubscribe", say); each request then takes one loopback round
trip. A navigation policy with URL rules, or a resource map, also pauses every
request, as it must.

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
`Network.continueInterceptedRequest` that rewrites a request's `url`, `method` or `postData`,
or adds a method-override header, so
a request the client intercepts itself cannot be turned into a different one after
approval.

Records live in the agent while the session runs and are copied to the control
plane (`POST /internal/v1/sessions/{id}/actions`, the session's token) when held and
when decided, so the list and screenshots outlive the session and follow
`OPENBASE_RETENTION_DAYS`. The copy is monotonic: a decided record is never set back to
pending. A record the control plane cannot take is sent again until it lands (one it
refuses with a 4xx is dropped), and each goes to the session it was queued for, even
when a fork rebinds in between. The queue lives in the agent's memory, so "until it
lands" holds only while the sandbox runs: records still queued when the sandbox is
lost or the agent crashes are lost with it, and the control plane then closes what it
still has as pending about 30 seconds after the session ends. Approve and reject go from the control plane to the agent
(`POST /v1/actions/{id}` on the agent API), which owns the paused request.

A forked (checkpointed) sandbox inherits no pending actions. Before the snapshot the
control plane seals the agent (`POST /v1/x/seal`): every pending action is rejected
(`decidedBy: checkpoint`), new holds are refused, and the seal waits up to 5 seconds
until no decision is still being released, approved requests have reached the browser
stage (a fork would inherit their tickets), and every record is stored (the snapshot
ends the source sandbox, and with it whatever the agent had not yet reported). If that
does not happen, the checkpoint fails with `409` and the session goes on; a failed
snapshot lifts the seal too. A Fetch continue or fail that Chromium does not answer
within 10 seconds counts as `gone`, so a hung page cannot hold checkpoints off for ever.
While the checkpoint's seal is on, the records of refused holds are kept back rather
than reported: in a fork that has not rebound yet they would be filed under the
parent. Lifting the seal after a failed checkpoint reports them; a fork drops them.
The fork's rebind fails anything still in its copy, starts with no records, and only
after its new identity is in place lifts the seal, so one approval can never release
two copies of a request, no copied timer can release one, and nothing the fork does is
filed under its parent. Lifting a seal (`{"sealed": false}`) works only on a
checkpoint's seal: a session end's seal stays, and the call answers `409`.

A live checkpoint (the [Firecracker runtime](runtimes/firecracker.md#checkpoint-and-fork),
and with it a live fork there) leaves its source running, so its seal rejects nothing:
the control plane seals with `{"sealed": true, "by": "checkpoint", "ifIdle": true}`, and
the agent checks for pending actions and seals in one step under its book's lock. While
any action is pending, it seals nothing and answers `412` naming them; the checkpoint
or fork fails with `409` and the pending actions stay pending. Decide them, then
fork. A hold that arrives after the seal is refused until the seal is lifted, after
the snapshot is written. An agent that does not list the `seal-if-idle` capability
would reject what is pending, so the control plane refuses a live checkpoint on it
before sealing.

## What is formally checked

`spec/tla/SafeAction.tla` is a TLA+ model of the hold protocol, checked with TLC in CI
(the `tla-check` job; run `spec/tla/check.sh` locally). Each action names the Go
function it models. Its actors: a page that sends requests (two, one of them seen only
at the browser stage), the interceptor, approvers (the API and handoff page, and MCP with
or without `mcpApprove`) whose answers can be lost, the timeout, a closed page, session
end (clean or lost, replica death included), the control plane's sweep after its grace,
the agent's report queue (sent in any order, failing, retried), the decided webhook,
browser-stage tickets, a checkpoint (seal, failed checkpoint, a snapshot that ends the
source) and its fork, whose own page makes requests before and after its rebind, and an
agent crash.

| Property | Meaning |
|---|---|
| `NoDoubleSend` | A held request is sent at most once, across a session and its fork. |
| `NoSendWithoutApproval` | A held request is sent only after an approval (a person or `onTimeout: approve`). |
| `NoSendAfterReject` | A rejected action's request is never sent. |
| `NoSendAfterSessionEnd` | Nothing approves a request after its session has ended. |
| `DecidedOnce` | Each action gets one decision, in every copy of the agent; a decided record names who decided, and a later decision gets the error. |
| `WebhookOnce`, `WebhookEventually` | `session.action.decided` is sent once per stored action, and in the end it is sent. |
| `NoCrossRelease` | A decision reaches only the session (and project) it was made for; a session's stored records are all made by its own copy of the agent (the source for the parent, the rebound fork for the fork), so none lands under the other. |
| `RecordMatchesSent` | The request sent is the one the record describes (same digest), tickets with equal keys included. |
| `StoredTrue` | A stored `rejected` or `gone` action was never sent. |
| `EventuallyClosed` | Every stored action leaves pending. |
| `BoundedAwake` | No hold stays pending in a running agent: its timer ends it. |

The models: `SafeAction.cfg` (136,727 distinct states, with one agent crash and two
projects), `SafeActionLive.cfg` (the liveness properties on a smaller model: one approver, one
project, no crash; 21,918 states), `SafeActionReject.cfg` (`onTimeout: reject`, MCP may
approve; 117,982), `SafeActionTickets.cfg` (two identical requests share a ticket key;
25,088) and `SafeActionExpiry.cfg` (a ticket expires before its browser-stage pause;
31,983). Measured: `check.sh` ran all twelve models (these five and the seven below) in
45 seconds on an 8-core Linux server, with the JRE and TLC already downloaded.
`check.sh` also runs `MandateBudget.tla`, the budget accounting of
[mandates](mandates.md#what-is-formally-checked), and its two bug models.
Each `Bug*.cfg` is the code before a fix and must still fail, which shows the model
catches it:

| Model | Bug TLC found | Fix |
|---|---|---|
| `BugForkTimer.cfg` | A checkpoint's fork copied a held request with its timer, and the timer released it in the fork; a fork's own hold, too, could be approved by its timer after the parent ended. | Seal before the snapshot. |
| `BugEndTimer.cfg` | A timer approved a held request after the session ended. | Seal before the end is recorded. |
| `BugDroppedReport.cfg` | A report that failed five times was dropped, and the sweep then closed a sent request as `gone`. | Retry it until it lands. |
| `BugReportIdentity.cfg` | A report queued before a fork's rebind was posted as the fork. | Post as the session it was queued for. |
| `BugCheckpointReports.cfg` | The seal answered with records still queued; the snapshot ended the source with them, and the sweep closed a sent request as `gone`. | The seal waits until every record is stored. |
| `BugForkCopy.cfg` | Before its rebind, a fork's page made a request and its refused record was filed under the parent. | Hold such records back; the fork drops them. |

`GapCrashRelease.cfg` must fail too: it is the documented gap in the table above, where
a dropped agent connection lets Chromium continue held requests.

Not covered: what Chromium does inside (the model trusts that a paused request stays
paused until continued or failed, and pauses once per stage), exact CDP messages and
their timing, HTTP and database failures beyond lost and repeated messages, record
contents other than the digest, the 1,000-record and 100-pending limits, and more than
two requests or one fork, and an agent crash in a fork before its rebind (it would
restart with no seal and the parent's identity). A report delivered twice is not modelled as a step of its own:
the store write is monotonic and idempotent, so a second copy changes nothing.

## Attack surface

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
| Image, stylesheet, script or prefetch GET to a held path | Held when a rule names it | `a_GET_hold_rule_covers_every_resource_type` |
| Prefetch / prerender | Speculation rules off by policy; `<link rel=prefetch>` runs, GET only, not paused without a GET rule | `bypasses/prefetch` |
| Method override (header or `_method`) | Classified as the stricter method, with a warning | `TestMethodOverride` (unit) |
| Hold still pending when the session ends | Rejected by the agent's seal first; closed once by the control plane if the agent is gone | `ending_the_session_rejects_its_holds_first`, `a_hold_left_at_session_end_is_closed_once`, `TestSafeActionsClosedAtSessionEnd`, `TestSafeSealRejectsAndRefuses` (unit) |
| Timer or approval released in a checkpoint's fork | Sealed before the snapshot | `TestCheckpointSealsSafeActionsFirst`, `TestSafeCheckpointSealWaitsForApprovedRequests`, `TestSafeCheckpointSealWaitsForRelease` (unit) |
| A live checkpoint rejecting what its running source still holds | The seal checks and seals in one step, and refuses while anything is pending | `TestBookSealIfIdle`, `TestSafeLiveCheckpointSealKeepsHeldRequests`, `TestLiveForkKeepsTheSourcesHeldRequests` (unit) |
| Records lost with the checkpointed source, or filed under the parent by its fork | The seal waits for every record; a sealed fork reports nothing as its parent | `TestSafeCheckpointSealWaitsForReports`, `TestSafeSealedForkReportsNothingAsItsParent`, `TestSafeUnsealReportsHeldBackAndKeepsSessionEnd` (unit) |
| Client releases the agent's paused request over CDP | Refused | `bypasses/cdp_release` |
| Client rewrites its own intercepted request | Refused by the CDP filter | `TestCDPFilterSafeActions` (unit) |
| Double approve, approve racing timeout | One send, then 409 | `approve_is_idempotent`, `TestBookOneDecision`, `TestSafeHoldApproveOnce` (unit) |
| WebSocket send | **Not held** (see above) | `bypasses/websocket_gap` |
| Agent creates its next session with no holds, `mode: off`, an allow-everything rule, `onTimeout: approve` or `mcpApprove` | Held, or refused with 403, once the operator sets a [minimum](#project-minimum) | `TestSafeActionsMinimum`, `TestEffective`, `TestFloorIsTheStricterOfTwo` (unit) |
| Agent changes the minimum with the project key | 401: admin key only | `TestSafeActionsMinimum` |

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
  idle clock starts again once every hold is decided. Holds keep it awake for at
  most 65 minutes (the longest `timeoutMs` and a margin) after a client's last
  activity, so a page that keeps making held requests cannot keep it awake
  forever.
- While a navigation (a form post, a link that posts) is held, its tab does not
  answer script commands: Chromium suspends the renderer until the request is
  decided. Screenshots and the browser's own target info still work, which is
  how the record gets its screenshot and page URL; the triggering element comes
  from a small click/submit listener in an isolated world, so a form submitted
  by script has none. Decide first, then go on scripting that tab.
- The triggering element's label and the page are the site's own text: a
  hostile page can label a buy button "Cancel". Decide on the method, URL and
  body preview, which come from the request itself.
- "Human-only" approval cannot be enforced against an agent that has the
  project's API key: anyone with it can approve through the API. Keep the key
  away from the agent if that matters. A link the agent made for a person
  (`handoff`, `account_connect`) reaches the agent too, so in a session without
  `mcpApprove` the page asks for a project API key before it approves. A handoff
  made over the REST API does not ask, so don't pass its link to the agent.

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
page:  "Request blocked"; the agent sees the order did not go through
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
