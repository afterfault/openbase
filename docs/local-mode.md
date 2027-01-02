# Local mode

`openbase mcp` drives a Chrome on your own machine by default. There is
nothing to start first: no Docker, no database, no server and no network
connection. The browser uses your IP address and reaches `localhost`
and your private network directly, so a dev server on port 3000 is simply
`http://localhost:3000`.

```sh
claude mcp add openbase -- openbase mcp
```

That is the whole setup. `openbase connect <client> --local` writes the same
entry, with `OPENBASE_MODE=local`, into the config of any tool
`openbase connect --list` names (Codex, Cursor, Gemini CLI and others). The first page tool (`navigate`, `snapshot` and
the others) starts the browser; `initialize` and the tool list answer at
once, without starting anything or touching the network.

## Which browser

`openbase mcp` looks for, in this order:

1. `OPENBASE_CHROME`, when set (an absolute path to a Chrome or Chromium).
2. Google Chrome, installed for everyone or for you.
3. Chromium (Linux and macOS).
4. Microsoft Edge.
5. A Chrome for Testing that `openbase browser install` put in
   `~/.openbase/browsers` (the newest one).
6. Brave, then a Chromium that Playwright downloaded (`~/.cache/ms-playwright`
   on Linux, `~/Library/Caches/ms-playwright` on macOS,
   `%LOCALAPPDATA%\ms-playwright` on Windows, or `PLAYWRIGHT_BROWSERS_PATH`).

`openbase browser status` prints the browser it found and the local daemon,
if one runs. When no browser is found, every page tool answers with the
places it looked and the fix: install Chrome, run `openbase browser install`,
or set `OPENBASE_CHROME`.

