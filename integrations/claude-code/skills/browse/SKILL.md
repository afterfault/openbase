---
name: browse
description: Drive a browser on this machine from the shell with `openbase b` (goto, snapshot refs, click, console, network, screenshots). Use for QA passes, design reviews and checks of localhost dev servers or any site, when the user says "QA this", "check the console", "screenshot it on mobile" or "use openbase b". No MCP tools needed.
---

# Browse with `openbase b`

`openbase b` drives a Chrome or Edge on this machine, one short shell command
per step, and prints plain text. `localhost` is this machine, so dev servers
open directly: no server, tunnel or MCP tools. Use this skill for local work.
The MCP tools (`session_create`, `navigate`, ...) are for an OpenBase server:
recordings, proof bundles, live view, test inboxes.

Full reference: [docs/cli-browse.md](https://github.com/afterfault/openbase/blob/main/docs/cli-browse.md).

## Setup

```sh
openbase b status        # the session it will use, the browser, the daemon
```

- **`openbase: command not found`**: install the CLI, then run the command again.
  macOS and Linux: `curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh`.
  Windows (PowerShell): `irm https://github.com/afterfault/openbase/releases/latest/download/install.ps1 | iex`.
- **No browser, or it exits as it starts**: `openbase browser status` shows
  what it found. Point it at a working Chrome with `OPENBASE_CHROME=/path/to/chrome`,
  or run `openbase browser install` (Chrome for Testing).
- The browser is headless. `OPENBASE_LOCAL_HEADED=true` shows its window.

## Sessions

Every command runs in a session: its own tabs, cookies, refs, console and
network log. In Claude Code the session follows `CLAUDE_CODE_SESSION_ID`
by itself, so all your commands share tabs and other Claude Code sessions
never see them. A subagent or a parallel test run that needs its own browser:
`--session <name>` on every command, or `export OPENBASE_SESSION=<name>`.

## The loop

```sh
openbase b goto localhost:3000          # prints final URL, status, title
openbase b snapshot -i                  # interactive elements with refs @e1, @e2...
openbase b fill @e3 "ada@example.com"
openbase b click @e5                    # says when the click navigated
openbase b wait --networkidle           # or: wait ".toast", wait 500
openbase b snapshot -D                  # what changed since the last snapshot
```

1. `goto`, then `snapshot -i` (`-c` compact, `-s <selector>` one region).
   Use `text` when you need the words, not the controls.
2. Act by ref: `click`, `fill`, `select @eN <value>`, `hover`, `press Enter`,
   `type <text>` (into the focused element), `scroll [down|@eN]`. A CSS
   selector works wherever a ref does.
3. Verify the result: `snapshot -D`, `text`, `url`, or
   `js "<expression>"`. Never assume an action worked.
4. Refs die when the page navigates. On a "stale" error, run `snapshot` again.

Wait on purpose (`wait <selector>`, `wait --load`, `wait --networkidle`)
instead of polling with snapshots.

## Look at the page

Screenshots go to files; open each one with the Read tool to see it.

```sh
openbase b screenshot /tmp/home.png --full            # whole page
openbase b screenshot /tmp/home-mobile.png --viewport 390x844
openbase b screenshot /tmp/nav.png --el @e4           # one element
openbase b responsive /tmp/home                       # home-mobile.png (375x812), home-tablet.png (768x1024), home-desktop.png (1280x720)
openbase b snapshot -i -a                             # screenshot with each ref boxed and labelled
```

`viewport <WxH|mobile|tablet|desktop|reset>` sets the size for the session's
tabs until reset. Text fields are painted over in every screenshot.

## Console, network, speed

```sh
openbase b console --errors      # errors and uncaught exceptions, with source:line
openbase b network --failed      # network errors and HTTP 4xx/5xx: method, status, type, URL
openbase b perf                  # TTFB, FCP, LCP, CLS, long tasks, request count
openbase b console --clear       # hide what you have read from later calls
```

Read both after every page load and after every action that should talk to
the server. A broken image or API call shows up in `network --failed`; a dead
button usually shows up in `console --errors`.

## QA a site or dev server

1. Find the URL. For a dev server, read the port from `package.json`
   scripts or the framework config. If none is running, start it in the
   background (`bun run dev`, `npm run dev`, ...) and wait until it prints its URL.
2. List the pages to cover: the one the user named, or the home page and
   its main links (`js "[...document.links].map(a => a.href)"`).
3. Per page: `goto`, `console --errors`, `network --failed`,
   `snapshot -i`, then use the main controls (buttons, forms, menus) by ref
   and check each result and the console again.
4. Layout: `responsive /tmp/qa-<page>` and Read the mobile and desktop
   shots. `js "document.documentElement.scrollWidth > innerWidth"` prints
   `true` when the page scrolls sideways.
5. Report:

```text
QA: <url>  RESULT: <n> issues
1. [high] Buy now does nothing: console "Checkout failed: cart is undefined" (/:8)
2. [medium] Logo missing: GET /images/logo.png 404
3. [low] Page scrolls sideways at 375px (.hero is 900px wide)
Checked: <pages and actions>. Screenshots: /tmp/qa-home-mobile.png, /tmp/qa-home-desktop.png
```

Severity: high = a user cannot finish a task; medium = broken but
workable; low = cosmetic. Quote the exact console text, request and status.

## Design review

1. `responsive /tmp/design-<page>` per page, and Read all three shots.
2. Look for: misaligned or uneven spacing, text cut off or overlapping,
   sideways scrolling, tap targets under ~44px on mobile, low-contrast text,
   inconsistent fonts, sizes or colours, broken images, a menu that does not
   collapse.
3. Inspect what you suspect: `screenshot --el @eN`, or
   `js "getComputedStyle(document.querySelector('h1')).fontSize"`.
4. Report each finding with the page, viewport, element and the screenshot
   path; say what to change, not just what is wrong.

## Signed-in pages

Never ask for, type or store a password or one-time code yourself.

- `openbase b --profile <site> handoff <login url>` opens a window on the
  person's screen and waits until they sign in and click **Done, hand back**
  (up to 10 minutes; `--timeout 20m` for longer), so give that shell call a long
  timeout. Keep passing `--profile <site>` on later commands; the login is saved
  under that name for next time.
- `openbase b --profile <site> cookies import --from chrome --domain <site>` copies
  the person's existing login from their own Chrome or Edge after they allow it on
  a page on their screen. If it says the cookies cannot be read on this machine,
  use `handoff` instead. `openbase b cookies import <file>` loads a cookies export
  the user gives you.
- If `openbase b help` does not list `handoff`, the build is too old: ask the user
  to update openbase, or use the login-with-handoff skill with an OpenBase server.

## Clean up

```sh
openbase b stop
```

Run it when you are done. It closes this session's tabs; the browser and
daemon shut down by themselves once no session uses them. Stop any dev
server you started, and delete screenshots the user does not need.

## Errors

Errors print `error: ...` with the next step and exit 1 (2 for a wrong
command or flag). `openbase b help` lists every command. If the browser
crashed, the next command restarts it: tabs, cookies and refs are gone, so
`goto` again.
