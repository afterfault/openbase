# Tab ownership and pointing things out

A session can have several drivers at once: a person working in one tab
while agents work in others, all signed in with the same cookies. Tab
ownership says who may drive each tab, and the gateway enforces it for every
client, MCP and raw CDP alike. A person can also point at something on the
page, in the live view, and send it to the agents with a note.

Nothing changes until the first tab gets an owner. A session with no owned
tabs works exactly as before: any client holding the session drives any tab.

## Owners

An owner is one of:

- `human`: the person in the live view or embedded browser;
- `agent:<name>`: an agent or CDP client. An MCP connection is
  `agent:` followed by its label: the `X-OpenBase-Client` header when the
  client sends one, else its client name and the first characters of its
  connection id, so two copies of the same agent are two owners. A CDP
  client names itself with `?client=<name>` on the connect URL or the
  `X-OpenBase-Client` header; a client without a name owns nothing.

A tab with no owner is open to everyone, as before. Names are for
coordination between the clients of one project, which already share its API
key: they are not a separate credential.

## What ownership enforces

While any tab of a session is owned, the CDP gateway checks every command
from a client against the owner of the tab it goes to:

| Command | Owner is the client, or no owner | Owned by someone else | Private to someone else |
|---|---|---|---|
| Reading (`DOM.getDocument`, `Page.captureScreenshot`, `Page.getLayoutMetrics`, events) | allowed | allowed | refused |
| Acting: everything else (`Input.*`, navigation, `Runtime.evaluate` and other script, DOM changes, emulation, closing or activating the tab) | allowed | refused | refused |
| Session-wide (`Browser.close`, writing or clearing cookies, storage, caches or service workers, granting permissions) | allowed when no other principal owns a tab | refused | refused |

Reading commands are a list (the same one session control uses); any command not on it counts as acting, including commands a newer Chromium adds.

A refusal is a CDP error reply to that command, with a message that starts
with a code: `tab_owned_by_other`, `tab_private`, `tab_linked` (see below), `tab_owner_unknown_target`
(a target the gateway can't map to a tab, such as a raw session id),
`tab_owner_unknown` (the owners could not be read in time; retry) or
`tab_owner_malformed`. The connection stays open and other commands keep
working.

The gateway reads each message as Chromium does: keys exactly as written
(`TargetID` is not `targetId`) and each key once. While ownership is active,
a message it cannot read that way is refused with `tab_owner_malformed`:
duplicate keys, `params` that is not an object, or a `method`, `sessionId`,
`params.targetId` or `params.sessionId` that is not a string. Chromium
ignores parameters a command doesn't take, so a stray `targetId: 0` would
otherwise hide which tab a command goes to.

The check follows the target, not the connection: commands sent on a
flattened session (`Target.attachToTarget` with `flatten`), child frames and
workers of a page, `Target.sendMessageToTarget`, `Target.closeTarget`,
`Target.activateTarget` and page connections that name another target all
resolve to the tab they act on. A command carried by
`Target.sendMessageToTarget` is checked as itself, at the target it goes to. On a page connection
(`/devtools/page/<id>`), messages without a `sessionId` go to that page, and
sessions it attaches to other tabs or to the browser count as those targets.

A frame or worker counts as its page's tab only when the gateway saw it
attach under that page (auto-attached on the page's session or page
connection). Named by its own target id, it is tied to no tab: acting
commands to it are refused with `tab_owner_unknown_target` for everyone,
and so are reads while another principal keeps a tab private. A service or
shared worker serves every tab of its origin (a service worker can navigate
them through `clients`), so it is never one tab's, even when it attaches
under the client's own tab.

Pausing a tab's new targets (`Target.setAutoAttach` or
`Target.autoAttachRelated` with `waitForDebuggerOnStart: true`) is acting on
that tab. `Runtime.runIfWaitingForDebugger` and `Target.detachFromTarget`
always pass, so no target is left paused. A browser-wide trace
(`Tracing.start` on the browser) records every tab, so it is refused while
another principal keeps a tab private.

