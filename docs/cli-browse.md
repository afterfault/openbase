# Browse commands: `openbase b`

`openbase b` drives a browser on your own machine from the shell. An agent
runs one short command per step (`openbase b goto localhost:3000`,
`openbase b snapshot -i`, `openbase b click @e3`) and reads plain text back.
It uses the same browser and daemon as [local mode](local-mode.md): no server,
Docker or network setup, and `localhost` is reachable directly.

```sh
openbase b goto localhost:3000
openbase b snapshot -i          # interactive elements, with refs @e1, @e2...
openbase b fill @e2 "ada@example.com"
openbase b click @e4
openbase b console --errors
openbase b screenshot shot.png
openbase b stop                 # end this caller's session
```

The first command starts the daemon and the browser (Chrome or Edge, found
as in [local mode](local-mode.md#which-browser)), headless unless
`OPENBASE_LOCAL_HEADED=true`. Later commands reuse them: a warm command
takes about 30-50 ms.

## Sessions: who sees which tabs

Every command runs in a **session**, its own browser context with its own
tabs, cookies, storage, refs, console and network log. Sessions share one
browser process but never see each other's pages. The session is chosen by
the first of these that applies:

1. `--session NAME` on the command line.
2. `OPENBASE_SESSION=NAME` in the environment.
3. `CLAUDE_CODE_SESSION_ID`, which Claude Code sets in the shells it starts:
   the session is `claude-<id>`, so every command of one Claude Code session
   shares tabs, and two Claude Code sessions are kept apart.
4. Otherwise, the nearest parent process that is not a shell or wrapper (`sh`,
   `bash`, `zsh`, `fish`, `pwsh`, `powershell`, `cmd`, `env`, `sudo`,
   `timeout`, `xargs` and the like): the session is `pid-<pid>`. An agent
   starts a new shell for each command, but its own process stays the same,
   so its commands share a session.

Names are 1-64 letters, digits, `.`, `_` and `-`. A session ends with
`openbase b stop`, after 30 minutes with no command, or when the process it
follows exits (the Claude Code process named by `CLAUDE_PID`, or the
`pid-<pid>` process). Run several agents or test runs side by side by giving
each its own `--session` or `OPENBASE_SESSION`. `openbase b status` shows the
session a command would use and why.

## Refs

`snapshot` prints the page's accessibility tree with a ref before each
element:

```text
Tab 1: "Sign in"
URL: http://localhost:3000/login
@e1 heading "Sign in" [level=1]
@e2 textbox "Email"
@e3 textbox "Password"
@e4 button "Sign in"
```

Any command that takes an element accepts a ref (`@e4`) or a CSS selector
(`#submit`, `form button`). An element keeps its ref across snapshots of the
same page. Refs belong to one tab and work until that tab navigates; after
that a ref is stale and the command says to run `openbase b snapshot` again.
`click` and `press` report when they made the page navigate.

## Commands

| Command | What it does |
| --- | --- |
| `goto <url>` | Opens a URL in the active tab (opening one if none). `localhost:3000`, `127.0.0.1`, private addresses and single-word hosts get `http://`; other bare hosts get `https://`. Prints the final URL, status and title. |
| `back`, `forward`, `reload` | History navigation in the active tab. |
| `url`, `title` | The active tab's URL or title. |
| `snapshot [-i] [-c] [-C] [-d N] [-s <sel>] [-D] [-a] [-o <png>]` | The accessibility tree with refs. `-i` interactive elements only, `-c` compact, `-C` adds `@c` refs for clickable elements with no accessible role (a `div` with `cursor: pointer`, `onclick` or `tabindex`; `-i` includes them), `-d N` keeps N levels below the outermost (`-d 0` the outermost only), `-s` only under a selector, `-D` a unified diff against the tab's previous snapshot, `-a` / `-o <png>` also writes a screenshot with each ref boxed and labelled. |
| `diff <url1> <url2>` | Loads both pages in tabs of their own and prints a unified diff of their text; the session's tabs stay as they were. |
| `text [@eN\|sel]` | The visible text of the page or an element. |
| `html [@eN\|sel]` | The outer HTML of an element, or the whole document. |
| `click <@eN\|sel>` | Clicks the element, as a person would (it scrolls it into view and checks nothing covers it). |
| `fill <@eN\|sel> <text>` | Replaces the value of an input, text area or editable element. Sets a slider to a number. |
| `type <text>` | Types into the focused element, key by key. |
| `press <key>` | Presses a key or chord: `Enter`, `Tab`, `Escape`, `ArrowDown`, `Control+A`. |
| `select <@eN\|sel> <value>...` | Picks options of a `<select>` by value or label. |
| `hover <@eN\|sel>` | Moves the mouse over the element. |
| `upload <@eN\|sel> <file>...` | Sets the files of a file input and prints the names and sizes the page now holds. Paths are relative to your shell's directory. |
| `dialog [accept [text] \| dismiss \| --clear]` | How JavaScript dialogs (`alert`, `confirm`, `prompt`, `beforeunload`) are answered as they open: accepted by default, `accept <text>` answers prompts with the text, `dismiss` cancels them. Each command notes the dialogs it met, with their text; `dialog` alone lists them. `dialog-accept` and `dialog-dismiss` are aliases. |
| `scroll [up\|down\|top\|bottom\|@eN\|sel]` | Scrolls a screen up or down, to the top or bottom (the default), or to an element. |
| `wait <sel\|ms\|--load\|--networkidle> [--timeout <ms>]` | Waits for a selector to be visible, a number of milliseconds, the load event, or no network activity. Default timeout 15 s. |
| `js "<expression>"` | Evaluates JavaScript in the page; strings print as they are, other values as JSON. Promises are awaited. |
| `eval <file.js>` | Evaluates a script file; its last expression is the result. |
| `screenshot [path] [--full] [--viewport WxH] [--el @eN\|sel]` | Writes a PNG, JPEG or WebP (by extension) and prints the path and size. `--full` captures the whole page, `--viewport 390x844` captures at that size, `--el` (or a bare ref or selector) one element. Without a path it writes `openbase-screenshot.png` in the temp directory. |
| `responsive [dir\|prefix]` | Full-page screenshots at 375x812, 768x1024 and 1280x720: `dir/mobile.png`... or `prefix-mobile.png`... |
| `pdf [path]` | Prints the page to PDF (headless only). |
| `console [--errors] [--warnings] [--clear]` | Console messages and uncaught exceptions of the session's tabs; `--errors` errors and exceptions only. `--clear` hides what was shown from later calls. |
| `network [--failed] [--clear]` | Finished requests: method, status, type, URL, time and size. `--failed` network errors and HTTP 4xx/5xx only. |
| `perf` | Timing of the page's last load: TTFB, DOMContentLoaded, load, FCP, LCP, CLS, long tasks, requests and bytes. |
| `cookies [--values]` | The session's cookies; values are hidden unless `--values`. |
| `cookies import <file> [--domain d]` | Adds cookies from a file: a JSON list (as cookie export extensions, Puppeteer and CDP write them), a Playwright storage state (its localStorage too), or a Netscape `cookies.txt`. `--domain` (comma-separated) keeps only those sites. |
| `cookies import --from chrome\|edge\|brave [--domain d]` | Copies cookies from your own browser, after you allow it on a page that opens on your screen. See [cookie import](local-mode.md#cookie-import-from-your-browser). |
| `handoff [url] [--timeout 10m]` | Opens the session's page (or the URL) in a browser window on your screen, with the session's cookies, for you to sign in or solve a CAPTCHA. It returns when you click **Done, hand back** (or close the window, or the timeout passes, default 10 minutes, at most an hour), and the session keeps the window's cookies and storage. See [handoff](local-mode.md#handoff). |
| `handback` | Ends a waiting `handoff` of this session from another shell. |
| `pending [--all]` | Lists the requests the local browser holds for your decision (form posts, purchases, sends, deletes), from every session on this machine, `openbase b`'s own included, with what each would send (secrets masked). `--all` includes decided ones. See [safe actions in local mode](local-mode.md#safe-actions). |
| `approve <id>`, `reject <id> [--reason text]` | Opens a confirmation page on this machine's screen showing the held request; your click there decides: Send it sends it unchanged, Don't send sends nothing (a held page load shows a blocked-request page). Without an answer nothing is decided. |
| `tabs`, `tab <n>`, `newtab [url]`, `closetab [n]` | List the session's tabs (`*` marks the active one), switch, open and close. |
| `viewport <WxH\|mobile\|tablet\|desktop\|reset>` | Sets the size of every tab in the session, now and for new tabs. |
| `header <name>:<value>` | Adds a request header to everything the session's tabs load, now and in tabs opened later (popups too). `header <name>:` removes one, `header --clear` all; `header` lists their names, `header --values` their values too. Other sessions are not affected. |
| `useragent [<ua>\|reset]` | Sends another user agent from the session's tabs, now and in tabs opened later: the `User-Agent` header, `navigator.userAgent` and `navigator.platform` follow it, and for a Chrome, Edge or Opera user agent so do the client hints (`Sec-CH-UA` headers, `navigator.userAgentData`); any other user agent sends none, as those browsers do not. `useragent` alone prints the one in use, `reset` goes back to the browser's own. |
| `links` | Every link of the page: its text and URL. |
| `forms` | The page's forms and their fields: type, name, id, label, value, checked, required and disabled. Password values are never shown. |
| `attrs <@eN\|sel>` | An element's attributes. |
| `css <@eN\|sel> <property>...` | Computed CSS values of an element (`css @e3 color font-size`). |
| `is <state> <@eN\|sel>` | Prints `true` or `false`: `visible`, `hidden`, `enabled`, `disabled`, `checked`, `editable` or `focused`, as the page is now. |
| `storage [--values]` | The current site's `localStorage` and `sessionStorage` keys; values are hidden unless `--values`. `storage set <key> <value>`, `storage remove <key>` and `storage clear` change them. |
| `status` | The session and why it was chosen, the browser, the session's tabs and the daemon. |
| `stop` | Ends the session and closes its tabs. The browser closes 20 s after the last session or MCP client leaves, and the daemon a minute after that. |
| `chain '<command>' '<command>'...` | Runs several commands in one call, in order, and stops at the first that fails. Each argument is one command line (quote it as in a shell); with no arguments it reads one command per line from stdin, or a JSON array of argument arrays. Text output puts `> command` before each result; `--json` prints one JSON line per command. |

Flags for every command: `--session <name>`, `--profile <name>` (a [saved login](local-mode.md#saved-logins): the session starts with its cookies and storage and writes back what changes) and `--json`, which prints
`{"ok": true, "result": ...}` with structured fields (refs count, requests,
cookies, tabs, paths) instead of text.

## Output and errors

Output is terse text for an agent to read. A command that fails prints
`error: ...` on stderr, saying what to do next (for example `@e7 is stale:
the page navigated after the snapshot that gave it; run \`openbase b
snapshot\` for fresh refs`), and exits 1; a wrong command or flag exits 2.
Files (screenshots, PDFs) are written where the command was run, relative
paths included, and the path is printed.

If the browser crashes or is closed, the next command starts it again and
says so: that session's tabs, cookies and refs are gone. If only a tab's page
crashes, the next command reloads it and says so in a note; `goto`, `back`
and `forward` open their page without reloading the crashed one first, and
a page that crashes again within 30 seconds of being reloaded is left on
`about:blank`.

## Privacy

`openbase b` follows [local mode's rules](local-mode.md#privacy-and-safe-actions):

- Nothing about the browsing is stored besides the files you ask for, and a
  saved login's cookies and storage when you pass `--profile`.
- Screenshots (`screenshot`, `responsive`, `snapshot -a`) are written with
  every text field, password field and text area painted over.
- `network` hides credentials in URLs (passwords, tokens and keys in query
  strings), and `cookies`, `header` and `storage` hide values unless asked
  with `--values`. `forms` never shows a password field's value.
- There are no safe-action holds: commands act at once, in a browser with your
  network access.

## Moving from a browse CLI

Commands keep the shapes of a typical browse CLI, so most scripts and skills
change only the binary name:

| A browse CLI | `openbase b` |
| --- | --- |
| `$B goto <url>`, `back`, `forward`, `reload`, `url` | Same. |
| `$B text`, `html [sel]` | Same; `text` and `html` also take a ref. |
| `$B snapshot -i -c -C -d N -s <sel> -D -a -o <path>` | Same; `-C` gives `@c` refs that `click` and the other commands take. |
| `$B click @e3`, `fill @e4 "v"`, `select`, `hover`, `type`, `press` | Same. |
| `$B scroll [sel]` | Same, plus `up`, `down`, `top`, `bottom`. |
| `$B wait <sel\|--networkidle\|--load>` | Same, plus `wait <ms>` and `--timeout <ms>`. |
| `$B viewport <WxH>` | Same. |
| `$B js <expr>`, `eval <file>` | Same. |
| `$B console [--clear\|--errors]`, `network [--clear]` | Same, plus `network --failed`. |
| `$B cookies`, `perf` | Same; cookie values need `--values`. |
| `$B screenshot [--viewport] [@ref\|sel] [path]` | Same; `--viewport` alone captures the viewport (the default), `--viewport WxH` resizes for the shot, `--full` the whole page. |
| `$B pdf [path]`, `responsive [prefix]` | Same. |
| `$B tabs`, `tab <id>`, `newtab [url]`, `closetab [id]` | Same. |
| `$B status`, `stop` | Same; `stop` ends this caller's session only. |
| `$B links`, `forms`, `attrs`, `css`, `is` | Same; `forms` never shows password values. |
| `$B accessibility` | `openbase b snapshot`. |
| `$B storage`, `storage set <key> <value>` | Same, plus `remove` and `clear`; values need `--values`. |
| `$B upload <sel> <file>` | Same; it also takes a ref and several files. |
| `$B dialog-accept [text]`, `dialog-dismiss` | Same (also `dialog accept [text]`, `dialog dismiss`); the choice holds until changed, and dialogs are accepted by default. |
| `$B diff <url1> <url2>` | Same. |
| `$B chain` | Same idea: `openbase b chain 'goto example.com' 'snapshot -i'`, or commands on stdin (lines or JSON). |
| `$B cookie-import <file>` | `openbase b cookies import <file>`. |
| `$B cookie-import-browser chrome --domain d` | `openbase b cookies import --from chrome --domain d`; you allow each import on a page on your screen. |
| `$B handoff [url]` | `openbase b handoff [url]`; it waits until you click Done, and `openbase b handback` ends it from another shell. |
| A persistent profile | `--profile <name>` on each command. |
| `$B header <name>:<value>`, `useragent <ua>` | Same, for this caller's session only; `header --clear` and `useragent reset` undo them. |

In a skill, replace the binary (for example `B=openbase` with `$B b goto ...`,
or an alias `b() { openbase b "$@"; }`).

## Settings

`openbase b` reads the [local mode settings](local-mode.md#settings)
(`OPENBASE_CHROME`, `OPENBASE_LOCAL_HEADED`, `OPENBASE_LOCAL_PROFILE`,
`OPENBASE_LOCAL_DIR`) and `OPENBASE_SESSION`. A browser already running for
the profile keeps its headless or headed mode until it closes.