The browser runs headless by default, with its own profile under
`~/.openbase/local/<profile>`. `OPENBASE_LOCAL_HEADED` changes how it shows
itself (see [Headless, headed or off-screen](#headless-headed-or-off-screen)). A
headless browser presents to sites as the same browser with a window does:
it never says `HeadlessChrome` in its user agent or client hints (it keeps
the browser's own brands, versions and platform), `navigator.webdriver` is
`false`, and its window and screen are a 1920x1080 desktop. Sites that turn
away headless browsers see your Chrome. OpenBase does not solve CAPTCHAs:
a site that challenges people too still challenges it. It never
opens or changes your own Chrome profile, and it opens no debugging port:
the daemon drives it over a private pipe (`--remote-debugging-pipe`), and
agents reach it only through the daemon's socket, which only you can open.
No other program on the machine, and no other user, can connect to it
through a port.

## Headless, headed or off-screen

`OPENBASE_LOCAL_HEADED` takes four values:

| Value | Browser |
|---|---|
| unset, `false` | headless (`--headless=new`): no window |
| `true` | headed, its windows on the screen |
| `offscreen` | headed, its windows off the screen |
| `auto` | `offscreen` on Windows and on Linux or BSD under X11 (`DISPLAY` set, no `WAYLAND_DISPLAY`); headless elsewhere |

A headless browser hides the plain signs of headless Chrome (see above), but
some edge bot checks still tell it from a browser with a window and answer
with "Access Denied" pages or CAPTCHAs where the same Chrome with a window
gets through. An off-screen
browser is the full, headed Chrome, so a site sees the same browser you use:
your installed Chrome (local mode prefers it over a downloaded Chrome for
Testing, see [Which browser](#which-browser)), your GPU, fonts and screen.

How an off-screen browser behaves:

- Its windows open at a position off every screen at 1280x800 (on Windows,
  Chrome moves them to the furthest it allows, about -26000,-26000), so
  nothing appears on your desktop.
- On Windows a new window does not take the keyboard focus: what you are
  typing in keeps it. Under X11, focus for new windows is the window
  manager's choice.
- Pages behave as in a window you look at: Chrome's occlusion tracking is off
  for this browser, so `document.visibilityState` is `visible` and animation
  frames and timers run at full rate. Screenshots work as in headless mode.
- Like any open window, it can have a taskbar entry.
- `pdf` needs a headless browser: Chrome prints to PDF only when headless.

`auto` runs headless on macOS, which moves windows back onto a screen, and in
Wayland sessions, where a program cannot choose its window's position; set
`true` there to see the window instead. On a machine with no display `auto`
runs headless, and `offscreen` refuses to start, naming `auto` as the fix.

The handoff window (where a person takes over a page) is always on the
screen, whatever this setting says.

One browser runs per profile. When a profile's browser already runs in
another mode for another session, the new session shares it and its result
says so; use another profile (`OPENBASE_LOCAL_PROFILE`) for a browser in a
different mode.

## One browser for many agents

Each `openbase mcp` process (one per agent session) asks a small per-user
daemon for the browser instead of starting its own. The first one starts the
daemon; it listens on a socket in `~/.openbase/local` that only you can open,
runs one browser per profile, closes the browser 20 seconds after its last
client leaves, and exits a minute after that.

A browser can stop answering while its process still runs, for example after
the display driver restarts. The daemon asks the browsers in use every 20
seconds whether they still answer, and closes one that says nothing for 30
seconds. A new session does not wait for that: it gets a new browser if the
running one is silent for 15 seconds, or 30 when others use it. A browser on
the screen is left alone while it is in use. Calls that were waiting on it fail at
once, and the next call starts a new browser, without the earlier tabs. Each
time is a line in the daemon's log, `daemon.log` in the local directory
(`daemon-<time>.log` when a helper of the last browser still has the old one
open, on Windows).

A socket path is limited to about 100 bytes. When the one in your local
directory would be longer (a long home directory in CI, a container or a
sandbox), the socket goes to a short place only you can open instead:
`$XDG_RUNTIME_DIR/openbase-<hash>.sock` on Linux when that is set, else
`/tmp/openbase-<uid>/<hash>.sock` on Linux and macOS, and
`%LOCALAPPDATA%\openbase\<hash>.sock` on Windows. The hash names the local
directory, so each directory keeps a daemon of its own. OpenBase refuses a
`/tmp/openbase-<uid>` that another user owns or that is a symbolic link; if
no short place works, the error says so: set `OPENBASE_LOCAL_DIR` to a
shorter directory.

- Every connection gets its own browser context: its own tabs, cookies,
  storage and cache. One agent cannot see, navigate or close another's tabs,
  and an agent whose process dies takes only its own context with it.
- Logins do not carry over between connections unless you name a
  [saved login](#saved-logins): a context ends with its connection. With
  `OPENBASE_LOCAL_LOGIN=work` (or `session_create login: "work"`), every
  connection that names `work` starts signed in and writes back what
  changes, while still keeping its own tabs.
- `OPENBASE_LOCAL_PROFILE=NAME` runs a separate browser with a separate
  profile directory, for work that must not share a browser process with the
  rest.
- When the browser crashes, the next page call starts it again and says so
  in its result. Tabs and refs from before do not carry over.
- When a tab's page crashes, the next page call reloads it and says so; a
  call that opens another page in that tab (`navigate`, `back`, `forward`)
  opens it without reloading the crashed page first, and a page that crashes
  again within 30 seconds of being reloaded is left on `about:blank`
  instead of being reloaded again ([mcp.md](mcp.md#session-lifetime)).

### After an upgrade

Every client says which daemon protocol it speaks when it connects, and the
daemon answers with its own. When you upgrade `openbase` while MCP clients
still hold a daemon that an older `openbase` started:

- A client of the newer `openbase` asks the older daemon to hand over. The
  older daemon starts no new sessions, lets the sessions it has finish, and
  exits when the last one ends, closing its browser before its socket goes.
  The newer client waits for that, up to 15 seconds, then starts a daemon of
  its own; two daemons never run a browser on the same profile at once.
- If sessions still hold the older daemon after 15 seconds, the call fails
  with a message that names the clients holding them (for example
  `openbase mcp (pid 4120), started by claude (pid 4100)`). End those
  sessions (`session_release`, or restart those apps) or run
  `openbase browser stop`, and try again. Until then the older daemon keeps
  handing over, and a client of the older `openbase` that asks for a new
  session is told so.
- A client of an older `openbase` that meets a newer daemon uses it, as
  before; it never makes a newer daemon hand over.
- A daemon started by an `openbase` from before this hand-over existed
  (v0.3.3 and earlier) cannot hand over. The newer `openbase` does not use it,
  and says what to restart: the apps that run `openbase mcp` with the older
  `openbase`, with the `openbase` processes running now and the programs
  that started them. On Linux and macOS `openbase browser stop` ends it at
  once; on Windows, restart those apps. It also exits by itself a minute
  after its last client leaves.

## Which mode serves a call

`OPENBASE_MODE` chooses: `auto` (the default), `local` or `remote`.

- `local`: this machine's browser, and server tools are not offered.
- `remote`: the OpenBase server named by `OPENBASE_URL` or saved by
  `openbase up`, as before local mode existed ([mcp.md](mcp.md)). When that
  server stops answering, the page tools fall back to this machine's browser
  until the next `session_create` finds it again (`OPENBASE_FALLBACK`, see
  [mcp.md](mcp.md#when-the-server-stops-answering)).
- `auto`: local, unless
  - this is a server box: Linux with no display, and an OpenBase server
    answers on a loopback `OPENBASE_URL` (such as `openbase up` on that box);
    then it uses that server;
  - no local browser is found but a server is configured; then it uses the
    server.

In `auto` with a server configured, page tools still run locally, and the
server-only tools are listed and forwarded to the server. If the server does
not answer, page tools keep working locally and a server-only tool says the
server did not answer and how to fix that. `session_create` with
`where: "remote"` starts a session on the server; when the server does not
answer it starts a local one and says why.

The first result names what served it in its last line, `mode: local (this
machine's browser)` or `mode: remote (OpenBase server at URL)`, and so does
every error and the first result after the mode changes; every result carries
`_meta.openbase.mode` (`local` or `remote`). Whenever the local browser serves page
tools, `openbase_status` reports both sides and why the mode was chosen. When a
server serves every tool (`remote`, or `auto` on a server box),
`openbase_status` is listed only while that server does not answer
([mcp.md](mcp.md)).

## Tools

With no server configured, local mode lists 26 tools. A server lists each
tool below that its configuration turns on (the inbox tools need a mail
domain, for example). The server-only tools answer a call by name with what they need and
how to get it: set `OPENBASE_URL` and `OPENBASE_API_KEY` (or run
`openbase up`), or `OPENBASE_MODE=remote`.

| Tool | Local | Notes |
| --- | --- | --- |
| `openbase_status` | yes | the mode, why it was chosen, the local browser and daemon, and the server when one is configured |
| `session_create` | yes | starts a fresh browser context on this machine, signed in with a [saved login](#saved-logins) when `login` names one; `where: "remote"` asks for a server session instead |
| `session_release` | yes | closes this connection's browser context and its tabs |
| `session_info` | yes | the local session, its tabs and the browser serving it |
| `sessions_list` | yes | the one local session of this connection |
| `navigate` | yes | reaches `localhost` and your network directly; no site memory (a server feature) |
| `snapshot` | yes | same arguments and output as server mode |
| `click` | yes | same arguments and output as server mode |
| `drag` | yes | same arguments and output as server mode |
| `hover` | yes | same arguments and output as server mode |
| `type` | yes | same arguments and output as server mode |
| `fill` | yes | same arguments and output as server mode |
| `select_option` | yes | same arguments and output as server mode |
| `press` | yes | same arguments and output as server mode |
| `scroll` | yes | same arguments and output as server mode |
| `screenshot` | yes | `save: true` writes the file under `~/.openbase/local/screenshots` and returns its path |
| `extract` | yes | same arguments and output as server mode |
| `query` | yes | same arguments and output as server mode |
| `check_page` | yes | same arguments and output as server mode; with [safe actions](#safe-actions) on, only `inTab=true`, since a throwaway browser context is not held |
| `evaluate` | yes | always on: it is your own browser (a server project turns it on per project) |
| `tabs` | yes | same arguments and output as server mode |
| `wait_for` | yes | same arguments and output as server mode |
| `handle_dialog` | yes | same arguments and output as server mode |
| `site_tools` | yes | same as server mode; set `OPENBASE_BROWSER_WEBMCP=true` for the daemon to give every page WebMCP ([webmcp.md](webmcp.md)) |
| `site_tool_call` | yes | same arguments and output as server mode |
| `console_logs` | yes | same arguments and output as server mode |
| `network_requests` | yes | same arguments and output as server mode |
| `handoff` | yes | opens the page in a window on your screen and returns when you click Done, with your cookies and storage kept (see [handoff](#handoff)); `url` and `timeoutSeconds` are local arguments. On a server session it makes a live-view link, as in server mode |
| `session_use` | server only | local mode has one browser session per connection |
| `session_extend` | server only | local sessions have no idle timeout to extend |
| `live_view` | yes | a watch-only page on `127.0.0.1` that streams the session's active tab (see [live view](#live-view)), or in a client that draws MCP Apps views the session's screen in the conversation; on a server session, the server's live-view links |
| `recording` | server only | session recordings are made and stored by the server |
| `audio_record` | server only | session audio (the virtual speaker and microphone) runs in the server's session sandbox |
| `audio_play` | server only | session audio (the virtual speaker and microphone) runs in the server's session sandbox |
| `record_flow` | server only | MP4 and GIF recordings are encoded and stored by the server |
| `verify_run` | server only | proof bundles (video, HAR, trace, digests) are recorded and stored by the server |
| `compile_run` | server only | compiling reads the run's recorded steps, which the server stores |
| `run_function` | server only | compiled functions run in server sessions |
| `repair_step` | server only | answers a compiled-function run on the server |
| `visual_baseline_save` | server only | visual baselines are stored by the server |
| `visual_compare` | server only | visual baselines are stored by the server |
| `wait_for_human` | server only | waits on a server handoff link; a local `handoff` already waits for Done |
| `control_state` | server only | control handoff between agent and person is tracked by the server |
| `upload_file` | server only | files are copied into the session's sandbox by the server |
| `downloads` | server only | downloads are collected from the session's sandbox and stored by the server |
| `run_start` | server only | eval runs and their steps are stored by the server |
| `run_end` | server only | eval runs and their steps are stored by the server |
| `run_info` | server only | eval runs and their steps are stored by the server |
| `contexts_create` | server only | named contexts (saved cookies and storage) are kept by the server |
| `contexts_list` | server only | named contexts (saved cookies and storage) are kept by the server |
| `account_connect` | server only | connected accounts are saved logins kept by the server |
| `account_wait` | server only | connected accounts are saved logins kept by the server |
| `account_delete` | server only | connected accounts are saved logins kept by the server |
| `accounts_list` | server only | connected accounts are saved logins kept by the server |
| `list_pending_actions` | yes | lists what this machine's browser daemon holds for the session (see [safe actions](#safe-actions)) |
| `approve_action` | yes | off unless your [policy file](#your-policy-file) and the session both set `mcpApprove`; even then it only opens a [confirmation page](#who-decides) where you decide |
| `reject_action` | yes | same arguments and output as server mode |
| `decide_action` | yes | `decision=reject` as in server mode; `decision=approve` as `approve_action` |
| `list_challenges` | server only | bot challenges are tracked by the server's sandbox |
| `explain_slow` | server only | timing records are kept by the server |
| `perf_trace` | server only | traces are stored as server artifacts |
| `crash_reports` | server only | crash reports are collected from server sandboxes |
| `inbox_create` | server only | test mailboxes are served by the server |
| `inbox_messages` | server only | test mailboxes are served by the server |
| `tunnels_list` | server only | tunnels bring a port to a cloud browser; the local browser reaches localhost directly |
| `tunnel_attach` | server only | tunnels bring a port to a cloud browser; the local browser reaches localhost directly |
| `tunnel_open` | server only | opens a tunnel from this machine to a server session (remote mode); the local browser reaches localhost directly |

Local mode lists the core profile's dozen page tools by default, as
`openbase mcp` does everywhere; `--profile browse` or `--profile full` lists
more, as on a server, and `openbase_status` answers by name in every
profile. `--tunnel` is ignored in local mode (with a warning): the local
browser reaches your ports directly.

## Handoff

A person sometimes has to step in: a login with SSO or a passkey, a CAPTCHA,
a confirmation. `openbase b handoff [url]` (and the MCP `handoff` tool) opens
the session's page in a browser window on your screen, with the session's
cookies and storage. You do what is needed there, then click **Done, hand
back** at the top right of the page. The window closes, and the agent's
session continues headless with the window's cookies and storage, on the
page you left.

- The window is a separate, visible browser of the same local daemon and
  profile; the agent's own browser stays headless.
- The Done control is drawn by OpenBase in the page, in a closed shadow root
  and its own script world: the site cannot see or click it, and only a real
  click counts.
- Closing the window, `openbase b handback` from another shell, or the timeout
  (`--timeout`, default 10 minutes, at most an hour) also end it; the session
  keeps what the window held then.

## Live view

A local browser is headless by default, so you cannot see what the agent
does. `live_view` returns a link such as
`http://127.0.0.1:41873/5f0c…/` that shows the session's active tab as it
changes, with its title and address above it. Open it in any browser on
this machine.

- It only shows. For a person to take over the page, use
  [handoff](#handoff).
- It follows the agent: to another tab, and to a browser that started
  again after a crash.
- It streams only while a page is open on it (Chromium's screencast, JPEG,
  at most 1280 pixels wide), and takes no lock on the tab, so the agent's
  calls run as before.
- On a high-density screen it is sharp: whenever the page is not moving, the
  view gets a picture at twice the page's scale (at most 2560 pixels wide).
  The page does not notice: its size and `devicePixelRatio` stay the same.
- It listens on the loopback address only, answers only to its own
  address (`127.0.0.1:PORT` or `localhost:PORT`), and needs the random
  token in its path. A web page cannot reach it through a name of its own
  that points at `127.0.0.1` (DNS rebinding): any other `Host` is refused
  before the token is checked. Its page runs only its own script (a strict
  Content-Security-Policy), cannot be framed and sends no referrer. Anyone
  on this machine with the link can watch, so treat it like the screen. Fields are not masked: it shows what the tab
  shows.
- It lasts until the MCP connection ends; calling `live_view` again returns
  the same link.

In a client that draws MCP Apps views (see
[live view in the conversation](mcp.md#live-view-in-the-conversation)),
`live_view` shows the local browser inside the conversation instead, and the
person can take control there: while they hold it, the agent's driving tools
return `human_in_control`, `wait_for_human` waits for them to give it back,
and `control_state` shows who holds it. What they point at is listed by
`annotations`. No page is served on `127.0.0.1` for it; the view reads frames
through the MCP connection. In auto mode the view of a server session goes to
the server.

## Saved logins

By default a session starts empty and forgets its cookies when it ends. A
saved login keeps them instead: the session starts with the cookies and
localStorage last saved under that name and writes back what changes, so a
login made once (by hand with `handoff`, or by import) lasts across
sessions, restarts and reboots.

- **MCP:** `OPENBASE_LOCAL_LOGIN=<name>` in the server's env names one for
  every session of the connection (`openbase connect <client> --local
  --login <name>` writes it), and `session_create login: "<name>"` names
  one for a session. The session writes back after each action that can
  change the page (`navigate`, `click`, `fill`, `evaluate` and the other
  driving tools, about 2 ms each) and when it ends. `handoff login:
  "<name>"` saves what the person hands back under that name, so the agent
  can ask for a sign-in once and every later session starts signed in.
  `openbase_status` names the session's login.
- **Shell:** `--profile <name>` on `openbase b` commands names one; the
  session writes back after each command.
- Sessions that name the same login share its cookies and storage, and
  nothing else: each keeps its own tabs. Use a login per account or per
  kind of work (`github`, `staging-admin`), and none for work that should
  start signed out.

- Saved logins live in `~/.openbase/local/logins/<name>.json`, readable
  only by you (mode 0600 in a 0700 folder) and encrypted: on Windows for
  your user with DPAPI; on macOS and Linux with AES-256-GCM under a random
  key made once per machine and kept in your login Keychain or desktop
  keyring (through `security` or `secret-tool`). Delete the file to
  forget one.
- Where there is no keyring (a Linux server without a desktop session, CI),
  saved logins are written as plain JSON, still readable only by you. The
  first command that saves one in a session says so. A file saved plain is
  encrypted the next time it is saved on a machine with a keyring; an
  encrypted file cannot be read on another machine or after the key is
  removed from the keyring.
- Two sessions on one saved login each write back only what they changed:
  cookies and each localStorage key merge, across `openbase mcp` processes
  too (a lock file next to the login serialises the writes).
- A session keeps the saved login it started with; `stop` it to use another.

### Sign the agent in at setup

`openbase connect CLIENT --local` run at a terminal asks whether to copy your
logins from a browser on this machine (Chrome, Edge or Brave, whichever has
a profile here). Pick one and:

1. the entry gets `OPENBASE_LOCAL_LOGIN=default`, so the agent's sessions start
   with the saved login `default`;
2. if the browser is running and keeps its cookie file locked, you are asked
   to quit it and press Enter;
3. the [consent page](#cookie-import-from-your-browser) opens: tick the sites
   the agent may use and click **Allow**. Only those are copied, into
   `~/.openbase/local/logins/default.json`;
4. for sites whose cookies the browser locks to itself (app-bound
   encryption on Windows), you can name them and sign in once in a window
   each; the agent keeps those logins too.

`--logins-from chrome|edge|brave|chromium` picks the browser without the
question (the consent page still asks about each site), `--logins-from none`
skips it, and `--login <name>` names another saved login (`none`: sessions
start signed out). Running `connect` again keeps a `default` login that
already exists. Add a site later with
`openbase b --profile default handoff <url>`. An agent that later wants
cookies from a site you did not pick still has to ask on the consent page.

## Cookie import from your browser

`openbase b cookies import --from chrome|edge|brave [--domain example.com]` copies
cookies from your own browser profile (`--browser-profile "Profile 1"` and
`--user-data-dir` pick another) into the session, and into its saved login
with `--profile`.

**You allow every import.** Before anything is read, a page opens on your
screen naming the browser, the profile it reads, where the cookies go and,
for each domain, how many cookies there are and how many cannot be read.
Nothing is copied unless you tick domains and click **Allow**. **Deny**,
closing the page, or no answer within the timeout (default 2 minutes) copies
nothing, and the command says so. No flag or setting skips the page, and
only a real click on it counts.

- No site starts ticked, also those the agent named with `--domain`: you
  tick each one.
- **Allow** stays inactive until the page has been on screen and focused
  for a second, counted again each time it comes back, so a click meant for
  another window that appears under the pointer does nothing.
- While a consent page is open it is the only OpenBase window: no handoff
  window opens, and no OpenBase browser brings a window to the front. A
  consent page does not open while a handoff window is open.

- Only the domains you allow are read and decrypted; cookies never leave
  this machine and are written only into the session (and its saved login).
- Without `--domain` the page lists the sites in the profile.
- What consent stops: web pages (they cannot reach the page or click it),
  the agent's `openbase` commands and MCP tools (none of them can answer
  it), and other users' processes on the same machine (the browsers have no
  debugging port, and the daemon's socket is yours alone). What it does not
  stop: a program running as your own user with full shell access. Such a
  program can read your browser's cookie store directly, without
  OpenBase, so do not give an agent a shell you would not give your
  browser's cookies to.

What can be read depends on the system:

| System | Cookies encrypted with | Import |
| --- | --- | --- |
| macOS | a key in your login Keychain ("Chrome Safe Storage", "Brave Safe Storage", ...) | yes; macOS asks you once to allow Keychain access |
| Linux | a fixed key (`v10`) or the desktop keyring (`v11`, read with `secret-tool`) | yes; `v11` needs `secret-tool` and an unlocked keyring |
| Windows | DPAPI (`v10`) | yes, for your own user |
| Windows, Chrome 127+, and Edge or Brave with app-bound encryption (`v20`) | a key only the browser's elevated service can use | no: these cookies are counted on the consent page and left behind; sign in with `handoff` instead |

On Windows a running Chrome or Edge can hold its cookie file locked; the
command then asks you to quit the browser, or to sign in with `handoff`.

## Privacy and safe actions

- **Stored data.** Local mode stores nothing about your browsing: no run
  steps, recordings, screencast frames, logs or site memory. A screenshot
  is written to disk only with `save: true`, and cookies and storage only
  for a [saved login](#saved-logins) you name.
- **Masking.** Saved screenshots and JPEG screenshots have every text field,
  password field and text area painted over, as in a server's standard
  privacy level. The PNG a `screenshot` returns to the agent, like the page
  `snapshot` reads, is unmasked, as on a server.
- **Privacy levels.** `strict` is a setting of a server project, so it does
  not apply locally; nothing is stored that it would remove.
- **Safe-action holds.** Turned on in your policy file, the local browser
  holds state-changing requests (form posts, purchases, sends, deletes)
  until you decide them: see [safe actions](#safe-actions).

## Local files

The MCP tools do not open local files: `navigate`, `tabs` and `handoff`
refuse `file:` URLs (behind `view-source:` too) and Windows paths, and so does
the live view's address input. A page that steers the agent could otherwise
have it read any file you can, saved logins included. To work on a page saved
on disk, serve its folder and open that:

```sh
python3 -m http.server 8000 --bind 127.0.0.1
```

`OPENBASE_LOCAL_FILES=true` in the MCP server's `env` turns `file:` URLs back
on for that connection. `openbase b` opens them either way: whoever runs shell
commands as you can read the files without a browser.

## Safe actions

Holds are off until you turn them on, as on a server. With your policy
file set to hold, the local browser daemon holds the state-changing
requests of every tab it runs (form posts, purchases, sends, deletes: every
method but `GET`, `HEAD` and `OPTIONS`, as a server's
[safe-action mode](safe-actions.md) does) before they leave the browser,
until you decide them. This covers
every browser context of the browser: an MCP client's session, every
`openbase b` session, and any other client of the daemon. Only the
on-screen window you use for [handoff](#handoff) and consent pages is not
held, since you drive it yourself.

### Your policy file

What is held is set by **you**, in `~/.openbase/local/safe-actions.json`
(`$OPENBASE_LOCAL_DIR/safe-actions.json`). Its format is a server's
`safeActions` object; `mode` is required:

```json
{
  "mode": "hold",
  "rules": [
    {"action": "allow", "url": "*://localhost:*/*"},
    {"action": "hold", "methods": ["GET"], "url": "*://mail.example.com/unsubscribe*"}
  ],
  "timeoutMs": 300000,
  "onTimeout": "reject",
  "mcpApprove": false
}
```

| Field | Default | Meaning |
| --- | --- | --- |
| `mode` | (required) | `hold` holds, `block` refuses at once, `off` holds nothing. |
| `rules` | none | Allow, hold or block requests by method and URL, as on a server. |
| `timeoutMs` | `120000` | How long a request waits for a decision. |
| `onTimeout` | `reject` | `reject`, or `approve` to send it when no one decides in time. |
| `mcpApprove` | `false` | Lets an MCP session ask for a decision with `approve_action`: it still only opens the confirmation page. |
| `screenshots` | | Not used locally: local holds keep no screenshots. |

Without the file nothing is held, though a session can still ask for
holds of its own (they only tighten, see below). To hold what a server
session in safe-action mode holds, rejected after two minutes, write
`{"mode": "hold"}`. The daemon reads the file when it starts a browser and
whenever a session starts; a file it cannot read stops the browser from
starting, so a typo never turns holds off.

### What a session can change

`session_create` takes the same `safeActions` object as on a server, but
it can only make your policy stricter: a request is held when your policy
or the session's holds it, and blocked when either blocks it. A session's
`mode: "off"` and `allow` rules release nothing your policy holds, and its
`mcpApprove` and `onTimeout: "approve"` apply only when your file sets
them too. `session_create` says which of its settings were not applied.
When the session or its MCP connection ends, what it holds is rejected,
and its browser context is held by your policy alone again.

### Who decides

`openbase b pending [--all]` lists every held request, from every
session. The agent sees its session's with `list_pending_actions` and can
refuse them with `reject_action`: refusing only ever stops a request.

Approving is yours. `openbase b approve <id>` and `openbase b reject <id>`
do not decide anything themselves, since an agent can run a shell command
as easily as you can: they open a **confirmation page** on this machine's
screen, in OpenBase's own window, which no agent's connection can reach
while it shows. The page shows the request from the daemon's own record
(method, URL, site, the page it came from, its body), not anything the
agent wrote. **Send it** works only after the page has been visible and
focused for a second, and only for a real click; **Don't send** refuses it.
Closing the page decides nothing, and with no answer the request times out
as your policy says. No flag or setting skips the page.

```console
$ openbase b pending
act_c17cc10401e2 pending POST http://127.0.0.1:33171/buy
  Submits a form to 127.0.0.1:33171/buy with item.
  ...
$ openbase b approve act_c17cc10401e2
Approved act_c17cc10401e2 by the person on the confirmation page: the POST to http://127.0.0.1:33171/buy was sent unchanged.
```

A rejected request sends nothing, and a held page load shows a
blocked-request page. The agent's next call reports what became of each
hold, as on a server.

### If the interceptor stops

The daemon holds requests through a connection of its own to the browser.
That connection is never cut off for falling behind, as other clients are:
the browser waits for it instead. If it ends while the daemon runs, the
daemon closes the browser before anything held could be sent, and marks
every pending request `gone` (outcome `failed`). The next session starts a
new browser, held again.

### What this protects against

The holds protect against the agent: nothing it can do with its OpenBase
tools or with `openbase b` sends a held request without your click on
the screen. They do not protect against a program running as **your user
account** with shell access: such a program can stop the daemon, talk to
its socket, edit `safe-actions.json`, or drive the browser profile
directly. If the agent has an unrestricted shell as your user, treat the
holds as a guard against mistakes, not a security boundary; use a server
session (`OPENBASE_MODE=remote`, or `session_create where: "remote"`), or
run the agent as another user, when you need one.

Records live in the daemon's memory and are not stored; local holds have
no screenshots, element labels or receipts. Use a server session for an
audit trail or isolation from your network.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `OPENBASE_MODE` | `auto` | `auto`, `local` or `remote`, as above. |
| `OPENBASE_OPEN_LINKS` | on | `off`: a server session's `handoff` link is not opened in this machine's default browser (it is only on a machine with a screen). |
| `OPENBASE_CHROME` | found | An absolute path to the browser to run. |
| `OPENBASE_LOCAL_HEADED` | `false` | `true` shows the browser window. A browser already running for the profile keeps its mode until it closes, and results say so. |
| `OPENBASE_LOCAL_LOGIN` | none | MCP: the [saved login](#saved-logins) every session starts from and writes back to; `session_create login` overrides it per session. |
| `OPENBASE_LOCAL_FILES` | `false` | MCP: `true` lets the tools open local files (`file:` URLs). See [local files](#local-files). |
| `OPENBASE_LOCAL_PROFILE` | `default` | Which browser and profile directory to use: lowercase letters, digits, `-` and `_`. |
| `OPENBASE_LOCAL_DIR` | `~/.openbase/local` | The daemon's socket (unless its path would be too long; see above) and log, profiles and saved screenshots. |
| `OPENBASE_FALLBACK` | `local` | Remote mode: `local` serves the page tools on this machine's browser while the server does not answer (public `http` and `https` pages only); `off` reports the outage instead. |

## Commands

- `openbase b <command>`: drive the same local browser from the shell, one
  command per step, for agents and scripts that run shell commands. See
  [browse commands](cli-browse.md).
- `openbase browser status`: the browser found; the daemon's version and
  protocol, whether it is handing over to a newer `openbase`, its clients
  (each with its name, pid, version and the profiles it holds a session on)
  and its browsers.
- `openbase browser stop`: ends the daemon now. Its sessions end, its
  browsers close, and it exits; each MCP client's next page call starts a
  new one, in a fresh browser context.
- `openbase browser install`: downloads the current stable Chrome for Testing
  into `~/.openbase/browsers`, for machines without Chrome or Edge. Chrome for
  Testing does not bring the system libraries it needs, which a Linux server
  often lacks: the install then names the missing libraries and prints the
  command that installs them, on Debian and Ubuntu
  `sudo apt-get satisfy -y "$(paste -sd, ~/.openbase/browsers/<version>/chrome-linux64/deb.deps)"`.
  A browser that cannot start for that reason says the same on its first
  page command. On Ubuntu 23.10 and later, the install also says when
  AppArmor keeps the browser from starting its sandbox, with the fix
  ([troubleshooting](#the-browser-exits-as-it-starts-on-ubuntu-2310-or-later)).

## Troubleshooting

### The browser exits as it starts on Ubuntu 23.10 or later

Ubuntu 23.10 and later, and some other Linux distributions, have AppArmor
keep a program without a profile from creating user namespaces. Chrome's
sandbox needs one, and a Chrome for Testing that `openbase browser install`
downloaded comes with no profile, so it exits as it starts with
`No usable sandbox`. `openbase browser install` then says what is wrong, and
so does the first page command that starts the browser. Each prints the
command that fixes it. OpenBase does not run the browser without its
sandbox.

- **For this browser alone:** an AppArmor profile that lets it create user
  namespaces. The message prints the command for the browser it found, to
  copy and run as it is. It writes `/etc/apparmor.d/openbase-chrome`,

  ```text
  abi <abi/4.0>,
  include <tunables/global>
  profile openbase-chrome /home/you/.openbase/browsers/<version>/chrome-linux64/chrome flags=(unconfined) {
    userns,
    include if exists <local/openbase-chrome>
  }
  ```

  and loads it with `apparmor_parser -r`. The profile is for one program at
  one path: a new Chrome for Testing version has a new path, and the message
  then prints the command for that one.
- **For the whole machine, until it restarts:**
  `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`.
