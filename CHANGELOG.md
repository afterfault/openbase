# Changelog

All notable changes to OpenBase. Each release's notes are also in
[docs/releases/](docs/releases/). Pull requests add their notes as files in
[changes/](changes/README.md), which are moved here at release time.

## Unreleased

## v0.3.10

### Security

- A handoff or sign-in link that an MCP tool made could approve the agent's own
  held actions even where `safeActions.mcpApprove` was off, because the agent
  gets the link too. Approving from such a link now needs a project API key,
  and so does approving with the session's signing key in projects with
  `evaluate` on. Rejecting, watching, typing and Done work as before, and links
  made over the REST API do not change.

## v0.3.9

### Local mode

- **Security:** in local mode the MCP tools `navigate`, `tabs` and `handoff`
  no longer open local files (`file:` URLs, `view-source:file:` and Windows
  paths). A page that steered the agent could have it read any file the person
  running it can, saved logins included. To open pages from disk, serve the
  folder over `http://localhost`, or set `OPENBASE_LOCAL_FILES=true` in the
  MCP server's env. `openbase b` is unchanged.
- `wait_for` works again in local mode. Every call failed with an internal
  error, whatever it waited for.
- `live_view` with the id of another session, such as one that has ended on a
  server, says that the session is not on this machine. It used to start the
  local browser and return that browser's live view instead.

### Page tools

- `fill` (and `openbase b fill`) sets sliders (`<input type=range>`) to a
  number. It refused them, so an agent had to press an arrow key once per
  step. A value the slider does not allow is an error that names its range
  and step.
- The compact snapshot, which `openbase mcp` returns by default, shows the
  content of iframes from the page's own site. It printed only
  `[e12] iframe`, so forms and players in one were invisible. `find`,
  outlines and the report after an action cover them too: an action in such
  a frame was reported as "no change on the page".
- An iframe from another site says that its content is not shown.
- `navigate` and other actions that open a page wait up to 3 seconds for a
  page with nothing on it yet to draw something. Pages drawn by scripts were
  reported as "0 elements".
- The report after an action shows the text it brought, such as prices,
  result rows and error messages, next to the elements around it. It listed
  only elements, live regions and result counts, so agents followed most
  actions with a screenshot or snapshot. A report may now take 3,000
  characters, up from 1,500.

### MCP

- The instructions of the core and browse profiles and of local mode name
  only tools the core profile lists. They told agents to use `extract`,
  `scroll` and `hover`, which `openbase mcp` does not offer by default. They
  also say that an action's result already shows what changed, and that
  `navigate` with `observe=snapshot` opens and reads a page in one call.
- The core profile, which `openbase mcp` serves by default, lists `scroll`.
  Without it an agent moved a page by pressing arrow keys, one call each.
- In local mode, snapshots show the content of iframes from other sites, and
  `click`, `fill` and the other tools work in them. Payment forms,
  calculators and consent dialogs are often such frames. `OPENBASE_OOPIF=0`
  turns it off. Servers and the `openbase b` commands keep it opt-in.
- `screenshot` returns an image at most 1280 px wide. Local mode's 1920 px
  viewport costs a model 2,349 tokens at full size and 1,061 at 1280 px, on
  every turn after the screenshot. `fullSize: true` returns every pixel; the
  copy `save` stores stays full size.

### CLI

- `openbase b snapshot -c` prints `@eN` refs that `click`, `fill` and the
  other commands take. It printed `[e4549]`, and `click @e4549` then failed
  with "not a ref on this page".

### Firecracker

- A live checkpoint on Firecracker pauses its source for well under a second:
  about 0.1 s on the test host, down from about 3 s. While paused, it writes
  only the memory the guest changed since its last snapshot or restore, and
  it copies the rest after the source resumes. The pause no longer grows with
  guest memory size. `OPENBASE_FIRECRACKER_CHECKPOINTS=full` brings back full
  snapshots and turns off the dirty page tracking this needs.
- `OPENBASE_FIRECRACKER_CHECKPOINT_DIR` sets where Firecracker checkpoints
  are written. It defaults to `OPENBASE_FIRECRACKER_DIR/checkpoints`; a tmpfs
  directory shortens the pause further.
  - A checkpoint that wouldn't fit there fails before the source pauses.
  - With diff checkpoints, the control plane refuses to start on a directory
    whose filesystem can't keep sparse-file holes page by page, such as a
    tmpfs with huge pages, and names the directory.
- Firecracker checkpoints are no longer synced to disk. A fork of a
  checkpoint written before the host restarted is refused.
- Faster Firecracker snapshot restores: `OPENBASE_FIRECRACKER_PREWARM` (default `2`) pre-spawns Firecracker processes and tap devices ready for restore, and `OPENBASE_FIRECRACKER_MEMORY=auto` uses `uffd` with pre-compiled fault-order working-set prefetch when `ws.json` exists next to the snapshot. The default stays `file`, which loads the first page sooner.
- Combined guest identity and claim into a single vsock round trip (falling back cleanly to two calls for older snapshots), replaced `ip` subprocesses with direct netlink tap attach and static ARP/FDB neighbor priming, and kept a pre-dialed browser CDP WebSocket warm in `openbase-agent` across snapshots. The agent does this in every runtime, and gives a client a fresh connection when the idle one has died.

## v0.3.8

### Hung pages and browsers

- A page that stops answering no longer costs the session. After a page tool
  runs into its deadline, OpenBase checks the page and says whether it answers
  again, is still busy, or is stuck. When a later call on the same page, within
  5 minutes, gets no answer either, it stops the script that holds the page, so
  the tab works again with its logins. It never does while a person has
  control, or in a tab that is another agent's. Heavy pages, such as a chat page while an answer
  streams in, are the usual case.
- Text that was still arriving when a script was stopped is cut off. Every
  result from that page starts with `page may be incomplete` until the tab
  loads a page again, so a partial answer is not taken for a full one.
- `evaluate` ends after 2 minutes and `check_page` after 4 (plus
  `timeoutMs`), so a promise that never settles cannot hold a tab. Tidying up
  after a call has a time limit too. Both could leave a tab "still busy" for
  good.
- Each call that ran into its page deadline is a warning in the log, with the
  tool, the session and what was found.

### Local mode

- A local browser that stopped answering while its process still ran (seen on
  Windows after the display driver restarted) was handed to every new session,
  and all of them failed with "connect to the local browser ... deadline
  exceeded" until someone stopped it. The daemon now checks the browsers in
  use, closes a silent one, and starts a new one for the next call.
- Calls that wait for a local browser that does not start fail together, within
  90 seconds. They used to try one after the other, so many calls at once could
  hang for half an hour.
- `check_page` works in local mode, without a server. With safe actions on it
  needs `inTab=true`.
- On Windows a new daemon starts when the last one's log is still open.
  Before, it failed with "daemon.log: The file exists".
- A localhost address that does not load no longer suggests `openbase tunnel`
  in local mode: the browser is on your machine already.

### Extract

- Markdown keeps text in its place when a table cell, heading, link or list
  item holds block elements. Before, the text came first and the table row or
  heading after it was empty, and a nested list came before its parent.
- `extract` of a link or a button returns its text.

## v0.3.7

### Handoff and live view

- A handoff link opens a full-window view: while a person with input rights
  has it open, the page is laid out at the size of their window, so frames
  show 1:1 instead of stretched. The agent's own layout comes back when the
  viewer closes. A watch-only link cannot change the layout.
- One thin bar (message, time left, Note, Done) sits over the page; on a
  phone it shrinks to message, Note and Done, with a Keyboard button for
  touch screens.
- Live-view clients can ask for binary frames (`frames=bin`: a 4-byte
  length, a JSON header, then the JPEG, no base64) and for the page to fit
  their window (`fit=1`). The server acknowledges binary frames itself, so
  the next frame is produced while this one crosses the network. Clients that
  send neither parameter keep the old protocol.
- Input behaves like a computer: drag selection, wheel scrolling coalesced
  per frame, touch tap and scroll, and typing with IME composition and paste
  (Cmd maps to Ctrl on macOS).
- `handoff` and `account_connect` results start with the link on its own
  line and ask the agent to put it in its reply. Through `openbase mcp`, a
  loopback link from the server is rewritten to the address the bridge
  reaches the server at (a tunnel's local port), and on a machine with a
  screen the link also opens in the default browser.
  `OPENBASE_OPEN_LINKS=off` turns the opening off.

### MCP: live view in the conversation

- Clients that draw MCP Apps views (`io.modelcontextprotocol/ui`) show the
  session's screen inside the conversation: `session_create`, `session_use`
  and `live_view` show one session live, and the new `live_wall` tool shows
  every running session of the project. Other clients are unchanged.
- From the view a person can take control and give it back (the agent's
  driving tools return `human_in_control` meanwhile), click and type into the
  page, point at elements (listed by `annotations`), and write to the agent.
  Held actions are still decided in the dashboard.
- Works for server sessions and for local mode, where `wait_for_human`,
  `control_state` and `annotations` now work without a server.
- `OPENBASE_MCP_APPS=off` turns the views off.

### Session firewall

- With `OPENBASE_SESSION_FIREWALL=on` (the default), the in-sandbox firewall
  now refuses UDP and TCP port 53 from a session's own processes to a resolver
  of their choice, in both its iptables and nftables forms. Names keep
  resolving through Docker's embedded resolver.
- Port 53 inside `OPENBASE_EGRESS_ALLOW` ranges stays open, so an internal
  resolver opened there is still reachable.
- On Docker's default bridge network, which has no embedded resolver, the
  resolvers in the sandbox's `/etc/resolv.conf` (the first three IPv4 ones)
  are reachable on port 53 and on no other port. A private resolver there no
  longer needs `OPENBASE_EGRESS_ALLOW` for names to resolve.
- DNS over HTTPS, over TLS (port 853) or on another port is ordinary public
  traffic and is not refused.

## v0.3.6

### Admission and warm pools

- `OPENBASE_MAX_SESSIONS=auto` on the Docker runtime sizes the host by the
  memory a session is expected to use, `OPENBASE_SESSION_WORKING_SET` (default
  `768m`, about a session on a heavy page, never more than
  `OPENBASE_SESSION_MEMORY`), instead of the per-session limit: an 8 GiB, 8-CPU
  host admits 9 sessions instead of 3. A memory guard comes with it: a create
  is admitted only while the host's available memory, less the working set of
  the create and of each start the host does not show yet (sessions admitted
  and not running, warm browsers starting),
  stays at or above `OPENBASE_HOST_MEMORY_FLOOR` (default: the larger of 10% of
  its memory and 512 MiB); otherwise it is answered `429` with `Retry-After`.
  Warm-pool refills obey the same rule, and a cold start does not begin while
  the host is under the floor. The guard stops new starts when the host is
  low; it cannot stop running sessions from growing, so a host whose sessions
  each use more than the working set should raise
  `OPENBASE_SESSION_WORKING_SET` or set `OPENBASE_MAX_SESSIONS`. Where the
  control plane cannot read the session host's memory (a Docker daemon not on
  a local socket, or on another machine), and with any other runtime, auto
  sizes by the limit as before; with Docker the log says so at start. Explicit
  values are unchanged.
