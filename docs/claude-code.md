# OpenBase in Claude Code

The OpenBase plugin gives Claude Code a real browser and the habits to use
it: it checks UI changes in a browser before calling them done, tests flows,
records proof for pull requests, and shows the browser live beside the chat.

![The OpenBase pane beside a Claude Code session](media/claude-code/pane.png)

## Install

You need the `openbase` CLI on your PATH. With nothing else, the plugin
drives a Chrome or Edge on this machine ([local mode](local-mode.md)); the
server-only tools (recordings, proof bundles, live view, saved logins,
safe-action holds) need a server. For a server on this machine:

```sh
curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh
openbase up        # starts OpenBase and saves an API key for this machine
```

Then, in Claude Code:

```text
/plugin marketplace add afterfault/openbase
/plugin install openbase@openbase
/reload-plugins
```

`/mcp` lists the `openbase` server with its tools, and the status line
reads `openbase: ready, no session`. The same commands work from a shell as
`claude plugin marketplace add afterfault/openbase` and
`claude plugin install openbase@openbase`. A git URL or the path of a clone
works in place of `afterfault/openbase`.

### Another server

The plugin asks for these optional settings when you install it (change them
later from `/plugin`, under the plugin's options):

| Option | What it does |
|---|---|
| `server_url` | The OpenBase API URL, such as `https://openbase.example.com`. Leave it empty to use the server `openbase up` saved. |
| `api_key` | The API key for that server. Stored as a secret by Claude Code, never in a project file. |
| `tool_profile` | Which tools Claude sees. Empty or `full` lists every tool; the plugin's skills need several of them (page checks, console and network, dev-server tunnels, visual comparisons, recordings). `browse` lists only the tools for using websites, which makes every turn about half as large; tools it leaves out are not listed to Claude. `OPENBASE_MCP_PROFILE` in the shell takes precedence. |
| `requireBrowserCheck` | When on, Claude cannot end a turn in which it edited frontend files without checking them in a browser. Off by default. |

`OPENBASE_URL` and `OPENBASE_API_KEY` set in the shell that starts Claude
Code take precedence over these options, for the tools and the pane alike.

### Already used `openbase connect claude-code`?

Use the plugin or `openbase connect`, not both, or every tool is listed
twice. The plugin tells you once per session when it finds both. To keep the
plugin, remove the other entry:

```sh
openbase connect claude-code --remove
```

## What it adds

### Skills

Claude picks these up on its own from what you ask; you can also call them
by name (`/openbase:verify-ui-change`).

| Skill | Use it for |
|---|---|
| `verify-ui-change` | After a frontend edit: open the page, look for console errors, failed requests and layout problems, take a screenshot. "I changed the navbar, check it looks right." |
| `test-user-flow` | Click through sign-up, checkout, search or any flow and report pass or fail per step, recorded as a run. |
| `login-with-handoff` | Pages behind SSO, two-factor or a CAPTCHA: reuse a saved login or hand the live browser to you with a link. Claude never types your password. |
| `prove-it-for-a-pr` | Record the change working (MP4, GIF, a screenshot per step) and add a Proof section to the pull request. |
| `check-page-responsive` | Phone, tablet and desktop in one call: overflow, contrast, accessibility, a screenshot each; pixel diffs against a baseline. |
| `debug-in-browser` | Blank screens, dead buttons, slow pages: reproduce, then read the console, network and timings before fixing. |
| `signup-with-inbox` | Flows that send mail: a throwaway inbox, the verification or reset link, followed in the browser. |
| `browser-sessions` | Everything else: reading a page, a one-off form, saved logins, forks, safe actions. |
| `browse` | QA passes, design reviews and dev-server checks on this machine with `openbase b` shell commands, no MCP tools. See [Browse from the shell](#browse-from-the-shell). |

![verify-ui-change answering "I changed the navbar, check it looks right"](media/claude-code/skill-run.png)

### Browse from the shell

The `browse` skill (`/openbase:browse`) drives the browser on your machine
with [`openbase b`](cli-browse.md): one short shell command per step
(`openbase b goto localhost:3000`, `openbase b snapshot -i`,
`openbase b click @e3`) that prints plain text. It is the default for local
work: QA of a site or dev server, design reviews at phone, tablet and desktop
widths, console and failed-request checks, screenshots Claude saves to files
and reads. It needs only the `openbase` CLI on your PATH and a Chrome or
Edge, and it puts no tool schemas in Claude's context.

| Use | When |
|---|---|
| The `browse` skill (`openbase b`) | Pages on this machine, `localhost` dev servers, quick QA and design passes, any shell-driven agent. |
| The MCP tools and the other skills | An OpenBase server: recordings and proof for PRs, live view and the pane, test inboxes, safe-action holds, sessions shared with other people. |

Every Claude Code session gets its own browser session: `openbase b` picks
up `CLAUDE_CODE_SESSION_ID` by itself, so two Claude Code windows never see
each other's tabs. Give a subagent or a parallel run its own with
`--session <name>` or `OPENBASE_SESSION`. For sign-ins, builds that list
`handoff` in `openbase b help` open a window on your screen where you sign
in, and `--profile <name>` keeps the login for next time; otherwise the
`login-with-handoff` skill does it on a server. Claude never types your
password.

Skills and scripts written for a browse CLI change only the binary name:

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
| `$B links`, `forms`, `attrs`, `css`, `is` | `openbase b js "..."` (for example `js "[...document.links].map(a => a.href)"`). |
| `$B accessibility` | `openbase b snapshot`. |
| `$B storage` | `openbase b js "JSON.stringify(localStorage)"`. |
| `$B upload <sel> <file>` | Same; it also takes a ref and several files. |
| `$B dialog-accept [text]`, `dialog-dismiss` | Same (also `dialog accept [text]`, `dialog dismiss`); the choice holds until changed, and dialogs are accepted by default. |
| `$B diff <url1> <url2>` | Same. |
| `$B chain` | Same idea: `openbase b chain 'goto example.com' 'snapshot -i'`, or commands on stdin (lines or JSON). |
| `$B cookie-import <file>` | `openbase b cookies import <file>`. |
| `$B cookie-import-browser chrome --domain d` | `openbase b cookies import --from chrome --domain d`; you allow each import on a page on your screen. |
| `$B handoff [url]` | `openbase b handoff [url]`; it waits until you click Done, and `openbase b handback` ends it from another shell. |
| A persistent profile | `--profile <name>` on each command. |
| `$B header`, `useragent` | Not available yet. |

### The browser-tester agent

`openbase:browser-tester` runs a check in its own context, so snapshots and
screenshots stay out of your conversation. It returns a short report:

```text
RESULT: PASS
URL: http://localhost:3000/
SESSION: 3f2a9c1e-...
CHECKS:
- PASS navbar shows Home, Pricing, Docs - snapshot
- PASS no console errors - console_logs empty
EVIDENCE:
- https://openbase.example.com/v1/.../screenshot.png
```

Ask for it directly ("use the browser-tester agent to check /pricing") or let
Claude hand it a check.

### Your local dev server

In local mode the browser runs on your machine: `http://localhost:3000`
opens your dev server directly. Server sessions run on the OpenBase server,
so `localhost` inside one is not your machine; there the skills open a tunnel for you: `tunnel_open port=3000`
opens one from your machine and attaches it to the session, and
`http://localhost:3000` opens your dev server. See [docs/mcp.md](mcp.md).

### The live pane

`/openbase view` opens a pane that shows the current session live: the page,
its URL and title, and what the agent is doing.

- **Take control** (or `t`) marks you as the one driving the session. Use the
  browser with **Open in browser**; while you hold it, the agent's
  browser tools stop with `human_in_control` and it waits (`wait_for_human`)
  until you press **Give back** (or `g`).
- When someone else holds control, such as a person on a handoff link, take
  and give leave it with them and say who has it. `--force` overrides them.
- **Open in browser** opens the full live view in your browser.

The terminal draws frames as pictures where it supports images, and as
coloured character cells otherwise. The desktop app draws them as images.

| Command | What it does |
|---|---|
| `/openbase view [id]` | Open the pane (it never opens by itself) |
| `/openbase close` | Close it |
| `/openbase take [id] [--force]`, `/openbase give [id] [--force]` | Take control of the current session, give it back |
| `/openbase status` | Print the server, its reachability and running sessions |

The pane, take and give follow the session this conversation started or
used. Other running sessions, such as another agent's, are left alone: with
none of its own, the conversation lists the running sessions, and you can
name one (`/openbase take <id>`). `/openbase view` shows the only running
session when there is exactly one.

The pane reads frames with `openbase embed watch` and mints short-lived embed
tokens with `openbase embed token`; tokens live in memory and are never
written to disk ([docs/embed.md](embed.md)).

![Take control from the pane](media/claude-code/take-control.png)

### Status line and screenshots

The status line shows the current session and its live link, how many
sessions are running, or how to start the server when it is not reachable.

Screenshots Claude takes appear as pictures under the tool call in the
transcript, so you can see what it saw.

![A screenshot under the tool call](media/claude-code/screenshot-card.png)

### Nudges and the browser check

- At the start of a session, when OpenBase is reachable, Claude gets one line
  saying so, with the live link.
- After Claude edits a frontend file (components, styles, templates), it gets
  one reminder per turn to check the change in a browser.
- With `requireBrowserCheck` on, a turn that edited frontend files cannot end
  until Claude has opened or checked a page (`navigate`, `check_page`,
  `screenshot`, `snapshot`, `visual_compare`, `record_flow` or `extract`).

## Develop the plugin

The plugin lives in [integrations/claude-code](../integrations/claude-code/).

```sh
cd integrations/claude-code
claude plugin validate .
claude plugin test .
claude --plugin-dir .                 # a session with your working copy loaded
claude plugin eval . --runs 3         # do the skills fire on the right prompts?
```

The eval cases in `evals/` answer from mocked MCP tools, so they need no
server; they need Claude Code signed in.

## Uninstall

```text
/plugin uninstall openbase@openbase
```
