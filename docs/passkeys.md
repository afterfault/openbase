# Passkeys

Sites that sign in with passkeys need an authenticator: Touch ID, Windows
Hello, a phone or a security key. A session's browser runs in the cloud and
has none, so a passkey sign-in there fails. With
`browserSettings.passkeys: true`, OpenBase relays each passkey request a page
makes to the person in control, who answers it with their own authenticator
from the page that embeds the live view.

```bash
curl -X POST "$OPENBASE_URL/v1/sessions" -H "X-BB-API-Key: $OPENBASE_API_KEY" \
  -H 'Content-Type: application/json' -d '{"browserSettings":{"passkeys":true}}'
```

`session_create` takes `passkeys: true` too.

## How it works

1. The session's Chromium runs a relay extension that holds every WebAuthn
   request (`chrome.webAuthenticationProxy`). A session whose own extension
   asks for `webAuthenticationProxy` does not start: only one extension can
   hold the proxy.
2. A page calls `navigator.credentials.create()` (register a passkey) or
   `.get()` (sign in). OpenBase checks who holds [control](embed.md#control):
   - **The agent:** the request is refused at once. The page gets
     `NotAllowedError`, as when a person closes a passkey prompt, and the
     activity stream sends `passkey.ended` with outcome `refused`.
   - **A person:** the stream sends `passkey.requested` with the site (`rpId`),
     the page's origin and the tab. The account name of a new passkey is not
     in the stream, which watch-only links read and the server stores: the
     card reads it with the request.
3. `<openbase-browser>` shows a card with those details and a countdown:
   **Use my passkey** or **Deny**.
4. **Use my passkey** reads the request's options, asks the person's own
   browser for the passkey (`navigator.credentials`, so the person sees their
   usual prompt), and sends the result back. OpenBase checks that it answers
   this request (a credential of the right kind, for the request's
   challenge) and completes the page's call. **Deny** makes the page's call
   fail with `NotAllowedError`.
5. The stream sends `passkey.ended` with the outcome.

A request waits for the person for up to two minutes, and is refused when
they give control back, including when they give it back while the request
is still being claimed. Only a person holding control sees it: a request made while the agent holds control is never
offered to anyone, and a person who takes control afterwards has to retry
the sign-in on the page.

The [handoff](mcp.md) page has the same card in a **Passkeys** panel. A
person there takes control from the panel before signing in, and gives it
back with **Give back** or by finishing the handoff. Control taken there also
goes back to the agent when the person closes the page, and when the handoff
expires while the page is open.

## Answering for the site from your page

WebAuthn ties a passkey to its site: a browser makes or uses a passkey for
`example.com` only on a page of `example.com`. The person answers from your
app's page, so their browser has to be allowed to answer for the site.
There are two ways. `<openbase-browser>` uses the first, and the second only
when the page opts in.

### 1. The remote desktop override (Chrome and Edge)

The card asks the person's browser to answer as the site's own page, with
the `remoteDesktopClientOverride` WebAuthn extension, the mechanism remote
desktop tools use. The passkey is then exactly what the site would get from
the person directly: it works with any site, and the site sees its own
origin.

Chrome and Edge allow it only for the origins an administrator lists in the
`WebAuthenticationRemoteDesktopAllowedOrigins` policy: list your app's
origin, the one that shows `<openbase-browser>`, or OpenBase's public URL
for the handoff page.

| Platform | Where |
|---|---|
| Windows | `HKLM\Software\Policies\Google\Chrome\WebAuthenticationRemoteDesktopAllowedOrigins` (`...\Microsoft\Edge\...` for Edge): values `1`, `2`... with an origin each |
| macOS | `com.google.Chrome` configuration profile: `WebAuthenticationRemoteDesktopAllowedOrigins`, an array of origins |
| Linux | `/etc/opt/chrome/policies/managed/passkeys.json`: `{"WebAuthenticationRemoteDesktopAllowedOrigins": ["https://app.example.com"]}` |
| Chrome Enterprise Core, Google Admin, Intune | the same policy, pushed to managed browsers |

Chrome releases up to 161 apply this policy only when the browser and the
person's profile are managed by the same organisation (an affiliated
profile, as with Chrome Enterprise Core and managed accounts). A policy set
on the machine alone, with an unmanaged profile, is ignored there and the
override is refused. Chromium has since made a machine policy enough; that
reaches Chrome releases after 161. Firefox and Safari do not support the
override.

### 2. Related origins (Chrome, Edge, Safari), opt-in

With the `passkey-app-origin` attribute on `<openbase-browser>` (or
`answerPasskey(request, undefined, undefined, {appOrigin: true})`), when the
browser refuses the override, the card asks again as your app's page, and
says so. That works for a site that lists your app's origin in
`https://<rpId>/.well-known/webauthn`:

```json
{"origins": ["https://app.example.com"]}
```

and accepts that origin when it verifies a passkey: the credential's
`clientDataJSON.origin` is your app's origin, not the site's. This suits
sites you run yourself; a third-party site will not list your app.

It is off by default because the credential then carries your app's origin,
not the session page's. Any site that accepts your app's origin accepts it:
every site whose domain is a parent of your app's (for an app at
`app.example.com`, a session page on `u123.example.com` can ask for
`example.com` and get a sign-in bearing `https://app.example.com`), and
every site that lists your app. Turn it on only when every such site the
session can visit is one you trust. The handoff page never answers this
way. Browsers
that support Related Origin Requests do this: Chrome and Edge 128 and later,
Safari 18 and later.

When neither way is allowed, the card says what to change and the person
can deny the request.