- With per-session networks, `auto` is also bounded by the networks the Docker
  daemon's address pools can still allocate, less each warm pool's `size`
  (a pool of 2 on a stock daemon beside the compose stack leaves 25). A pool
  grows past its size only while a session network is free; a refill that
  finds none is skipped and tried again later, logged once per pause. The start
  log line `session admission` names the rule that bound the result (`memory`,
  `cpu` or `networks`). A create that finds the address pools full while
  sessions that just ended are still removing their networks waits for them,
  up to 15 s.
- A create a warm pool serves no longer waits for or holds a start slot
  (`OPENBASE_MAX_STARTING`): with the slots held by cold starts, a create the
  cap refuses is admitted for a pool whose settings match it while that pool
  has more ready browsers than creates already admitted for it this way. Every
  other create over the cap is refused at once, as before. If the pool's
  browser goes to another create after all, the create waits up to 5 s for a
  start slot and is then refused with `429` and `Retry-After`. Every cold
  start, including the retry of a session whose warm browser failed to start,
  holds a start slot.
- Upgrading: drain the replicas before the new version starts. A replica of
  an older version that adopts a session admitted for a warm pool would start
  it without a start slot.
- `OPENBASE_WARM_POOL_SIZE=0` is no pool: no create takes a warm browser, and
  browsers left from an earlier configuration are removed at start, including
  ones still starting or half claimed, which a cleanup-only pool manager
  removes until none are left. At start
  the control plane also removes the browsers of pools no longer listed in
  `OPENBASE_WARM_POOLS` and those above what a pool keeps ready now, before
  the first create. Before, they stayed claimable until the leader removed them
  one at a time (about 11 s for 20 browsers), so a pool made smaller looked like
  it had grown past its size after a burst.

### Browser image

- The browser images ship Chromium 156.0.8078.129 (Debian trixie-security),
  up from 156.0.8078.114, with the Debian packages of the 2026-12-09 archive
  snapshot.

### Firecracker runtime

- Checkpoint and fork work on the experimental Firecracker runtime. A
  checkpoint is live: the session is paused only while its memory snapshot is
  written, then keeps running with its clients, and the checkpoint reports
  `sourceEnded: false`.
- `POST /v1/sessions/{id}/fork` on Firecracker forks the whole running
  machine: each fork keeps the source's tabs, page state, cookies and
  storage, gets its own address and token, and the source keeps running.
- `DELETE /v1/x/checkpoints/{id}` frees a Firecracker checkpoint's files at
  once.
- A session in safe-action mode cannot be live-checkpointed or live-forked
  while it holds requests awaiting a decision: the call answers `409` naming
  them, and they stay pending instead of being rejected.
- Forking a Firecracker checkpoint on a server replica other than the one that
  took it answers `409` (the checkpoint is held by another server replica).
- The control plane refuses to start with an `OPENBASE_FIRECRACKER_DIR` too long
  for the microVM sockets made under it (Unix socket paths are limited to 108
  bytes), naming the directory, instead of failing each start with
  "firecracker exited before its API socket opened".

### Live fork

- `POST /v1/sessions/{id}/fork` no longer fails forks that the start cap
  (`OPENBASE_MAX_STARTING`) refuses: they wait for a start slot, up to the new
  `waitSec` field. **New default: `waitSec` is 30**, so a call that sent only
  `count` may now take up to 30 s plus a start instead of failing at once;
  `0` keeps the old answer, and the most is 300. A fork of 20 under a cap of 3
  now answers with 20 forks in one call. A fork the memory guard refuses
  waits the same way, since the guard counts the call's own pending forks.
  Refusals for live sessions (`OPENBASE_MAX_SESSIONS`, project concurrency)
  still fail at once. At most 4 calls of a project and 64 on a server wait at once, and
  a fork admitted more than 10 s after the call read the source gets a fresh
  copy of its state.
- `"stream": true` (or `Accept: application/x-ndjson`) answers one line per
  fork as soon as it is running with its state, then a summary line, so forks
  from the warm pool no longer wait for cold ones.
- Forks now also carry each tab's top-frame IndexedDB (typed values, in place
  before the page loads, so sign-ins kept there survive), typed form fields
  and scroll position. The new `carry` field picks them. **New default:
  `["indexeddb", "scroll"]`**; form fields are opt-in (`"forms"`), and fields
  that may hold a secret are never read. `[]` carries what forks carried
  before. Page state over a limit is left out and reported, never failing the
  fork. Each fork reports what it carried and what it left out, and why, in a
  `carried` object. See [docs/live-fork.md](docs/live-fork.md).

### Session firewall

- The in-sandbox firewall (`OPENBASE_SESSION_FIREWALL=on`, the default) now
  loads on kernels built without the iptables owner match
  (`CONFIG_NETFILTER_XT_MATCH_OWNER`), such as many microVM guest kernels:
  there it loads the same rules as a native nftables ruleset. Sessions on
  such hosts used to fail to start with "Extension owner is not supported".
  The browser images now include `nft`.
- When neither form of the firewall loads, the error names the kernel
  options each one needs.

## v0.3.5

### Compiled functions

- A compiled function run now ends its session before it reports that it ended. Before, a caller that started the next run as soon as one answered could be refused with 429 (project concurrency limit reached) by the session of the run that had just finished.

### Firecracker runtime (experimental)

- `OPENBASE_RUNTIME=firecracker` runs each session in a Firecracker microVM restored from a memory snapshot of a running browser. It is off unless `OPENBASE_FIRECRACKER_EXPERIMENTAL=true`, needs a Linux host with KVM, and is not isolated for untrusted users: there is no jailer, so Firecracker runs as root. See docs/runtimes/firecracker.md.
- The control plane refuses the runtime with `OPENBASE_EGRESS_ALLOW` or warm pools set.
- Each clone's agent is claimed over vsock before its network device joins the bridge, as an isolated port. A crashed microVM gives up its network device at once, and on start the control plane removes processes and devices a crashed predecessor left.
- `ip` joins the fixed list of system tools the control plane may run.

### Mandates

- Mandates (off by default, docs/mandates.md): a person signs a bounded permission to pay (origins, currency, total, per-payment cap, count, validity window, kinds of payment) with their own Ed25519 key, which stays on their machine (`openbase mandates keygen`). The project registers the key's public half and the signed mandate (`/v1/x/mandates`, `openbase mandates signers add|create|list|show|revoke`).
- A safe-action session that names mandates (`browserSettings.safeActions.mandates`) has each held payment whose amount is read from structured data (Stripe and PayPal API calls, schema.org Order or Offer, Payment Request totals, checkout JSON) approved when a mandate covers it. The budget is charged first, atomically, once per action; a payment over what is left, in another currency, on a lookalike origin or with an ambiguous amount stays held for a person. Held records show the amount as `transaction`.
- x402: with mandates on, an HTTP 402 response with x402 payment requirements is held as an `x402` action, and paid only within a mandate through the operator's payer (`OPENBASE_X402_PAYER_URL`, `OPENBASE_X402_PAYER_TOKEN`); the page then gets the paid response.
- Receipts of mandate payments are version `openbase.receipt/v1`, with the signed mandate, the charge and the transaction (merchant origin, amount, currency, order ID from structured data, request digest, x402 settlement). `openbase receipts verify` checks the payment was within the mandate; `--mandate-key` requires your key to have signed it.
- A charge is made only while the held action is pending. If the control plane stops after a charge and before its decision reaches the agent, the agent's report that it ended the action unsent (rejected, timed out or gone) refunds the charge.
- Anyone with the project API key can register a signer, an agent included. In a project with a minimum hold policy, only signers the operator registered with the admin key (`POST /v1/x/admin/projects/{id}/mandates/signers`) have their mandates approve payments.
- What mandates do not do: approve anything outside `hold` mode or without a session naming them, store cards, wallets or the person's private key, refund money with the merchant, catch a server that charges more than its request said, or let a person approve an x402 payment.

### MCP

- `openbase mcp` lists a new **core** profile by default: 13 tools (`navigate`, `snapshot`, `click`, `fill`, `type`, `press`, `select_option`, `query`, `screenshot`, `wait_for`, `tabs`, `handoff`, `session_release`) in about 2,300 tokens, down from 32 tools and 6,500 tokens. Rarely used parameters are left out of the listed schemas. Every other tool and parameter still answers by name, through the stdio bridge too; `--profile browse` or `--profile full` (or `OPENBASE_MCP_PROFILE`) lists more. The HTTP endpoint's default stays `full`.
- Actions no longer sleep a fixed 150 ms and then wait 200 ms for a request that may never come. They wait until the DOM goes quiet (30 ms without a mutation, at most 150 ms; after a click, key press or select, until the first change or 150 ms, since handlers often update the page from a short timer), for a navigation to commit, up to 60 ms for a fetch to start (400 ms after typing into a search box, whose suggestions are often debounced), and for a navigation that starts once the action's own request answers. Fills take about 90 ms instead of about 380 ms (a search box about 400 ms, as before), and clicks about 130 ms instead of 180 to 300 ms.
- The integration guides describe core as the default tool list; `--profile browse` and `--profile full` list more.
- In the core and browse profiles `snapshot` returns the compact view by default (`compact: false` gives the tree).
- An action that lands on a small new page (a sign-in form, a confirmation) returns that page in the compact view instead of an outline, so it needs no `snapshot` call.