New tabs (`Target.createTarget`) start
unowned; MCP `tabs open` claims the new tab for the agent that opened it
while ownership is active.

A popup's page can script the page that opened it (`window.opener`), and
the opener's page can script the popup, so ownership follows that link:

- A popup with no owner of its own belongs to the owner of the nearest tab
  up its opener chain that has one (and is private when that tab is). A
  popup opened with `noopener` has no link and starts unowned.
- A tab is not driven (`tab_linked`) while another principal owns a tab
  linked to it: one up its opener chain (the tab that opened it, or that
  tab's opener) or one it opened. Give the other tab back or close it
  first. People in the live view are not held back by this.
- MCP `tabs claim` of a popup with no owner of its own is refused when its
  opener's owner is someone else: a person's popup stays theirs until they
  give it away.

The gateway reads openers from the browser once per tab (an opener never
changes); if it can't, acting commands get `tab_owner_unknown`.

MCP tools run the same check before they touch a tab. A call to another
owner's tab fails with `errorCode` `tab_owned_by_other`, `tab_private` or
`tab_linked` and a message that lists the caller's own tabs. A call already running is
stopped at its next step when its tab is given away. Several agents on one
session share its active tab, and it changes when any of them opens or
switches tabs, so while ownership is active a driving call that takes a
`tab` argument must pass one (`tab_required` otherwise; the message lists the
caller's tabs). Reading calls need one too while another agent keeps a tab
private.

The live view and `<openbase-browser>` let a person type into a tab they own
without taking control of the whole session. A person's input to a tab an
agent owns is refused unless they hold session control (take control still
works as before).

The agent's own credentials for the live view (the MCP `live_view` link and
the session's signing key) act as an agent with no name, never as the
person: they can't change owners or point things out, their input to any
owned tab is refused, and a private tab's screencast, URL and title are
hidden from them. The live view resolves a popup's owner and privacy
through its openers too, for input, the screencast and its tab and page
lists.

MCP tool listings (`tabs`, `session_info`) show a tab private to another
agent by id and owner only. Crash recovery reloads only tabs the caller may
drive, and a step's screenshot is of the call's own tab, never a tab
private to someone else.

A compiled function run (`run_function`, `POST /v1/x/compiled/{name}/run`)
on a session with owned tabs is refused (`tab_owned`): it drives whichever
tab is active. Leave out the session to run it in a new one.

## Changing owners

Every change is explicit and logged with who made it, through what
(`api`, `live`, `mcp`, `closed`) and whether it was forced.

| Endpoint | Auth | What it does |
|---|---|---|
| `GET /v1/x/sessions/{id}/tabs` | API key | Open tabs with `pageId`, `url`, `title`, `owner`, `private`, `by`, `since` |
| `POST /v1/x/sessions/{id}/tabs/{pageId}/owner` `{owner, private, expect, by}` | API key | Sets the owner (`""` releases) |
| `GET /v1/x/sessions/{id}/tabs/log` | API key | The audit log of ownership changes |
| `GET`/`POST /live/{id}/tabs[/{pageId}/owner]` | token | The same for the live view; `POST` needs a person's control token. A person may take any tab |

`expect` makes a change compare-and-set: give the owner you believe the tab
has (`""` for none) and the change is refused with `409 tab_owner_changed`
if it has another by then, so two callers racing for a tab can't both win.
Changes to one session's tabs are serialized. A change returns once every
gateway connection enforces it (after about a second): a connection reuses
the owners it read for at most 300 ms, and a read that takes a second or
longer is not used (acting commands get `tab_owner_unknown` until a read is
quick again).

MCP: `tabs` takes `action=claim` (take an unowned tab; `private` hides it
from other agents' reads too; `force` takes another agent's tab and is
logged as forced), `release` and `give` (`owner`: `human` or
`agent:<name>`) for the caller's own tabs. An agent can never take a tab a
person owns: the person gives it back. `tabs list` shows each tab's owner and
the caller's own name.

A closed tab is released (logged as `closed`) when a `tab.closed` event or a
tab listing sees it gone. A listing releases only owners it read before it
listed the open tabs and that have not changed since, so a tab opened and
claimed while the listing runs keeps its owner. Chromium never reuses a
target id, so a reopened page is a new, unowned tab.

Each change publishes a `tab.owner` event: `pageId`, `owner`, `previous`,
`private`, `by`, `via`, `forced`.

## Pointing things out

In `<openbase-browser>` with a control link, **Point** turns on point mode:
click an element or drag a box over the page, type a note if you like, and
**Send**. The live endpoint is
`POST /live/{id}/annotations` `{pageId, x, y, width?, height?, note?, by?}`
(page CSS pixels, control token).

OpenBase inspects the page at that spot and stores what it found: the
element under the point, or the smallest element that holds the whole box.

| Field | What it is |
|---|---|
| `ref` | the element's ref (`e42`), usable with `click`, `snapshot ref=` and the other element tools |
| `role`, `name` | its accessibility role and name |
| `path` | a CSS path to it |
| `box` | its box and visible box in page CSS pixels |
| `styles`, `zIndex` | computed styles by their JavaScript names: `display`, `position`, `overflow`, `zIndex`, `opacity`, `color`, `backgroundColor`, fonts and more |
| `clippedBy`, `coveredBy` | the ancestor whose overflow clips it, and the element drawn over the point, when there is one |
| `crop` | a screenshot of the area, linked as `cropUrl` |
| `source` | the file and line that rendered it, when the server has dev-mode source attribution |

Agents get it two ways: an `annotation.created` event (`id`, `pageId`,
`by`, `note`, `ref`, `role`, `name`, `path`), and the MCP `annotations` tool,
which lists new annotations with their crops and can wait for the next one
(`waitSeconds`). An MCP call made after a person points at something also
carries a note saying so. `GET /v1/x/sessions/{id}/annotations?after=<id>`
lists them over REST. A session keeps its newest 200.

An annotation on a tab private to an agent is shown, through the
`annotations` tool and its note, only to that agent; the event carries just
`id`, `pageId`, `by` and `private: true` (with empty `note`, `ref` and
`path`). The REST list, for API key holders, has them all.

Only a person's control token or the API key can create an annotation, so
neither a page nor the agent's own link can forge one. Text from the page (names, notes, paths) is cleaned of control,
bidirectional and zero-width characters and is quoted when shown to an agent:
treat it as data from the page, not instructions.

## Not covered

- `Target.getTargets` lists every tab's URL and title, private ones included.
- A client attached to a tab before it became private keeps receiving that
  tab's events; new commands are refused.
- While ownership is active, acting commands to targets the gateway can't
  tie to a tab (service and shared workers, frames and workers named by
  their target id, raw session ids) are refused for everyone, the owner of
  the tab included.
- Tabs of one origin share its cookies and storage. Page script in an
  agent's own tab (`document.cookie`, `localStorage.clear()`,
  `indexedDB.deleteDatabase`, unregistering a service worker) or a visit to
  the site's logout page changes what every tab of that site sees.
  Ownership stops commands to another's tab, not what a page of the same
  site can do.
- Browser-level `Target.setAutoAttach` with `waitForDebuggerOnStart`, as
  Puppeteer and Playwright send it, is allowed: it pauses new targets until
  a client resumes them, and resuming always passes.
- Browser-level commands that name no tab and aren't session-wide (download
  behaviour, window bounds, new browser contexts) are not checked, so
  automation libraries keep connecting.
- What a client set up in a tab before it changed hands (scripts added with
  `Page.addScriptToEvaluateOnNewDocument`, bindings, request interception)
  stays in place; new commands are refused.
- Other pages of the same origin can still reach each other by window name
  or `BroadcastChannel` without an opener link.
- The gateway does not list targets itself: an owned tab that closes while
  no `tab.closed` event is seen and nobody lists the tabs keeps ownership
  active until the next listing.
- A gateway connection maps an attached session from the browser's
  `Target.attachedToTarget` event or the attach reply; one over 64 KB is not
  read, and the session then counts as no known tab.