### What does not work

- A phone used through the session's browser (the QR code a browser shows
  for "use a phone"): the session's browser has no Bluetooth. The person's
  own browser can still offer their phone, as it always does.
- A person's browser without `PublicKeyCredential.parseCreationOptionsFromJSON`
  and `toJSON()` (Chrome added them in 129, Firefox in 119) cannot answer.

## Your own interface

`<openbase-browser control>` does all of this. To build your own:

- Listen for `passkey.requested` and `passkey.ended` on the
  [activity stream](embed.md#activity-events).
- `GET /live/{id}/passkeys` lists the requests waiting;
  `GET /live/{id}/passkeys/{requestId}` returns one with its `options`
  (`PublicKeyCredentialCreationOptionsJSON` or
  `PublicKeyCredentialRequestOptionsJSON`).
- `answerPasskey(request)` from `@openbase/embed` asks the person's browser
  with the override (and, with `{appOrigin: true}`, as your page when the
  override is refused) and returns `{response, route}`.
- `POST /live/{id}/passkeys/{requestId}` with `{"response": credential.toJSON()}`
  answers, or with `{"decline": true}` refuses.

Each call takes a control token minted for a person (`X-OpenBase-Embed-Token`,
a control link from `GET /v1/sessions/{id}/debug` or a handoff link that
allows input) and a person holding control. The agent's credentials are
refused:

- the session's signing key, the CDP client's credential. In a session with
  passkeys it cannot hand control to a person either;
- the control link the MCP `live_view` tool returns. The agent can open it
  itself, so it watches and sends input but never takes control as a person,
  reads or answers a passkey request, approves a held action its own
  `decide_action` could not, or presses Done on (or cancels) a connected
  account's sign-in. While a person holds control it only watches: its
  input and navigation are refused with `human_in_control` until the person
  gives control back. The scope is signed into the link, so editing it
  breaks the link.

| Status | Meaning |
|---|---|
| `403` | a view link, the signing key or the agent's `live_view` link: only a control link minted for a person answers passkeys |
| `404` | the session runs without `passkeys` |
| `409` | the agent holds control: take control first |
| `410` | the request has ended: answered, cancelled by the page or out of time |
| `400` | the answer is not a credential for this request (wrong kind or challenge, made for another site or origin) |
| `503` | the session's browser did not answer, or another server replica holds the request: retry |

A page inside a cross-origin iframe needs
`allow="publickey-credentials-get *; publickey-credentials-create *"` on that
iframe to call `navigator.credentials`.

## Security

- **Never the agent alone.** A request reaches someone only while a person
  holds control, and every passkey endpoint checks for a control link minted
  for a person and a person in control. The agent's tools have no way to
  answer one, and neither the session's signing key nor the control link the
  agent gets from `live_view` can answer one or take control as a person.
- **One ceremony, one decision.** The person approves each request on its
  own, with the site and page in front of them. Their browser checks the
  site against the page as it does for any passkey.
- **Checked both ways.** OpenBase answers only requests whose origin is a
  page the session's browser shows (its main frame, or one of its frames for
  a request from an iframe), and only with a credential of the request's kind
  for its challenge, made for the relying party the card shows (the
  authenticator data's `rpIdHash` is SHA-256 of the request's `rpId`) on
  the request's origin, or on your app's origin with related origins (the
  public URL or an `OPENBASE_LIVE_ALLOWED_ORIGINS` origin).
- **Read as the browser reads it.** Options and answers are read by exact
  key, as browsers read them. Options with a key repeated, or one that
  differs from a field OpenBase reads only by case (`RPID` next to `rpId`),
  are refused, so the card cannot show one site while the browser signs for
  another.
- **Shown is what is signed.** The connection that claims a request keeps
  its options as claimed. Only those are served to the person and checked
  against the answer, and a request whose options change in the browser
  after the claim is refused. With several API replicas, a request is read
  and answered through the replica that claimed it; the others answer `503`.
- **Bound and short-lived.** A request belongs to one session and one tab and
  lasts at most two minutes. Its options never go into the activity stream,
  and OpenBase keeps no passkey data: it passes the answer to the page.
- **The person's turn is theirs.** While a person holds control, CDP
  clients on the session's `connectUrl` and the agent's `live_view` link
  may only watch. The gateway lets through only commands that read the page
  and the browser, and the bookkeeping a client does to keep watching
  (enabling events, attaching to tabs as they open, letting a paused tab
  start, passing an intercepted request on unchanged). Everything else is
  refused with `human_in_control`: input, navigation, running code
  (`Runtime.evaluate`, `Page.addScriptToEvaluateOnNewDocument`, the
  `Debugger` domain beyond `enable` and `disable`), rewriting network
  responses (`Fetch` beyond passing requests on), `Target.attachToTarget`,
  writing cookies or storage, and any command the gateway does not know.
- **What it cannot prevent.** A CDP client with the session's `connectUrl`
  can run code in the session's browser while the agent holds control, and
  what it sets up then can outlast the hand-over: a script added with
  `Page.addScriptToEvaluateOnNewDocument` runs on every page loaded later,
  including the sign-in page the person opens in their turn, and code in the
  relay extension could set a request's challenge before it is claimed.
  Either could obtain a sign-in to the site the card shows. So the caveat
  holds at any time, not only during the agent's turn: give a session's CDP
  access only to code you would trust with the sign-ins a person completes
  in that session.
- **Any person's control link sees the card.** The card goes to every view
  opened with a control link minted for a person while a person holds
  control, not only to the view that took control.