### MCP

- The compact view no longer repeats what the agent has read. A landmark the tab already showed with the same content, such as a site's header, navigation and footer on its next page, is one line that says it is the same as before, with its `ref`; the refs the agent saw for its elements keep working on the new page. A new page that fits in about 2,000 characters once those landmarks are cut is returned inline after the action, so a product or checkout page usually needs no `snapshot` call.
- In the compact view a `<select>` is one line with its options, a label that only repeats its control's name is left out, and separators between links (`·`, `|`) no longer stop a long link list from being cut to a count.
- An action that leaves the tab on the same page leaves out the `tab` line, a `<select>` change no longer lists its options' `[selected]` changes next to its new value, and in local mode only the first result (and errors, and the first after a switch) ends with the `mode` line; `_meta.openbase.mode` is on every result.
- `bench/mcp` has a second task, a checkout across four pages of one site, and can run T3 Code's browser tools on it (`--t3`). Task tokens with the core profile: shop 2,694 to 1,904, checkout 3,625 to 2,552 (Playwright MCP 6,756 and 7,796; T3 Code 16,622 on checkout).
- A run's stored steps keep only the length, as typed values already did, of the option `select_option` picked (its `selected [...]` line) and, in the snapshot tree, of a field's value repeated as the field's child text and of a `<select>`'s chosen option.

### Tab ownership

- A session's tabs can be owned: by a person (`human`) or an agent or CDP client (`agent:<name>`). The CDP gateway, the MCP tools and the live view let only a tab's owner drive it; a private tab refuses other agents' reads too. A session with no owned tabs works as before. See [tab ownership](docs/tab-ownership.md).
- `GET /v1/x/sessions/{id}/tabs`, `POST /v1/x/sessions/{id}/tabs/{pageId}/owner` (with compare-and-set `expect`) and `GET /v1/x/sessions/{id}/tabs/log`, the same under `/live/{id}/tabs` for a person's control link, and the MCP `tabs` actions `claim`, `release` and `give`. Every change is logged and published as a `tab.owner` event.
- Popups follow the tab that opened them, unless opened with `noopener`. A tab linked by an opener to a tab another principal owns, in either direction, is not driven (`tab_linked`); the live view and MCP `tabs claim` follow the same links.
- Frames and workers named by their own target id, and service and shared workers, belong to no tab: acting commands to them are refused (`tab_owner_unknown_target`). Pausing another's tab's new targets (`waitForDebuggerOnStart`) is acting on it, and a browser-wide `Tracing.start` is refused while another principal has a private tab.
- A person can point at an element in the live view and send it to the agents with a note: `POST /live/{id}/annotations`, the `annotation.created` event, the MCP `annotations` tool and `GET /v1/x/sessions/{id}/annotations`.
- A compiled function run on a session with owned tabs is refused (`tab_owned`).

### MCP Registry

- OpenBase is listed in the official MCP Registry as `io.github.afterfault/openbase`, installed from npm as `@afterfault/openbase` and run with `openbase mcp` over stdio. The npm package carries the matching `mcpName`, `scripts/release-version.sh` keeps `server.json` on the release version, and the `MCP Registry` workflow publishes it (run it from the release tag once the npm wrapper is out).

## v0.3.4

### Client setup

- `openbase connect freehand` connects [Freehand](https://github.com/microsoft/FreeHand): it writes the `openbase` entry under `mcp_servers` in `~/.freehand/config.json` (`$FREEHAND_HOME` when set), installs the `openbase` skill in `~/.freehand/skills` and adds the browser-work section to `~/.freehand/AGENTS.md`. The stdio entry sets `"persistent": true`, so Freehand keeps one bridge running and the agent's current session and tunnels last between calls. Freehand has no project file, so `--project` is refused for it.

### Connect

- `openbase connect --print` and `--dry-run` no longer show an API key shorter than 8 characters (a bootstrap key such as `OPENBASE_BOOTSTRAP_API_KEY=devkey`); it prints as `<OPENBASE_API_KEY>`, as a generated key always did.

### Local mode

- After an upgrade, a newer `openbase` no longer refuses local sessions while
  MCP clients hold a browser daemon an older one started. Clients and the
  daemon now exchange a protocol version when they connect; a newer client
  asks an older daemon to hand over, and the daemon takes no new session and
  exits when its last one ends. The newer client waits up to 15 seconds,
  then starts its own daemon, or fails naming the clients that still hold
  sessions. Two daemons never run a browser on the same profile at once.
- A daemon from v0.3.3 or earlier cannot hand over: the message now names
  what to restart (the apps running `openbase mcp` with the older
  `openbase`) instead of only "end it".
- `openbase browser status` shows the daemon's version and protocol and
  lists its clients by name, with the profiles they hold sessions on.
- New: `openbase browser stop` ends the daemon on request.

### Local mode

- `live_view` works in local mode. It returns a watch-only link on `127.0.0.1` that streams the session's active tab while a page is open on it, follows the agent between tabs and across a browser restart, and lasts until the MCP connection ends. It needs the random token in its path and answers only to its own address. A person takes over with `handoff`, as before.

### Local mode

- MCP agents can keep their logins. `OPENBASE_LOCAL_LOGIN=<name>` (written by `openbase connect <client> --local --login <name>`) or `session_create login: "<name>"` starts the session signed in with that saved login and writes back what changes after each driving action and when the session ends, so a login outlasts the connection that made it. Each connection still has its own tabs. `handoff login: "<name>"` saves what the person hands back, and `openbase_status` names the session's login.
- Saved logins merge localStorage per key, as they do cookies, and serialise writes with a lock file, so two `openbase mcp` processes or `openbase b` sessions that sign in at once both keep what they added.

### Server

- `openbase serve` logs a warning at start when `OPENBASE_PUBLIC_URL` is `http` or `OPENBASE_CONNECT_URL` is `ws` on a host other than loopback: API keys and session signing keys would cross the network unencrypted. The loopback default (`openbase up`) gets no warning.

### Local mode logins

- `openbase connect CLIENT --local` at a terminal offers to sign the agent in: pick Chrome, Edge or Brave, tick the sites on the consent page, and the agent's sessions start with those logins (saved login `default`, written into the entry as `OPENBASE_LOCAL_LOGIN=default`). It asks you to quit a browser that keeps its cookie file locked, and for sites whose cookies the browser locks to itself (app-bound encryption on Windows) it opens a sign-in window for each site you name. `--logins-from chrome|edge|brave|chromium|none` and `--login <name>|none` answer without asking.
- Cookie import reads Brave: `openbase b cookies import --from brave` and `openbase login --import-from brave`.
- A browser shown on screen (a `handoff` or consent window, or `OPENBASE_DISPLAY=headed`) no longer opens a blank `about:blank` window beside the page it shows.

## v0.3.3

### Compiled functions

- `openbase compile RUN_ID`, `POST /v1/x/runs/{id}/compile` and the MCP tool `compile_run` turn a recorded run into a compiled function: typed inputs from the values typed or chosen, an output schema from the JSON answer, durable locators (role, name, label, text; never generated ids or CSS classes), and one call made from the page where a step's effect is one XHR, fetch or GraphQL call, with CSRF tokens read fresh each run. See `docs/compile.md`.
- `openbase compiled run`, `POST /v1/x/compiled/{id}/run` and `run_function` run it with no model. A step that stops working (no element found, or an answer missing fields) pauses the run for a repair of that step only, from the caller (`repair_step`, `openbase compiled repair`) or from `OPENBASE_COMPILE_REPAIR_COMMAND`; the run re-checks the output and saves the repaired function as a new version. A repair from the repair command is kept as a candidate version until promoted (`openbase compiled promote`, `POST /v1/x/compiled/{id}/versions/{v}/promote`), unless the run's session held state-changing requests; it runs only for projects in `OPENBASE_COMPILE_REPAIR_PROJECTS`, at most `OPENBASE_COMPILE_REPAIR_CONCURRENCY` at once, in an empty directory of its own. A repaired selector must match one element with the recorded role, and a step that only reads fails the run if a fallback or repair makes it send a call that changes data. Runs whose server stopped are failed. Steps that change data are repaired only in sessions that hold state-changing requests, and are never done twice in a run. What a repair gets leaves out the run's input values; the repair command gets a minimal environment (`OPENBASE_COMPILE_REPAIR_ENV` adds variables).
- `GET /v1/x/compiled/{id}/versions/{v}/playwright` returns a version as a Playwright program for Functions, with the protocol calls' UI fallbacks and the steps that change data marked.
- MCP browser steps in a run started with `run_start compile=true` store a capture for compiling (the elements acted on and the page's calls as templates, never typed values or answer values; secrets typed into password fields make a call opaque wherever the page sends them), except under the `strict` privacy setting; other runs store of each call only its method, address without the query and field types.

### Crash recovery

- A tab whose page crashes each time it loads (for example one that runs out of memory) can be sent to another page. `navigate` to a URL, `back` and `forward`, and the other tools that open a page in the tab (`perf_trace`, `visual_baseline_save` and `visual_compare` with a `url`, `check_page` with `inTab`, `record_flow` starting with `navigate`) no longer reload the crashed page before they run, which crashed the tab again during the call and failed it. Their result says the page crashed and was not reloaded. `openbase b goto`, `back` and `forward` do the same.
- A page that crashes again within 30 seconds of being reloaded after a crash is not reloaded on the next call: the tab is left on `about:blank`, and the result says so and to navigate to another page.
- Chromium reports one renderer crash with two events, which on a busy machine can arrive far apart. The later one no longer marks the tab crashed again once the next call has handled the crash, which failed a working call with "crashed during this call" or left a page that loaded fine on `about:blank` as a crash loop.

### Privacy

- A step's stored output no longer keeps a field's value from the change report after an action: the new value and the old one in `(was ...)` are stored as `[N chars]`, as the step's input and page text already were. Before, the text typed with `type` or `fill` could be read back from the step.

## v0.3.2

### CLI npm wrapper

- `npx @afterfault/openbase` installs on Windows from Git Bash and MSYS2 shells too. It calls Windows' own `tar.exe` by full path, since GNU tar there cannot read the .zip, and its PowerShell fallback now receives the archive path.

### Client setup

- `openbase connect CLIENT` now also installs the `openbase` Agent Skill (`skills/openbase/SKILL.md`) into the tool's skills folder (`~/.claude/skills`, `~/.agents/skills`, `~/.gemini/config/skills`, `~/.copilot/skills`, `~/.cline/skills`, or the project's folder with `--project`) and adds a short marked section telling the agent to use OpenBase for browser work to the instructions file the tool always loads (`CLAUDE.md`, `AGENTS.md`, `GEMINI.md`, `global_rules.md`, `.roo/rules/openbase.md`). Text outside the section is kept byte for byte, an older section is replaced in place, and a same-named skill OpenBase did not write, or a linked one, is left alone. `--no-skill` and `--no-rule` leave them out; `--remove` takes them out with the MCP entry.
- The skill lives in `skills/` (Apache-2.0), so `npx skills add afterfault/openbase` and other skill installers find it too.

### Local mode

- `OPENBASE_LOCAL_HEADED` takes two more values: `offscreen` runs the local browser headed with its windows off the screen, for sites whose bot checks turn away headless Chrome; `auto` picks `offscreen` on Windows and X11 desktops and headless elsewhere. Unset still means headless.

### Local mode

- A browser that exits as it starts because this Linux blocks unprivileged user namespaces with AppArmor (Ubuntu 23.10 and later), which a Chrome for Testing that `openbase browser install` downloaded has no profile for, no longer points at a profile in use or missing system libraries. The error names the cause and prints the fix: one command that writes and loads an AppArmor profile for that browser, or `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0` for the whole machine. `openbase browser install` says the same when the browser it installed cannot start its sandbox. OpenBase never runs the browser without its sandbox. See [docs/local-mode.md](docs/local-mode.md#the-browser-exits-as-it-starts-on-ubuntu-2310-or-later).

### Browser

- With out-of-process iframes on (`OPENBASE_OOPIF`), a click or hover on an element inside a cross-site frame waits until the page has drawn after scrolling the element into view. On a busy machine such a click used to be sent before the page redrew, landed where the frame had been, and was lost without an error.

### Passkeys

- `browserSettings.passkeys: true` (and `passkeys` on `session_create`) relays
  the passkey requests of a session's pages to the person in control, who
  answers each one with their own authenticator from `<openbase-browser>` or
  the handoff page. A request made while the agent holds control is refused
  at once. New events `passkey.requested` and `passkey.ended`, endpoints
  `/live/{id}/passkeys`, and `answerPasskey` in `@openbase/embed`
  ([docs/passkeys.md](docs/passkeys.md)).
- The control link the MCP `live_view` tool returns is now the agent's: it
  still watches and sends input, but it cannot take control as a person,
  answer passkey requests, or approve a held action unless
  `safeActions.mcpApprove` lets the agent approve (`403`). Embed control
  tokens, the control links of `GET /v1/sessions/{id}/debug` and handoff
  links work as before. The live view's actions list adds `canApprove`.

### Sandboxes

- Core dumps are off for every process in a session sandbox and function container. On hosts whose `kernel.core_pattern` pipes to a handler such as `systemd-coredump`, a renderer crash was reported minutes late (the crashed process stayed alive while the host read its memory) and its dump, holding the page's memory, was kept on the host's disk; the crash is now reported within milliseconds and no core dump is written.

### Sandboxes

- A page that runs out of memory now costs only its tab. Before, on a small sandbox such a page could kill the browser process too, ending the session and every other tab with it. The Docker runtime now starts every sandbox process at `oom_score_adj` -999, and once Chromium is up the agent puts its browser process and zygotes, which Chromium sets to 0, back there; the kernel now kills Chromium's renderers, then its restartable utility and GPU processes, before the browser, the agent or the display and audio servers. On Kubernetes this holds only for Pods with the Guaranteed QoS class (`OPENBASE_K8S_CPU_REQUEST` equal to `OPENBASE_SESSION_CPUS`).

### Sessions

- `GET /v1/x/sessions/{id}/audio/stream` is a duplex audio WebSocket for voice agents: the session's speaker out in 10 or 20 ms PCM frames, each with a sequence number, a dropped count and a capture time, and PCM in to its microphone, with `ping` (server clock, microphone audio queued) and `clear` (barge-in). A client that reads slowly loses the oldest frames, never the newest, and gets at most `queueMs` plus a round trip of old audio. The server reads up to two minutes of microphone audio ahead, so `ping` and `clear` sent behind a whole text-to-speech reply act at once, and a connection that drops without a close message stops its queued audio at once and frees its slots. Measured medians: page tone to client 51 ms, client audio to the page's `getUserMedia` 100 to 350 ms on a busy host, steady within a stream. See [docs/audio.md](docs/audio.md#duplex-stream) and [examples/audio-stream](examples/audio-stream/main.go).

### MCP

- Site atlas: each run on a site teaches OpenBase its affordances (search box, login form, pagination, filters, with durable locators), the endpoints its pages call (method, path template, auth kind, response shape hash), the rate limits and blocks it showed and the pace to keep, and compiled skills registered for it. navigate to a known origin adds a note of at most five lines saying what the site offers; the new `site_atlas` tool lists everything with provenance, confidence and expiry. Structure only: no page text, values, header values, cookies or anything that looks like a secret or personal data. Per project; admins can put projects in a share group. Nothing is learned in strict-privacy or stealth sessions. See [site-atlas.md](docs/site-atlas.md).

### API

- `GET`/`DELETE /v1/x/site-atlas`, `GET /v1/x/site-atlas/origins`, `GET /v1/x/site-atlas/sharing`, `PUT /v1/x/site-atlas/skills`, `POST /v1/x/site-atlas/skills/verify`, `DELETE /v1/x/site-atlas/skills`, and `GET`/`PUT /v1/x/admin/projects/{id}/site-atlas` for share groups.

### MCP

- `verify_run` works on a server whose public URL names another port or host
  than the one it listens on, such as a stack started with
  `openbase up --port 9090`. It used to fail with "could not reach OpenBase";
  it now calls its own API and sessions on its listen address. Proofs and
  dashboard links still show the public URL.

### MCP

- New tools `site_tools` and `site_tool_call`: when a page declares tools through WebMCP (`document.modelContext`), agents can list them, with their input schemas, and call them instead of clicking through the page. `navigate` says when a page offers tools. Everything the page writes about its tools is capped and labelled page-provided. Requests a tool makes go through safe-action holds like a click's. See [docs/webmcp.md](docs/webmcp.md).
- New setting `OPENBASE_BROWSER_WEBMCP` (default `false`) runs non-stealth sessions, and local-mode browsers, with Chromium's WebMCP feature, so every page can declare tools; without it only sites in Chrome's WebMCP origin trial can.

## v0.3.1

### MCP

- When the OpenBase server, or the tunnel or VPN in front of it, stops answering, `openbase mcp` in remote mode tries it again for about 10 seconds, then serves the page and session tools on this machine's browser under the same names, says so once in the next result and reopens the page the agent was on. It goes back to the server at the next `session_create` that finds it answering. `OPENBASE_FALLBACK=off` turns this off.
- A `navigate` that fails because the bridge's home exit is offline (the server reports it as not connected) runs on this machine's browser the same way. A paused exit, or one that refused the address, is never bypassed. Pages loaded there follow the exit's rules.
- While the bridge serves on this machine, that browser opens only `http` and `https` pages, and never private, LAN, loopback or metadata addresses (except a port `tunnel_open` serves).
- An HTTP status from the server (429, 413, 400, 500...) is reported as the server's answer instead of being read as an outage; only 502, 503 and 504 count as the server not answering. A call the server stops answering while it waits (pings get no answer) now fails over too.
- The bridge no longer sends a call twice after a dropped connection unless the call never reached the server or only reads: an action that may have run is reported with an unknown outcome instead of being repeated. `navigate` to a `javascript:` or other non-web URL counts as an action.
- A panic while serving a call becomes that call's error instead of ending `openbase mcp`, and each run logs to `~/.openbase/logs`, including the stack of a crash.
- A page call that names a session that failed or timed out, or a well-formed id the project has no session for, gets a new session (with the old one's context and tabs when it was this connection's) instead of an error; later calls naming the old id reach the new session. A session the agent released stays ended for every call but `navigate`, and an id that is not a session id is still an error.
- Tools accept the argument names agents commonly guess, such as `x`/`y` for `scroll`'s `dx`/`dy`, `href` for `navigate`'s `url` and `session_id` for `sessionId`; the documented schemas are unchanged. `evaluate`'s `function` is called (`(source)()`), and `type` does not read `keys` as text.

### Install ergonomics and onboarding

- Added the zero-dependency `@afterfault/openbase` npm/`npx` wrapper (`packages/cli`): downloads the platform's official `openbase` release archive over HTTPS (refusing TLS downgrade redirects), verifies SHA-256 against `SHA256SUMS`, and caches the verified binary in a persistent user cache path so `npx @afterfault/openbase connect <client> --local` works permanently.
- Surfaced Homebrew (`brew install afterfault/tap/openbase`), `npx`/`npm`, shell, and PowerShell install options up front and updated `install.sh` and Homebrew caveats to highlight zero-Docker `--local` mode before Docker `openbase up`.
- Reordered `README.md` and `docs/quickstart.md` so developers start in 15 seconds with zero Docker (`--local`) and scale up cleanly to Docker / Kubernetes infrastructure (`openbase up`), with a 3-way comparison of OpenBase vs local browser drivers vs hosted browser APIs.
- Scoped the embed SDK package as `@afterfault/openbase-embed` (`packages/embed`, Apache-2.0) to match the `afterfault` npm organization alongside `@afterfault/openbase`.

### Local mode, performance and client setup

- `openbase connect opencode` (alias `open-code`) adds first-class OpenCode support (user `~/.config/opencode/opencode.json` / `.jsonc`, `$OPENCODE_CONFIG`, `$OPENCODE_CONFIG_DIR`, and project `opencode.json`, both local stdio and remote HTTP).
- Local mode now falls back to Brave and cached Playwright Chromium (`ms-playwright` / `PLAYWRIGHT_BROWSERS_PATH`) when Chrome, Chromium, Edge and Chrome for Testing are not installed, and fixes cross-OS candidate path resolution on Windows.
- Faster, lighter local daemon and CDP multiplexer: eliminated per-connection goroutine leaks on short-lived daemon calls, zero-copy NUL-framed CDP envelope parsing and event pass-through, single-allocation outbound framing, coalesced socket writes, 1-byte read removal in `DialCDP`, in-memory `userAgentMetadata` caching, and faster daemon dial backoff (`10ms` start).
- Faster, lighter browser driver: zero-copy `axValue` decoding and buffer reuse in snapshots and `observe` diffs, zero-retention `PostBytes` tracking and early-skip of ignored `Network.*` events, fixed-capacity ring buffers for logs and network history, smaller per-connection stream buffers (`64 KiB` vs `1 MiB`), 1-RTT pipelined tab domain enabling, event-driven `waitLoad` wakeups on `Page.loadEventFired`, and removal of a duplicate `Page.getLayoutMetrics` call on element screenshots.
- `openbase b chain` reuses one daemon socket connection and one browser lookup across all chained commands.

### Stealth

- The rest of a stealth session agrees with that identity, in pages, iframes and dedicated and shared workers alike: an Intel UHD 620 WebGL GPU (ANGLE, Direct3D 11) with that GPU's limits (never above what SwiftShader supports) and extensions in place of SwiftShader; the speech voices Chrome on Windows lists for the session's language; Windows font names (Calibri and Cambria through metric-compatible fonts) and none of the image's Linux font names; at most 8 cores; and no sign of a DevTools client in how logged errors are read.
- A stealth session given no locale or time zone takes them from where its traffic leaves: it looks up its exit's country the way its traffic leaves (Cloudflare's trace page by default) and uses that country's locale, time zone and `Accept-Language`. `OPENBASE_STEALTH_GEO_URL` points the lookup elsewhere, or `off` turns it off. A failed lookup leaves the session as before. The lookup is never reported as one of the session's navigation violations, and it is skipped where the session's allowed domains or navigation policy would refuse it, where it is offline, and where its proxies are chosen per domain.
- The stealth bench compares two stacks side by side (`BENCH_ARMS`), reads public bot-detection pages, and checks workers, iframes, fonts and voices against the page.

## v0.3.0

### Sessions

- A create over a project's concurrency or the server's caps is refused with `429` at once, also during a burst, instead of waiting for every create ahead of it. API errors and created sessions carry `Server-Timing: app;dur=<ms>`.
- `browserSettings.audio: true` gives a session a virtual speaker and microphone. Pages play sound and get the microphone without a prompt. Sessions without it are unchanged and run no audio server. See [docs/audio.md](docs/audio.md).
- `GET /v1/x/sessions/{id}/audio/speaker` streams what the session plays, and `GET /v1/x/sessions/{id}/audio/mic` plays what you send into its microphone: WebSockets of raw 16-bit mono PCM at 48000 Hz, or 8000, 16000 or 24000 with `rate`.
- The browser image includes `pulseaudio` and `pulseaudio-utils`.
- `browserSettings.camera: true` gives a session a virtual camera. `PUT /v1/x/sessions/{id}/camera` shows a PNG, JPEG or GIF image (an animated GIF loops), a YUV4MPEG2 video or an MJPEG video; `GET /v1/x/sessions/{id}/camera/frames` is a WebSocket that shows each JPEG or PNG frame you send. Pages already using the camera switch at once. No kernel module is needed. Sessions without it are unchanged. See [docs/camera.md](docs/camera.md).
- `POST /v1/x/sessions/{id}/permissions` grants an origin the camera, microphone, notifications, clipboard or geolocation for the rest of the session; `DELETE` resets the grants.
- A session whose browser misses its start time is retried with twice as long, up to `OPENBASE_SESSION_START_TIMEOUT_MAX`, instead of the same time again. On a host that starts browsers a little slower than `OPENBASE_SESSION_START_TIMEOUT`, creates now succeed on the retry instead of failing every attempt.
- A create that fails because the browser did not start, for a reason a busy host explains, says that creating the session again is safe and which settings help (`OPENBASE_SESSION_START_TIMEOUT`, `OPENBASE_WARM_POOL_SIZE`).

### MCP

- `OPENBASE_OOPIF=1` (opt-in) reads and acts on cross-site (out-of-process) iframes: snapshots inline their content and their elements get frame refs such as `f2e42`. See [docs/out-of-process-iframes.md](docs/out-of-process-iframes.md).
- `navigate` with no session, or after the current session was released, starts a session with the defaults and its result begins `Started session <id> ...`. Other page tools with no session say that `navigate` or `session_create` starts one.
- `session_create timeoutSeconds` and `session_extend seconds` outside 60 to 21600 are clamped, and the result says which value was used, instead of failing.
- `navigate` failing with `net::ERR_TUNNEL_CONNECTION_FAILED` names the home exit the session uses (and whether it is paused) and how to go on. `egress.exit: "none"` creates a session without a home exit, also over the bridge's `--exit` default; no exit can be named `none`.
- `select_option` also works on a `<label>` of a `<select>`, on a wrapper holding one `<select>`, and on a wrapper holding one combobox (ng-select, react-select).
- `screenshot` of one element leaves out fixed and sticky elements drawn over it (a sticky header, a floating button), and shows them again right after.
- Sessions the MCP server starts by itself (`navigate` with no session open, or a replacement for one that ended) now use the home exit set with `openbase mcp --exit` or `OPENBASE_EXIT`. Before, only `session_create` used it, so an agent that just navigated browsed from the server's own address. HTTP clients can send the exit in the `X-OpenBase-Exit` header.
- `openbase mcp` no longer exits when the OpenBase server is unreachable or its settings are missing, which MCP clients showed only as "connection closed". It starts within seconds and lists `openbase_status`, which says what is wrong (nothing answers at the URL, a refused key, no key at all) and how to fix it, then retries by itself and lists the browser tools once the server answers. The missing-key error now explains that MCP clients pass the key in the server's settings, which a shell run does not have.
- `tunnel_open port=<port>`: an agent behind the stdio bridge (`openbase mcp`, which the Claude Code plugin and `openbase connect` use) opens a tunnel to a dev server on its own machine and attaches it to its session in one call. It needs no shell, no CLI and no API key in its environment, and says plainly when nothing listens on the port. The server's instructions, `navigate` and the Claude Code skills now point agents to it.
- A page tool on a page that stops answering (a bot-check page whose script loops, a hung tab) ends after 1 minute, or 90 seconds for `navigate`, plus any `timeoutMs` it was given, and says to start a fresh browser with `session_create`, instead of waiting until the client gives up. Calls holding an action for a person's decision have no such limit.
- `wait_for` with `timeMs` says how long it waited.
- Over the stdio bridge to a server, the `mode: remote` line is on the first result and on errors only; `_meta.openbase.mode` is still on every result.
- `session_create` takes `audio`. New tools `audio_record` (the speaker for up to 120 seconds, saved as a WAV file) and `audio_play` (a WAV, MP3, FLAC or Ogg file from a URL or base64 into the microphone).
- `session_create` takes `camera`. New tools `camera_set` (a file from a URL or base64 onto the camera) and `permissions_grant` (an origin's permissions, so no prompt appears).
- navigate remembers the pages a project's agents reach on each site (host and path, no query string). When an agent lands on a missing page, an error page or a bot check, the result lists up to five pages on that site that worked, closest to the requested URL first. Nothing is kept for strict-privacy or stealth sessions; pages expire with `OPENBASE_RETENTION_DAYS` and are deleted with the project.

### arm64 images

- The control plane, browser and functions images are published for
  linux/arm64 next to linux/amd64, as one multi-arch tag, so Apple Silicon
  Macs and arm64 Linux hosts (such as Graviton) run OpenBase natively. The
  browser image ships the same Debian Chromium build on both architectures.
- `openbase up` pulls an image again for Docker's own architecture when the
  local copy is for another one (such as an amd64 image pulled before arm64
  builds existed), and keeps the local copy when the registry has no build
  for it.
- `install.sh` installs the arm64 build on an Apple Silicon Mac also from a
  terminal running under Rosetta, and `install.ps1` the arm64 build on
  Windows on Arm also from an emulated x64 PowerShell.
- A daily workflow moves the browser image's Chromium to Debian's newest
  build for both architectures and opens a pull request with the change.

### Connecting agent tools

- `openbase connect <client> --local` connects a tool to a Chrome on this machine (local mode): it writes `openbase mcp` with `OPENBASE_MODE=local` and needs no server and no API key, so it works on a machine without Docker. It never writes a key, even when one is configured.
- `openbase connect <client>` with no server configured now names `--local` in its error.
- The Windows installer's last line names `openbase connect claude-code --local` as a first step that needs no Docker.

### Home exit

- A home exit on a network with no IPv6 route no longer fails sites that list IPv6 addresses first (example.com, many large sites) with ERR_TUNNEL_CONNECTION_FAILED: it tries IPv6 and IPv4 addresses side by side, 250 ms apart, and uses the first that connects.
- A home exit no longer drops after one late ping: both sides allow three in a row, which a laptop under memory pressure hit every few minutes. A page load that starts while a recently connected exit is reconnecting waits up to 10 seconds for it instead of failing with `ERR_TUNNEL_CONNECTION_FAILED`.

### Local mode

- `openbase browser install` on Linux checks that the Chrome for Testing it downloaded can start. When system libraries are missing (common on a fresh server), it names them and prints the command that installs them; a browser that fails to start for that reason says the same instead of "see the daemon log".
- A headless local browser presents to sites as the same browser with a window: no `HeadlessChrome` in the User-Agent header, `navigator.userAgent` or the client hints (pages, frames and workers, from the first request, across navigations), with the browser's own brands, versions and platform kept; `navigator.webdriver` is `false`; the window and screen are 1920x1080 instead of 800x600. Bot defences that refused the headless name (an "Access Denied" 403, a refused HTTP/2 stream, a CAPTCHA, an "update your browser" page) let it in as they let in the person's own Chrome. Headed browsers also start with `navigator.webdriver` off.
- `openbase mcp` drives a Chrome (or Edge) on your own machine by default: no Docker, server or network needed, `localhost` reachable directly, and `initialize` answers at once. See [docs/local-mode.md](docs/local-mode.md).
- `OPENBASE_MODE=auto|local|remote` chooses where tools run. In `auto`, a configured server still serves the server-only tools, page tools fall back to the local browser when the server does not answer, and a Linux box with no display and a server on loopback keeps using that server.
- Every result ends with the mode that served it and carries `_meta.openbase.mode`; `openbase_status` reports both modes and why.
- Many `openbase mcp` processes share one browser through a per-user daemon, each in its own browser context, so one agent never sees or closes another's tabs.
- New commands: `openbase browser install` (Chrome for Testing into `~/.openbase/browsers`) and `openbase browser status`. New settings: `OPENBASE_CHROME`, `OPENBASE_LOCAL_HEADED`, `OPENBASE_LOCAL_PROFILE`, `OPENBASE_LOCAL_DIR`.
- Safe-action holds work in local mode: `session_create` takes `safeActions`, and with your policy file (`~/.openbase/local/safe-actions.json`) the local browser holds form posts, purchases, sends and deletes of every session, `openbase b` sessions included, until you decide them. A session can only tighten your file. See [docs/local-mode.md](docs/local-mode.md#safe-actions).
- `openbase b pending [--all]`, `approve <id>` and `reject <id>`. Approving is always your click on a confirmation page on your screen; an agent can list and reject, never approve. `list_pending_actions`, `approve_action`, `reject_action` and `decide_action` work in local mode.
- A long local directory (`OPENBASE_LOCAL_DIR` or a deep home, common in CI and containers) no longer fails with `bind: invalid argument`: when the socket path would pass the system's limit, the daemon's socket moves to a short directory only you can open.

### CDP gateway

- A client sending a very large CDP message is no longer disconnected when the browser is slow to take it: a missed ping reply while a message is part way through is expected, and the idle timeout still ends a client that stops sending.

### Browse commands from the shell

- `openbase b <command>` drives a browser on your own machine from the shell: `goto`, `snapshot` with `@e` refs (`-i`, `-c`, `-s`, `-D` diffs, `-a` annotated screenshots), `click`, `fill`, `type`, `press`, `select`, `hover`, `scroll`, `wait`, `text`, `html`, `js`, `eval`, `screenshot`, `responsive`, `pdf`, `console`, `network`, `perf`, `cookies`, tabs, `viewport`, `status` and `stop`. See [docs/cli-browse.md](docs/cli-browse.md).
- It runs in the local-mode daemon and browser. The first command starts them; a warm command takes about 30-50 ms.
- Each caller gets its own session (browser context, tabs, cookies, refs, logs): `--session`, then `OPENBASE_SESSION`, then the Claude Code session, then the nearest non-shell parent process.
- Refs stay stable across snapshots of one page and fail with a clear message once the page navigates.
- Screenshots are written with form fields masked, network URLs hide credentials, and cookie values need `--values`.
- Fixed: a tab opened while target discovery was attaching it could be used before its network and console tracking was on, so the first page load in a new local-mode context went unrecorded.

### Browse commands: logins, handoff and the missing commands

- `openbase b handoff [url]` opens the session's page in a browser window on your screen for a login, CAPTCHA or confirmation, and returns when you click **Done, hand back** (or close the window, run `openbase b handback`, or the timeout passes). The session keeps the window's cookies and storage. The MCP `handoff` tool does the same in local mode. See [docs/local-mode.md](docs/local-mode.md#handoff).
- `--profile <name>` keeps a session's cookies and localStorage as a saved login under `~/.openbase/local/logins` (owner-only; DPAPI-encrypted on Windows), restored on the next session and across restarts. Sessions without it stay empty, as before.
- `openbase b cookies import --from chrome|edge [--domain d]` copies cookies from your own browser after you allow it on a consent page on your screen, which lists the domains and cookie counts; Deny, closing it or no answer copies nothing. macOS Keychain, Linux v10/v11 and Windows DPAPI cookies are read; Windows app-bound (v20) cookies are counted and left behind, with handoff as the way in.
- `openbase b cookies import <file>` reads JSON cookie lists, Playwright storage states and Netscape `cookies.txt`.
- New commands: `upload`, `dialog accept|dismiss` (dialogs are accepted by default, and each command notes the dialogs it met with their text), `diff <url1> <url2>`, `chain` (several commands in one call), and `snapshot -C` (`@c` refs for clickable elements with no role) and `-d N`.
- `header`, `useragent`, `links`, `forms`, `attrs`, `css`, `is` and `storage` replace the `js` workarounds. A header or user agent applies to the caller's session only, also to tabs and popups opened later; a Chrome, Edge or Opera user agent gets matching client hints. `forms` never reads password values, and `header` and `storage` show values only with `--values`.

### Claude Code plugin

- New `browse` skill (`/openbase:browse`): QA passes, design reviews and dev-server checks with `openbase b` shell commands on the local browser, with no MCP tool schemas in context. It covers the command loop (goto, snapshot refs, act, verify), screenshots saved to files and read back, console and failed-request checks, responsive sets, sign-ins through `handoff` and `--profile`, per-session isolation, and `stop` when done. docs/claude-code.md explains when to use it instead of the MCP tools and maps a browse CLI's commands to `openbase b`.

### Docs

- The `openbase b` quick start (docs/cli-browse.md) fills and clicks the refs
  its sample sign-in page has (`@e2`, `@e4`).
- The benchmark reproduce steps run `scripts/stack.sh` from `bench/`, where
  they `cd` to.
- docs/embed.md names where live-view links come from
  (`GET /v1/sessions/{id}/debug`) instead of a command that does not exist.
- A docs test (docs/doccheck) checks every link and anchor, every
  `openbase` command, subcommand and flag against the real help, every API
  call against the server's routes, and the make targets, scripts and test
  names that shell examples use; CI runs it.

### Safe actions

- A project can have a minimum hold policy that sessions cannot loosen: `PUT /v1/x/admin/projects/{id}/safe-actions` with the admin key (the project API key gets 401), or `OPENBASE_SAFE_ACTIONS_MINIMUM` for every project without its own. With `{"mode":"hold"}`, a session created with no `safeActions`, with `mode: off` or with allow rules still holds what the minimum holds, and its own rules can only add holds. Sessions that set `mcpApprove` or `onTimeout: approve` are refused with 403 unless the minimum allows them (`allowMcpApprove`, `allowOnTimeoutApprove`). Without a minimum nothing changes. See [docs/safe-actions.md](docs/safe-actions.md#project-minimum).
- A checkpoint fork gets its source session's own policy with the project's current minimum, enforced by the restored session agent; a fork whose restored browser cannot hold what the minimum requires is refused instead of starting on the source's policy.
- A session with a minimum does not start on a session image older than the control plane, which would ignore the minimum; the create fails saying to update the image.
- `openbase up` says how to require holds in every session.

### Stealth

- Stealth sessions present as Google Chrome on Windows: the User-Agent header, `navigator.userAgent`, `navigator.platform`, and the platform in `navigator.userAgentData` and `Sec-CH-UA-Platform`, in pages, frames and workers, across navigations. Some sites refuse Chrome on Linux from a server's address and let the same browser in as Windows. Sessions without stealth keep Chromium's Linux identity.
- The stealth bench takes `BENCH_EXIT` to load its sites through a home exit.

### CLI

- Windows has a one-line install: `irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex`. Like install.sh it takes a release tag only, verifies the zip against SHA256SUMS and installs nothing on a mismatch, never asks for administrator rights, and adds its folder to the user PATH (`OPENBASE_NO_MODIFY_PATH=1` to skip). It can replace an openbase.exe that is running.

## v0.2.0

### Element targeting

- Selectors wait for their element: `click`, `hover`, `type`, `fill` and
  `select_option` look until a visible, clickable match appears, for up to 3
  seconds by default; `timeoutMs` sets the wait per call (at most 30000). An
  invalid selector still fails at once.
- Selectors search open shadow roots and same-origin iframes, for CSS, `text=`,
  `role=`, `:has-text()` and `nth=` alike. A selector that matches nothing on
  a page with cross-origin frames says so and gives their URLs.
- A click blocked by a cookie banner, consent box or modal names the buttons
  likely to close it, with refs, without clicking any of them. Elements inside
  shadow roots are no longer reported as covered by their own host.
- Text matching ignores the source of inline scripts and styles.

### Search and fetch

- The default SearXNG engines are now Yahoo, Yandex and Wikipedia's full-text
  search, chosen by measurement from datacenter addresses; Bing (unrelated
  results), Startpage and Mojeek (blocked) and the stock Wikipedia engine
  (fails on questions) are out.
- OpenBase checks each enabled engine at start-up and every
  `OPENBASE_SEARCH_PROBE_INTERVAL`, asks only the ones that answer, and shows
  each engine's state in `GET /healthz`. When nothing usable comes back,
  `/v1/search` answers `503` with each engine's reason instead of an empty
  or unrelated list. A search that answered with some engines down, or from
  the fallback, says so in `X-OpenBase-Search-Degraded`.
- Optional search providers with your own key: `OPENBASE_SEARCH_PROVIDER` =
  `exa`, `parallel`, `brave` or `tavily`, with SearXNG as the fallback when
  `OPENBASE_SEARCH_URL` is set too ([search](docs/search.md)).
- Fetch: the browser engine waits for in-browser bot checks to finish and for
  pages that render late; the http engine sends `Accept-Language` and retries
  refused or script-only pages once in the browser; `markdown` and `text`
  apply `OPENBASE_FETCH_MAX_BYTES` to the converted output
  ([fetch](docs/fetch.md)).

### Docs and dashboard

- The README leads with what agents and the apps built on them get from
  OpenBase, has an early-preview note, restores the feature, media, terminal
  and docs sections, and has a new hero recorded at 1600 px: an agent app
  (`scripts/demos/fleet`) that embeds four live sessions, one of which a person
  takes over and hands back (`scripts/demos/hero.mjs`). The
  session page header in the dashboard is one line with the status, and the
  facts sit in a single row.

### Embedding

- `GET /v1/x/sessions/{id}/events` (SSE, and `/events/ws`): a session's
  activity as typed, versioned events (`step.*`, `pointer`, `navigation`,
  `tab.*`, `dialog.*`, `hold.*`, `control.changed`, `session.expiring`,
  `session.ended`, `account.*`) with a per-session `seq`; resume with
  `Last-Event-ID` or `?after=`. Schemas in [spec/events/](spec/events/).
- `POST /v1/x/sessions/{id}/embed-tokens` mints `view` or `control` tokens
  that carry no API key or CDP URL; revoking a session's links closes open
  streams within about a second. `openbase embed token SESSION [--control] [--ttl 15m]`.
  A token is signed with its lifetime, and renewing it never goes past it.
  Tokens go in the `X-OpenBase-Embed-Token` header or a WebSocket
  subprotocol; streams are capped per token and per session
  (`OPENBASE_EVENT_STREAMS_PER_TOKEN`, `OPENBASE_EVENT_STREAMS_PER_SESSION`).
- Take control and give back: while a person holds the browser, driving MCP
  tools return `human_in_control` at once; `wait_for_human` without a
  `handoffId` waits for them, and `control_state` shows the holder. A
  running tool stops at its next step, and CDP clients get a
  `human_in_control` error for commands that act on the page (or a retryable
  `human_in_control_unknown` error when the holder cannot be read).
- MCP results carry `_meta.openbase` (session id; on `session_create` and
  `session_use` also viewer and events URLs and a view token).
- `@openbase/embed` (`packages/embed`, Apache-2.0): `<openbase-browser>`,
  `<openbase-connect>`, React wrappers and a headless `connect()` client,
  about 8.5 KB gzipped.
- Connected accounts: `POST /v1/x/accounts/connect`, `GET` and
  `DELETE /v1/x/accounts`, and the MCP tools `account_connect`,
  `account_wait`, `accounts_list` and `account_delete`: a person signs in
  once and sessions with the saved context start signed in.
- [docs/embed.md](docs/embed.md) and [examples/embed-ade](examples/embed-ade).

### Privacy and isolation

- A privacy setting per project and session (`standard`, `strict`): stored
  frames and screenshots have form fields painted over, inside closed shadow
  roots too; `strict` stores no recording or screenshot. See
  [docs/privacy.md](docs/privacy.md).
- Stored objects are encrypted under a key per project, local or in the
  project's own Vault transit engine, and bound to their object id; deleting
  a project destroys its keys. Unencrypted objects are refused unless
  `OPENBASE_ALLOW_UNSEALED_BLOBS` is set for an upgrade. See
  [docs/encryption-at-rest.md](docs/encryption-at-rest.md).
- The CDP log keeps parameters only of known commands; `perf_trace` HARs keep
  no request bodies, and only timings under `strict`; MCP steps never keep
  typed or chosen values.
- `POST /v1/x/links/revoke` ends every live-view, recording and handoff link
  of a project at once.
- MCP clients sharing a key see and drive their own sessions by default:
  `sessions_list all=true` and `session_use force=true` reach the others. See
  [docs/mcp.md](docs/mcp.md#session-owners).
- [docs/security-model.md](docs/security-model.md) lists each boundary and
  the CI test that checks it.

### Receipts (v0)

- A person's approval of a held safe action now gets a signed receipt once the
  site answers: who approved it and when, what they were shown, the request,
  the order ID when one is found, and the agent's choice, sealed before the
  request left the browser. Signed with the project's Web Bot Auth key.
- `GET /v1/x/sessions/{id}/receipts`, `DELETE .../receipts/{receiptId}`,
  `PUT .../actions/{actionId}/choice` and `openbase receipts list|show|verify|delete`;
  verify needs a key you trust (`--key`, `--directory` or `--expect-agent`) and
  works offline with a saved key. See [docs/receipts.md](docs/receipts.md).
- Action records carry `shownDigest`. An approval that passes it back is refused
  (`409`) when the record changed since it was shown, and a held request's
  fields are fixed once stored. The live view and `openbase actions approve`
  send it (`actions approve --shown DIGEST`).

### Stealth mode for personal sessions

- Personal sessions (a context from `openbase login`, a context created with
  `personal: true`, or `browserSettings.mode: "personal"`) run in stealth mode
  by default: no automation flags, Chrome's own brands in User-Agent Client
  Hints, a desktop screen and work area the window fits on, and the person's
  locale and time zone. `browserSettings.stealth` (or Browserbase's
  `advancedStealth`) turns it on or off for any session, and
  `/v1/x/stealth/settings` sets a project's default and default proxies
  ([stealth](docs/stealth.md)).
- Stealth sessions never sign with Web Bot Auth; asking for both is refused.
  Automation sessions sign as before.
- The bandwidth diet relays a stealth session's traffic untouched, so the TLS
  fingerprint a site sees is Chromium's own.
- External proxies accept `socks5` and `https` with credentials, and a
  `geolocation` that sets a stealth session's time zone and locale.
- CAPTCHA and bot-challenge detection (Cloudflare and Turnstile, reCAPTCHA,
  hCaptcha, DataDome, HUMAN): `session.challenge.detected` and
  `.resolved` webhooks, `GET /v1/x/sessions/{id}/challenges` with screenshots
  and boxes, and the MCP `list_challenges` tool. OpenBase does not solve
  them; the agent hands the step to a person (`handoff`, `wait_for_human`),
  and `browserSettings.solveCaptchas` is still refused with `400`.
- MCP `session_create` takes `stealth`, `mode` and `humanInput` and resolves
  stealth the same way as `POST /v1/sessions`.
- `openbase verify`, the eval tasks and the bench create their sessions with
  `mode: "automation"`, so they never run in stealth.
- `browserSettings.humanInput` paces the MCP tools' clicks, typing and
  scrolling like a person.
- `bench/stealth` compares sessions with stealth off and on
  ([results](docs/benchmarks.md#stealth)).

### Agents

- Safe actions over MCP: a click (or other page tool) whose request is held
  now returns within about a second with `request held: <action id> (<method>
  <url>), awaiting a decision`, instead of waiting for the whole hold. The
  action stays in `list_pending_actions` until it is decided or times out,
  and the next call to the session reports a timeout or a decision made
  elsewhere. `navigate` does the same, and `record_flow` stops at the
  first held page load and reports `recorded N of M steps`. New
  `decide_action` tool (`decision=approve|reject`).
- A rejected or timed-out page load (a form post, a link) shows a "Request
  blocked" page that says nothing was sent, instead of Chromium's error page.
- New MCP `drag` tool: onto an element or by `dx`/`dy` pixels, with real
  mouse events and HTML5 drag-and-drop events for pages that use them,
  inside iframes too. A target out of view is scrolled to with the mouse
  wheel during the drag; when it cannot be reached, or the drop cannot be
  confirmed, `drag` says so. `record_flow` takes `drag` steps.
- Sessions created without a viewport, and warm pools that name none, now
  open at 1280x800 (was 1024x768), where most sites show their desktop layout.
- The MCP tool that returns a session's recording is now named `recording`.

### Install

- `install.sh` run as root installs the binary owned by root. Before, the
  binary kept the owner recorded in the release archive.

### Live view

- Reading a session's pages from the live view (`/live/{id}/pages`) wakes a
  session that idle sleep paused, instead of answering `503`.

### Production gate

- Fast admission: `OPENBASE_MAX_SESSIONS` and the new `OPENBASE_MAX_STARTING`
  default to `auto`, caps derived from the Docker host's CPUs and memory
  (`50` and `10` in the Helm chart and the operator). A create over either is
  answered `429` at once, with `Retry-After` and a message that says what is
  full and how long to wait, e.g. `capacity: 4 starting, retry in 5 s`.
- The compose file and `openbase up` keep two browsers ready
  (`OPENBASE_WARM_POOL_SIZE=2`; `0` turns the pool off), and the shorthand
  pool grows with demand up to four times its size. Refills run alongside
  cold starts up to the pool's size.
- A sandbox that fails to start is retried once with a fresh one, and a start
  failure names its cause: a docker create or start timeout, out of memory,
  an exhausted address pool or ports, a missing image, or a session that ended
  before its browser started.
- A container whose create timed out is removed, with its function volume
  and its session network, instead of staying behind in the Created state.
- MCP session state (client, API key and owner label, the sessions it
  started or chose to use, current session, eval run) is kept in Postgres, so
  any replica serves an MCP client's next request and a client carries on when
  its replica dies. `DELETE /mcp` ends the MCP session and its run; `GET /mcp`
  answers `405`.
- [docs/slo.md](docs/slo.md) states the service level objectives, how each
  is measured, and the nightly gate that checks them before a release.
- Chromium 156.0.8078.114 in the browser image.

### MCP record_flow in safe-action sessions

- When a step gets its page load held, `record_flow` reports the hold at once,
  so the agent can still decide it before the hold times out. The video of the
  flow up to the hold is saved after the call returns, and the next call to the
  session gives its links.
- A page load held just after a step finished, or after the last step, also
  stops the flow with "recorded N of M steps: step K (...) got a page load
  held" instead of the recording waiting on the frozen page.
- A failed MCP tool call always says something: an error with no text reads
  "the call failed without saying why" rather than an empty message.

### Search defaults and change notes

- Web search is on by default. The compose file runs its `searxng` service
  without a profile and `OPENBASE_SEARCH_URL` defaults to
  `http://searxng:8080`; `openbase up` also writes the SearXNG settings the
  service mounts, so search works in its stacks. An empty
  `OPENBASE_SEARCH_URL` still turns search off.
- `POST /v1/search` takes queries of up to 1000 characters, up from 200, so
  multi-hop questions written out in full are no longer refused.
- Changelog entries are now one file per change in `changes/` (see
  `changes/README.md`); `scripts/changes-collect.sh` moves them into
  CHANGELOG.md at release time.

### Session start

- A session whose browser misses its start time, never answers its health
  check, or exits while starting gets a fresh sandbox instead of failing
  (`OPENBASE_SESSION_START_ATTEMPTS`, default 2). With the Docker runtime the
  start timeout grows with the host's load, up to
  `OPENBASE_SESSION_START_TIMEOUT_MAX` (default 4 × the start timeout).
- MCP `session_create` tries once more when the browser did not start, and
  then says how many creates it made and what to do next.
- MCP `tools/list` leaves out `evaluate` while the project has it off, and
  connected clients (the `openbase mcp` bridge included) are told to list
  their tools again when the setting changes.

### MCP and browser

- When a selector matches nothing, the error now names the elements on the page closest to what it asked for, by role and name with a ref the next call can use, for example `closest on this page: button "Sign in" [ref=e42]`. Words in the selector's quoted text, id, classes and attribute values are matched against each element's accessible name; a weak match is left out rather than offered. When nothing is close, the error lists the page's landmarks as before.

### Fewer snapshots in MCP

- Actions (`click`, `type`, `fill`, `select_option`, `press`, `hover`,
  `scroll`, `drag`, `navigate`) now say what they changed on the page:
  URL, title, dialogs, status and result-count text, and elements added,
  removed or changed, grouped by landmark, with refs you can use next.
  A navigation returns an outline of the new page. `observe: "none"`
  turns this off; `observe: "snapshot"` returns a full snapshot.
- `snapshot` takes `find` to search the whole page and return only the
  matching elements, with their refs and the landmark they are in.
- A snapshot longer than `maxChars` starts with an outline of every
  landmark, instead of showing only the top of the page.

### MCP browse profile and query

- `?profile=browse` on the MCP URL (`openbase mcp --profile browse`,
  `OPENBASE_MCP_PROFILE`) lists 21 browsing tools instead of every tool,
  about half the size of the tool list on every turn, with instructions for
  browsing. Tools left out still answer a call by name.
- New `query` tool: the elements a selector matches as JSON (count, text,
  chosen attributes, and a selector for each match), read-only and without
  running page script; a password field's value is never returned.

### MCP sessions

- When an MCP client ends its session (HTTP `DELETE /mcp`, which `openbase mcp`
  sends when the agent exits) or the session idles out, the browser sessions it
  created with `session_create` are released instead of holding a slot until
  their idle timeout. Sessions it only chose with `session_use` keep running.

### MCP sessions that start and heal themselves

- A page tool called with no session open starts one with the
  `session_create` defaults, instead of failing with "no current session".
- When the current session's browser crashes, runs out of memory or times out,
  the next page call starts a session in its place with the same context and
  viewport, reopens its tabs, and says what happened. Released sessions and
  sessions named by `sessionId` are never replaced.
- `session_create` waits up to 60 seconds for a free slot when the server or
  project is at capacity, instead of answering `429` at once.
- `drag` is refused while a person holds control of the browser, like the
  other tools that act on the page.

### Out of memory costs a tab, not the session

- When a page runs its sandbox out of memory, the kernel kills that tab's
  renderer, and the session now stays running: the tab reloads on its next
  call. Before, any out-of-memory kill in the sandbox ended the session as
  `out_of_memory`. A sandbox that stops after running out of memory still
  ends the session with that reason.

### Search

- `POST /v1/search` splits a long question that joins several facts into short keyword queries, one per part, searches them together with the question, and merges the results: one result per page, ranked by how much of the whole question it mentions. Short queries are searched as before.
- A split search lists every query it ran in the new `subQueries` field of the response, the query as sent first.
- `OPENBASE_SEARCH_PLAN` sets when questions are split: `auto` (the default: long multi-part questions on the built-in engines), `off` or `always`.

### CDP gateway

- A client sending a large CDP message (tens of MiB) on a slow or busy link
  is no longer disconnected with `client_closed` for a missed ping: it is
  seen as active while the message arrives, not only when it is complete.

## v0.1.0 (first release)

OpenBase is an open-source browser for AI agents: each session runs in its
own Chromium on your machine, your Kubernetes cluster or your Modal account,
and agents reach it through the Browserbase API, MCP or raw CDP.

### Install and first run

- `install.sh` installs the CLI on macOS and Linux (amd64, arm64) and checks
  it against the release's `SHA256SUMS`; it never uses sudo. Windows zips are
  attached to the release.
- `openbase up` starts the control plane, Postgres and the browser image with
  Docker Compose, creates an API key and saves it for the other commands.
  `openbase down` stops it and keeps the data.
- `openbase demo` runs a timed session against a form page the CLI serves to
  the browser, so it needs no internet or account.
- A dashboard at `/dashboard/` shows sessions, the live browser, recordings
  and agent runs.

### Logins that persist

- `openbase login URL` opens a live view; a person signs in once and the
  profile is saved, encrypted, as a context that later sessions start with.
- Contexts keep a chosen list of profile files, write cookie checkpoints during
  a session, and hold a lease so two writers never overwrite each other.
- Experimental: `--import-from chrome --domain example.com` copies one site's
  cookies from your local Chrome profile.
- Human handoff: at a step the agent must not do, it sends a person a link; the
  person acts in the same browser, presses Done, and the agent carries on.

### Live fork (experimental, Docker)

- `POST /v1/sessions/{id}/fork` copies a running session's cookies, open tabs
  and top-frame local and session storage into 1 to 50 new sessions while the
  source keeps running. Ten forks answered in 262 to 293 ms with a warm pool of
  10.

### Signed agent identity

- Web Bot Auth: sessions can sign their requests with HTTP Message Signatures
  (RFC 9421) and a `Signature-Agent` header, with a key directory that
  verifiers such as Cloudflare fetch. `openbase botauth` manages keys and
  settings.

### Proof of each run

- `openbase verify CHECK_FILE` runs a short YAML check in a real session and
  writes screenshots, timings, console errors, failed requests and a claims
  manifest. The GitHub Action posts the result on the pull request.
- Every session keeps console, network and CDP logs, and recordings with MP4
  downloads. For MCP agents, each tool call is stored as a step with redacted
  input and output, timing and a screenshot, exportable as JSONL.
- Deterministic runs, wire timing, crash reports, a stats timeline,
  `openbase explain-slow SESSION_ID` and OpenTelemetry export.

### Safe-action mode

- Off by default. When on, the browser pauses each state-changing request
  (a form post, a purchase, a delete) until a person or a policy approves it.
  Pending actions show in the handoff page, the API, MCP and
  `openbase actions list|show|approve|reject`.
- The hold-and-approve protocol has a TLA+ model (`spec/tla`) that CI checks
  with TLC on every change; [safe actions](docs/safe-actions.md) lists what it
  proves and the one case it does not cover.

### Bandwidth diet

- `browserSettings.diet`: with `agent`, the page's own site (the registrable
  domain of each page the session opens) connects directly with Chromium's own
  TLS and nothing on it is cut. Third-party ad and tracker hosts are refused.
  On other third-party hosts the diet drops prefetches, prerenders, web fonts,
  video, audio and images over 256 KiB; `strict` also drops their images and
  web manifests. Documents, scripts, fetch/XHR and POST responses always pass
  whole.
- On the third-party hosts it intercepts, the proxy sends the origin the same
  TLS and HTTP/2 handshake the session's Chromium sent it. Bot-check and
  captcha services are never intercepted.
- Bytes are counted per session (`GET /v1/x/sessions/{id}/bandwidth`).
  Measured savings on 50 public pages: [benchmarks](docs/benchmarks.md#bandwidth-diet).

### For agents and frameworks

- MCP server over stdio (`openbase mcp`) or Streamable HTTP (`/mcp`).
- `openbase connect CLIENT` adds it to Claude Code, Codex, Cursor, Gemini CLI,
  Antigravity, Windsurf, VS Code (Copilot), Cline, Roo Code or Zed, and
  `openbase connect --check CLIENT` starts it the way the tool would and opens
  and releases a session.
- Browserbase API and SDK compatibility (Node and Python), checked by a
  conformance suite; examples for LangGraph, CrewAI, the OpenAI Agents SDK,
  Anthropic tool use, browser-use, Stagehand, Playwright and Puppeteer.
- `/llms.txt` and `/llms-full.txt` on every server, and
  [docs/agents/SETUP.md](https://github.com/afterfault/openbase/blob/main/docs/agents/SETUP.md)
  for agents that set OpenBase up themselves.
- `openbase term` streams a live session into a terminal (kitty, iTerm2,
  sixel or truecolor) and sends it your mouse and keyboard.
- `openbase tunnel PORT` makes a local dev server reachable from a session.

### Platform APIs

- Fetch (any page as markdown, with or without a browser), Search, Functions
  (your automation code run next to the browser), webhooks and secrets.
- Contexts, uploads, downloads, extensions, CA certificates, proxies (per
  session or a pool), navigation policies and an egress proxy per session.

### Runtimes

- Docker on one machine, Kubernetes (operator, Helm chart, warm pools,
  autoscaling, replicas, optional gVisor), or your own Modal account.
- On Docker, a session with `idleTimeoutSec` is frozen while no client uses it
  and resumes on the next connection. A sandbox watchdog and a usage ledger per
  project.

### License

- The server and CLI are AGPL-3.0. The examples and the Functions SDK are
  Apache-2.0. A commercial license is available; see
  [docs/licensing.md](https://github.com/afterfault/openbase/blob/main/docs/licensing.md).

### Release files

- CLI archives for macOS, Linux and Windows (amd64, arm64), each with
  `LICENSE`, `NOTICE` and `THIRD_PARTY_NOTICES`; `install.sh`; the
  Docker Compose bundle; the Helm chart; the operator manifests, CRDs and
  admission policy; one `SHA256SUMS` over all of them.
- Images on GHCR, tagged `v0.1.0`: `ghcr.io/afterfault/openbase`,
  `ghcr.io/afterfault/openbase-browser` and
  `ghcr.io/afterfault/openbase-functions`. `images.txt` lists each one with its
  digest.

### Known limits

- The images are built for linux/amd64 only in this release.
- The browser is Debian 13's Chromium 156.0.8078.108, which receives Debian's
  security updates.
