# MCP server for coding agents

OpenBase serves the [Model Context Protocol](https://modelcontextprotocol.io) so coding agents (Claude Code, Claude Desktop, Cursor, Codex and any other MCP client) can open real Chromium sessions to see, test and prove the web UIs they build.

- **Streamable HTTP** at `/mcp` on the public listener, authenticated with a project API key (`Authorization: Bearer <key>` or `X-BB-API-Key`), exactly like the REST API. A hosted assistant such as Claude, which cannot be given a key, signs in instead when the operator sets `OPENBASE_OAUTH=on` ([connect an assistant](guides/assistants.md)).
- **stdio** through `openbase mcp`. On a developer machine it drives a Chrome on that machine by default, with no server at all ([local mode](local-mode.md)); with a server configured, it also forwards the server-only tools to the server's `/mcp`, and `OPENBASE_MODE=remote` makes it a plain bridge to the server.

[![A coding agent checks a local dev server through OpenBase MCP](media/demos/mcp-coding-agent.png)](media/demos/mcp-coding-agent.mp4)

*A scripted coding agent: `openbase tunnel`, `check_page`, `visual_compare`, `record_flow` and a graded run ([MP4](media/demos/mcp-coding-agent.mp4)). Tool output (real results, laid out for these pages): [check_page](media/demos/check-page.png), [visual diff](media/demos/visual-diff.png). Also: [runs and verdicts](media/demos/runs-verdict.png), [the `record_flow` MP4 as the agent received it](media/demos/record-flow.mp4), [human handoff](media/demos/human-handoff.mp4) and [its page](media/demos/handoff.png).*

Every MCP connection keeps a *current session* (set by `session_create` or `session_use`); every tool also takes an explicit `sessionId`, and page tools take a `tab` (default: the active tab). Each client works with the sessions it started unless it asks for others ([session owners](#session-owners)).

## Connect a client

On the machine where the tool runs, one command adds OpenBase to its config:

```sh
openbase connect claude-code        # or claude-desktop, codex, cursor, gemini-cli, antigravity, windsurf, vscode, cline, roo, zed, opencode, freehand
openbase connect --check claude-code
openbase connect --check            # every tool: ok, FAILED (with the reason), not connected
```

`openbase connect` merges one `openbase` entry into the tool's own file and
keeps every other server and setting (and, in JSON files with comments, the
comments). It
backs the file up first (`<file>.openbase-backup-<UTC time>`), refuses a file
it cannot parse rather than rewrite it, and running it again changes nothing.
On an existing entry it changes only the keys it owns (`command`, `args`,
`env`, the URL and headers, `type`) and keeps yours, such as `disabled`,
`autoApprove`, timeouts or Codex `tools` tables. In project scope it does not
follow a symlink out of the project.
By default the entry runs `openbase mcp` (stdio), which reads the key
`openbase up` saved, so no key is written to the file; with only
`OPENBASE_URL`/`OPENBASE_API_KEY` in the environment, the user file gets an
`env` block and is written with mode 0600.

| Flag | Effect |
|---|---|
| `--dry-run` | print the change as a unified diff; write nothing. API keys show as `<OPENBASE_API_KEY>` |
| `--project` (`--dir DIR`) | write the project file in the current directory (or DIR) instead of the user file |
| `--remove` | take the entry out again (backed up the same way); names any backups that still hold an API key |
| `--delete-backups` | with `--remove`: delete this file's backups that hold an API key |
| `--name NAME` | entry name, default `openbase` |
| `--transport http` | point the entry at `/mcp` with the key in a header (user scope only) |
| `--command PATH` | the `openbase` binary to run, default this one |
| `--print CLIENT` | print the entry instead of writing it; `--print generic` for any other MCP client. The key shows as `<OPENBASE_API_KEY>` unless you add `--show-key` |
| `--check CLIENT` | start the configured server as the tool would, list its tools, open and release a session. With `--project` it runs only the entry `openbase connect` writes (this `openbase mcp`, or `--command PATH`) and refuses anything else, since project files come with the repository |
| `--check` (no CLIENT) | the same check for every tool, one line each: `ok`, `FAILED` with the first line of the reason (details follow the list), `not connected`, or `shared` when two tools read the same file. User scope by default, `--project` for the project files. It exits non-zero when a connected tool fails or none is connected. Keys never appear in its output |
| `--list` | every client and the files it uses on this machine |

**Building an ADE or another app that runs agents?** Show the agent's browser
in your own page, with its cursor, its steps and a Take control button: see
[embed.md](embed.md). MCP results carry `_meta.openbase` with the session
and a view token, so your app can attach without parsing tool text.

### Claude Code plugin

In remote mode, when `openbase mcp` cannot reach the server as it starts (the server is down, a tunnel or VPN is not up yet, the key is refused), it still starts within a few seconds and lists one tool, `openbase_status`, instead of exiting: MCP clients show only "connection closed" for a server that exits. `openbase_status` names the server, the error and the fix, and tries again; the bridge also retries by itself (every 15 seconds at most) and lists the browser tools as soon as the server answers. Without any settings (no `OPENBASE_API_KEY` and no key saved by `openbase up`) it serves `openbase_status` with the setup steps; run by hand in a terminal, it prints the error and exits.

The [Claude Code plugin](claude-code.md) bundles the `openbase mcp` server
with skills (verify a UI change, test a flow, sign in with a person's help,
record proof for a PR, check a page at every width, debug in the browser,
sign up with a test inbox), a `browser-tester` agent, a live pane of the
browser (`/openbase view`, with Take control), a status line and screenshots
drawn under the tool call.

```sh
claude plugin marketplace add afterfault/openbase   # or a git URL, or the path of a clone
claude plugin install openbase@openbase
```

The bridge reads the key `openbase up` saved, or the server URL and API key
set in the plugin's options; `OPENBASE_URL` and `OPENBASE_API_KEY` in the
shell that starts Claude Code take precedence. Use the plugin or
`openbase connect claude-code`, not both; the plugin says so once per session
when it finds both.

### Where each tool keeps its config

Taken from each tool's documentation on 2026-11-26 and checked again on 2026-12-04 (the linked page).
`~` is your home directory; `<VS Code user>` is `%APPDATA%\Code\User` on
Windows, `~/Library/Application Support/Code/User` on macOS and
`~/.config/Code/User` on Linux.

| CLIENT | User file | Project file | Key | Docs |
|---|---|---|---|---|
| `claude-code` | `~/.claude.json` (`$CLAUDE_CONFIG_DIR/.claude.json` when set) | `.mcp.json` | `mcpServers` | [code.claude.com](https://code.claude.com/docs/en/mcp) |
| `claude-desktop` | `~/Library/Application Support/Claude/claude_desktop_config.json` (macOS), `%APPDATA%\Claude\claude_desktop_config.json` (Windows), `~/.config/Claude/claude_desktop_config.json` (Linux); stdio only | none | `mcpServers` | [modelcontextprotocol.io](https://modelcontextprotocol.io/docs/develop/connect-local-servers) |
| `codex` | `~/.codex/config.toml` (`$CODEX_HOME` when set) | `.codex/config.toml` (trusted projects) | `[mcp_servers.openbase]` | [learn.chatgpt.com](https://learn.chatgpt.com/docs/extend/mcp?surface=cli) |
| `antigravity` | `~/.gemini/config/mcp_config.json` | `.agents/mcp_config.json` | `mcpServers` | [antigravity.google](https://antigravity.google/docs/mcp) |
| `cursor` | `~/.cursor/mcp.json` | `.cursor/mcp.json` | `mcpServers` | [cursor.com](https://cursor.com/docs/context/mcp) |
| `windsurf` (alias `devin`) | `~/.config/devin/mcp_config.json` (`$XDG_CONFIG_HOME` when set), `%APPDATA%\devin\mcp_config.json` (Windows); the older `~/.codeium/windsurf/mcp_config.json` when only that one exists | none | `mcpServers` | [docs.devin.ai](https://docs.devin.ai/windsurf/plugins/cascade/mcp) |
| `vscode` | `~/.copilot/mcp-config.json` (`$COPILOT_HOME` when set) | `.mcp.json` (the same file and entry as `claude-code`; `.vscode/mcp.json` is deprecated in VS Code's docs) | `mcpServers` | [code.visualstudio.com](https://code.visualstudio.com/docs/agents/reference/mcp-configuration) |
| `gemini-cli` | `~/.gemini/settings.json` | `.gemini/settings.json` | `mcpServers` | [gemini-cli docs](https://github.com/google-gemini/gemini-cli/blob/main/docs/tools/mcp-server.md) |
| `cline` | `<VS Code user>/globalStorage/saoudrizwan.claude-dev/settings/cline_mcp_settings.json` when the extension is installed, else `~/.cline/data/settings/cline_mcp_settings.json` (`$CLINE_MCP_SETTINGS_PATH` overrides) | none | `mcpServers` | [docs.cline.bot](https://docs.cline.bot/mcp/configuring-mcp-servers) |
| `roo` | `<VS Code user>/globalStorage/rooveterinaryinc.roo-cline/settings/mcp_settings.json` | `.roo/mcp.json` | `mcpServers` | [docs.roocode.com](https://docs.roocode.com/features/mcp/using-mcp-in-roo) |
| `zed` | `~/.config/zed/settings.json` (macOS, Linux; `$XDG_CONFIG_HOME` when set), `%APPDATA%\Zed\settings.json` (Windows) | `.zed/settings.json` | `context_servers` | [zed.dev](https://zed.dev/docs/ai/mcp) |
| `opencode` (alias `open-code`) | `~/.config/opencode/opencode.json` (`$XDG_CONFIG_HOME`, `$OPENCODE_CONFIG`, `$OPENCODE_CONFIG_DIR`; `opencode.jsonc` when only that one exists) | `opencode.json` | `mcp` | [opencode.ai](https://opencode.ai/docs/mcp-servers/) |
| `freehand` | `~/.freehand/config.json` (`$FREEHAND_HOME` when set); the stdio entry has `"persistent": true`, so one bridge keeps the session between calls | none | `mcp_servers` | [microsoft/FreeHand](https://github.com/microsoft/FreeHand/blob/main/docs/usage.md#mcp-servers) |

### By hand

To write a config yourself, or for a remote server, create a project key first (`openbase keys create --project ID --name agent`, or the admin API). In the examples, `https://openbase.example.com` is your server and `OB_KEY` the key.

### Claude Code

```sh
claude mcp add --transport http openbase https://openbase.example.com/mcp --header "Authorization: Bearer $OB_KEY"
```

Or with the stdio bridge (also tunnels your dev server on port 3000):

```sh
claude mcp add openbase --env OPENBASE_URL=https://openbase.example.com --env OPENBASE_API_KEY=$OB_KEY -- openbase mcp --tunnel 3000
```

### Claude Desktop

`openbase connect claude-desktop` writes this for you. By hand,
`claude_desktop_config.json` (Settings, Developer, Edit Config):

```json
{
  "mcpServers": {
    "openbase": {
      "command": "openbase",
      "args": ["mcp"],
      "env": { "OPENBASE_URL": "https://openbase.example.com", "OPENBASE_API_KEY": "<key>" }
    }
  }
}
```

### Cursor

`~/.cursor/mcp.json` (or `.cursor/mcp.json` in a project):

```json
{
  "mcpServers": {
    "openbase": {
      "url": "https://openbase.example.com/mcp",
      "headers": { "Authorization": "Bearer <key>" }
    }
  }
}
```

### Codex

`~/.codex/config.toml`:

```toml
[mcp_servers.openbase]
command = "openbase"
args = ["mcp"]
env = { OPENBASE_URL = "https://openbase.example.com", OPENBASE_API_KEY = "<key>" }
```

Codex's Streamable HTTP support works too: `url = "https://openbase.example.com/mcp"` with `bearer_token_env_var = "OPENBASE_API_KEY"`.

## Testing a local dev server

In [local mode](local-mode.md) (the default for `openbase mcp` on a developer machine) the browser runs on your machine, so `http://localhost:3000` opens your dev server with no tunnel. The rest of this section is about server sessions.

Sessions run on the OpenBase server, so `localhost` in a session is the session itself. With the stdio bridge (`openbase mcp`, which the Claude Code plugin and `openbase connect` set up), the agent opens the tunnel itself: `tunnel_open port=3000` checks that something listens on port 3000 on the bridge's machine, opens a tunnel from there with the bridge's key, and attaches it to the current session. The agent needs no shell and no key; the tunnel stays open until the bridge stops, and a second call for the same port reuses it.

Without the bridge, run a reverse tunnel on the machine with the dev server:

```sh
OPENBASE_URL=https://openbase.example.com OPENBASE_API_KEY=$OB_KEY openbase tunnel 3000
```

Then the agent calls `tunnels_list` and `tunnel_attach`, and opens `http://localhost:3000` in the session. The tunnel carries HTTP and WebSockets (hot reload works), only for sessions of the same project it was attached to. `openbase tunnel 3000 --session ID` attaches it to one session at once; `openbase mcp --tunnel 3000` runs the bridge and the tunnel together. Ports below 1024 and 9222/9223 are refused.

A tunnel leaves `tunnels_list` as soon as its CLI exits; one whose machine vanished without closing goes within 20 seconds, and a CLI that reconnects replaces its previous tunnel rather than adding a second. Only the API key that opened a tunnel can attach it to sessions; other keys of the project see it in `tunnels_list` but get 403 from `tunnel_attach`. Open it with `openbase tunnel 3000 --share` to let every key of the project attach it. Once attached, any page loaded in that session can reach your app on `localhost:3000`, including pages from other sites the agent visits, so attach tunnels only to sessions you control and stop the tunnel when you are done.

## Session owners

Several agents often share one project key. Each session records who started it: the API key and, over MCP, a client label made of the MCP client's name and an id. The `openbase mcp` bridge picks that id once per process, so a client keeps its sessions when the bridge reconnects; a client connected over HTTP gets its MCP session id instead, or can send its own label in the `X-OpenBase-Client` header.

- `sessions_list` lists the caller's own sessions and says how many others it left out; `all=true` lists every session of the project, each with who started it.
- `session_use` and `tunnel_attach` on a session another client started are refused with an error that names that client; pass `force=true` to go ahead. Every other tool given that session's `sessionId` is refused the same way, until `session_use` with `force=true` makes it current.
- Sessions started over REST belong to every MCP client using the same key, and sessions with no recorded creator (from before owners were kept) to every key of the project.
- `session_info`, `recording` and `session_release` work on any session of the project.

Owners keep agents from driving each other's browsers by mistake. They are not an access boundary between people who hold the same key, since any client can pass `force=true` or send another label: give each team or tenant its own project for that.

## Tools

Results are short text meant for a model: one line per item, ids first, actionable errors ("the session is not running ...; create a new one with session_create"). Images come back as MCP image content.

| Group | Tools |
| --- | --- |
| Sessions | `session_create` (contextId, persistContext, viewport, proxies, recordSession, timeoutSeconds, keepAlive, resourceMapId and resourceMapMode (see [deterministic-runs.md](deterministic-runs.md)), wireTiming, statsTimeline, stealth, mode and humanInput (see [stealth.md](stealth.md)), passkeys (see [passkeys.md](passkeys.md)), audio (see [audio.md](audio.md)), camera (see [camera.md](camera.md)), any other `POST /v1/sessions` field in `options`), `sessions_list` (`all`), `session_use` (`force`), `session_info`, `session_extend`, `session_release`, `live_view`, `recording` |
| Contexts | `contexts_create` (a named context of cookies, storage and logins), `contexts_list` |
| Site atlas | `site_atlas` (what this project's agents learned about a site: affordances with locators, endpoints, rate limits and pace, compiled skills; see [site-atlas.md](site-atlas.md)) |
| Reading | `snapshot` (accessibility tree with stable refs like `[ref=e42]` and accessibility issues), `screenshot` (viewport, full page or element; `save` returns a link), `extract` (Markdown or text), `console_logs`, `network_requests` |
| Acting | `navigate` (URL, back, forward, reload), `click`, `hover`, `drag` (onto an element, or by `dx`/`dy` pixels for sliders and canvases; real mouse events, plus HTML5 drag-and-drop events for pages that use them, in iframes too; scrolls with the wheel during the drag to reach a target out of view, and says when the drop is unconfirmed), `type`, `fill` (one or many fields), `select_option`, `press`, `scroll`, `wait_for`, `handle_dialog`, `tabs` (list, open, switch, close; claim, release and give a tab: [tab ownership](tab-ownership.md)), `upload_file`, `downloads` (lists the session's files; `read=<id>` returns a text file of at most 64 KB as text), `evaluate` |
| Site tools | `site_tools` (the tools the page declares through WebMCP, with input schemas; page-provided text is labelled and capped), `site_tool_call` (`name`, `arguments`, `timeoutMs`; requests it makes go through safe-action holds). `navigate` says when a page offers tools. See [webmcp.md](webmcp.md) |
| Checking | `check_page` (mobile, tablet, desktop: console errors, exceptions, failed requests, horizontal overflow, contrast, accessibility, a screenshot each), `visual_baseline_save`, `visual_compare`, `perf_trace` |
| Proving | `record_flow` (MP4, GIF and a screenshot per step, with optional captions), `run_start`, `run_end`, `run_info`, `verify_run` (runs a check file like `openbase verify` and returns each claim and a link to the proof; see [verify.md](verify.md#from-an-agent-verify_run)) |
| Compiled functions | `compile_run` (turns this connection's run, or `runId`, into a compiled function that repeats it with no model), `run_function` (`params`, `version`, `repair`, `hold`), `repair_step` (`selector`, `map` or `abort` for a run paused at one step). Server only. See [compile.md](compile.md) |
| People and mail | `handoff`, `wait_for_human`, `control_state`, `annotations` (what a person pointed at in the live view, see [tab-ownership.md](tab-ownership.md#pointing-things-out)), `inbox_create`, `inbox_messages` |
| Connected accounts | `account_connect` (a person signs in once; saved to a context), `account_wait`, `accounts_list` (domains and last use, never cookie values), `account_delete` (see [embed.md](embed.md#connected-accounts)) |
| Tunnels | `tunnels_list`, `tunnel_attach` (`force`), `tunnel_open` (`port`, served by the stdio bridge) |
| Challenges | `list_challenges` (CAPTCHAs and bot challenges on the session's pages, with a screenshot and each one's box). OpenBase does not solve them: hand the step to a person with `handoff` and `wait_for_human` (see [stealth.md](stealth.md#captchas-and-bot-challenges)) |
| Safe actions | `list_pending_actions`, `decide_action` (`decision=approve` or `reject`), `approve_action`, `reject_action` (for sessions made with `session_create`'s `safeActions`; approving refuses unless `mcpApprove` is set, which the project's [minimum hold policy](safe-actions.md#project-minimum) can forbid). A page tool whose request gets held returns at once with `request held: <action id> ...`; the next call to the session reports a timeout or a decision made elsewhere. See [safe-actions.md](safe-actions.md#where-to-decide) |
| Audio | `audio_record` (the session's speaker to a WAV file), `audio_play` (a WAV, MP3, FLAC or Ogg file into its microphone), for sessions made with `session_create audio=true` (see [audio.md](audio.md)) |
| Camera | `camera_set` (an image or looping video onto the camera of a session made with `session_create camera=true`), `permissions_grant` (let a site use the camera, microphone and more without a prompt) (see [camera.md](camera.md)) |
| Diagnosing | `explain_slow` (where a session's or step's time went: network by phase and host, main thread, browser, OpenBase overhead, with stall, burst, slow-TTFB and slow-DNS flags), `crash_reports` (see [observability.md](observability.md#crash-reports)) |

`snapshot` with `compact: true` (experimental, off unless asked for) returns a flatter view of the same tree: landmarks as `== main ==` lines, headings as `#`, interactive elements as `[e42] button Add to cart` (the same refs), the text of each block (paragraph, list item, cell and so on) as one quoted line, decorative images left out, and long link lists cut after 8 with a count and the `ref` of the list to expand. Page text is always a quoted string, so it cannot pass for an element, heading or section line. Text is never shortened except by `maxChars`; where that cuts a text line, the line ends with the `ref` to snapshot for the rest. A `<select>` is one line that lists its options (`[e9] combobox Country = "Canada" options: Canada | India`), since `select_option` takes an option's label; a label that only repeats its control's name, and separators between links such as `·` and `|`, are left out. A landmark the tab's compact view already showed with the same content, such as a site's header, navigation and footer on its next page, is one line, `== navigation Main == same as before (12 elements, their earlier refs still work; snapshot ref=e544 lists it)`: the refs the agent saw for its elements find the same elements on the new page, and `snapshot ref=<landmark>` shows it whole. It is roughly a third of the size of the full snapshot on content pages; [benchmarks](benchmarks.md#speed) has the token counts.

After `click`, `type`, `fill`, `select_option`, `press`, `hover`, `scroll`, `drag` and `navigate`, the result says what the action changed, so you rarely need another `snapshot`. An action that leaves the tab on the same document, title and URL leaves out the `tab` line. Once the page settles (and its fetch and XHR requests from the action finish, up to 2 seconds), it is compared with the page as the last snapshot or action left it: a changed URL or title, dialogs that opened or closed, the text of live regions, alerts and result counts (`text: "37 results" in main [ref=e11] (was "400 results")`), then elements and text added (`+`, such as `+ text "$18 with code"`), and elements removed (`-`) and changed (`~`, such as `[expanded]` or `[checked]`), grouped under their landmark. Every element line carries its ref, and those refs work in the next call. A list that re-renders the same rows does not count as a change. The report is at most about 3000 characters; past that it ends with how many changes it left out. A navigation to a new document returns the new page whole when it is small (in the compact view in the core and browse profiles, in the snapshot format in full) (about 2000 characters or less, such as a sign-in form or a confirmation page; in the compact view, once landmarks shown before are cut to a line, so a product page usually fits too), and otherwise an outline of it: each landmark with its ref and how many elements it holds. `observe: "none"` leaves the report out, and `observe: "snapshot"` returns a full snapshot instead. Reading the page for the report takes about as long as a snapshot: little on most pages, a few hundred milliseconds on pages with thousands of elements.

`snapshot` with `find` searches the whole page (names, values and text; a regular expression or plain text, ignoring case) and returns only the matching elements, each with its refs, under the landmark it sits in and with a few lines around it. When the matches don't fit, the first match in every landmark is kept before more of any one, and the answer says how many are left out where. A snapshot longer than `maxChars` is not cut at the top of the page alone: it starts with an outline of every landmark (ref, element count, and whether it is shown below), then as much of the page as fits. Read one part with `ref`, or search with `find`, rather than raising `maxChars`.

Element tools take `ref` (from `snapshot`) or a `selector`. Refs are Chromium backend node ids, so they stay valid for as long as the element exists, across snapshots; `e42`, `[ref=e42]` and `ref=e42` are all accepted. A ref belongs to the page that showed it: after the tab navigates to a new document, its old refs are refused until a new snapshot, since Chromium reuses node ids across documents. Selectors are CSS or Playwright-style: `text=Sign in`, `role=button[name="Sign in"]`, `button:has-text("Sign in")`, `:text-is("Total")`, `:visible`, `>> nth=1`, `xpath=//a`, `data-testid=save` and the other `id=`, `placeholder=`, `alt=` and `title=` engines. Unquoted bodies are taken as written (`text=Don't have an account?`, `a:has-text(Don't)`), `role=` names take an `i` or `s` case flag (`[name="save"i]`), and a Playwright form can sit inside `:has()`. A selector list (`button:has-text("Log in"), a:has-text("Log in")`) matches what any of its selectors match, in document order. A selector neither form accepts is refused with an example of one that works. `snapshot` takes a `ref` or `selector` to show just that part of the page.

Every turn carries the tool list, so OpenBase offers three profiles. `openbase mcp` asks for the **core** profile unless `--profile` or `OPENBASE_MCP_PROFILE` names another: 14 tools (`navigate`, `snapshot`, `click`, `fill`, `type`, `press`, `select_option`, `scroll`, `query`, `screenshot`, `wait_for`, `tabs`, `handoff`, `session_release`; page tools start a session, and `session_create` answers by name), about 2,600 tokens, with rarely used parameters (`sessionId`, `timeoutMs`, `force`, `noRetry`, `hrefs`, `maxChars`, `compact`) left out of the listed schemas. The **browse** profile (`?profile=browse`, `--profile browse`) lists 22 tools: the session, page, action and handoff tools, `query` and `downloads`. The **full** profile lists everything, and is the default of the HTTP endpoint when the URL names no profile. In the core and browse profiles `snapshot` returns the compact view unless `compact: false` asks for the tree. Their instructions are about browsing. Tools a profile leaves out, and parameters left out of a listed schema, still answer when called by name. `bench/mcp` measures the profiles against Playwright MCP and Chrome DevTools MCP.

`query` reads the elements a selector matches as JSON: the total `count` and, for up to `limit` matches (default 50), each one's tag, visible text, the attributes named in `attrs` (`href` by default, as absolute URLs) and a `selector` like `li >> nth=1` that the action tools accept. It runs no script of yours and never reads a password field's value, so it works where `evaluate` is turned off. Use it for link lists, result rows, prices and counts.

A selector waits for its element: `click`, `hover`, `type`, `fill` and `select_option` keep looking until a visible match appears and, for a click, until it can be hit, for up to 3 seconds by default (`timeoutMs` sets it per call, up to 30000). A selector that is not valid fails at once. Selectors search open shadow roots and same-origin iframes as well as the page, so `#pay`, `text=Accept` and `role=button[name="Buy"]` find elements inside web components and embedded same-origin frames; `>>` chains continue into them. Cross-origin frames cannot be searched: when a selector matches nothing and the page has one, the error says so and gives the frame's URL, which you can `navigate` to in order to act inside it. When a selector matches nothing, the error also names the elements closest to what it asked for, matched by the words of its quoted text, id, classes and attributes against each element's accessible name, with refs to use in the next call: `closest on this page: button "Sign in" [ref=e42]`. Refs need no wait: they name an element that already exists.

Element tools recover by themselves from the common ways a step goes wrong:

- A ref whose element was replaced (the page re-rendered) is found again by its role and name in a fresh snapshot, and the action is retried once, but only when the match is certain: the snapshot showed one element with that role and name and the page has exactly one now. Otherwise nothing is clicked, and the error lists the refs that now have that role and name, or says the element is gone, and asks for a new snapshot.
- A click on an element covered by another (a sticky header, a cookie bar) scrolls the target to the middle of the viewport and keeps checking until the wait runs out, then fails with what covers it. When the cover looks like a banner or dialog (fixed or sticky, `role=dialog`, a cookie, consent or newsletter box, in a shadow root too), the error also names the buttons most likely to close it, close buttons first, then accept, then reject, each with its ref: `covered by div#cookie at its center; it looks like a banner or dialog, likely closed by button "Close" [ref=e91] (its other buttons: button "Accept all" [ref=e88]): click one, then retry; or pass force=true`. Nothing is clicked for you: choosing what to accept is the caller's call.
- `fill`, `type` and `press` on a hidden or zero-size input scroll it into view and retry; when it is still hidden, the error names the nearby visible control that likely shows it (a "Search" button, a collapsed section) with its ref.
- `select_option` works on ARIA comboboxes and listboxes as well as `<select>`, and on what agents often point at instead: a `<label>` of a `<select>`, a wrapper holding one `<select>`, or a wrapper holding one combobox (ng-select, react-select). It opens the control and clicks the option whose label matches. It looks only in the control's own popup (the elements its `aria-controls` and `aria-owns` name, or a popup the opening click showed), never in other menus on the page, and takes a label that only contains the value only from that popup.
- Calls on a tab run one after another: two calls never interleave their clicks or keystrokes, and a `snapshot` or `extract` sent while a `navigate` is loading waits for it. `handle_dialog` and `wait_for` do not wait, so a dialog can always be answered. A call waits at most 30 seconds for the tab; past that it fails, says how long the earlier call has held the tab, and suggests a new tab.
- No page call hangs. Once a page tool has its browser, `snapshot`, `screenshot`, `extract`, `query`, `tabs`, `wait_for`, `handle_dialog` and the actions (`click`, `type`, `fill`, `select_option`, `press`, `scroll`, `hover`, `drag`) end after 1 minute, `navigate` after 90 seconds, `evaluate` after 2 minutes and `check_page` after 4, plus any `timeoutMs` or `timeMs` the call asks for. The error says how the page was found: it answers again (call again), it is still busy (wait, then call again), or it was stuck. When a later call on the same page, within 5 minutes, gets no answer either, OpenBase stops the script that holds the page, which keeps the tab and its logins (not while a person has control, nor in a tab another agent owns). What the page was doing is then cut off, for example an answer that was still streaming in, so every result from that page starts with `page may be incomplete` until the tab loads a page again: a program that scores or stores page text should ask again rather than keep it. If stopping the script does not help, the error says to open the URL in a new tab of the same session. Each such call is a warning in the server's log with the tool, the session and what was found, without the page's address or content. On a server, calls in a session with safe actions get no deadline, since one may wait for a person's decision. A `screenshot` of a tab that paints no frame (a blank or frozen page, or a link that turned into a download) fails after 20 seconds and points to `snapshot`, `extract` and `downloads`; the tab is free again at once.
- An action that opens an `alert`, `confirm` or `prompt` returns at once with `dialog open: confirm "Delete this item?"; call handle_dialog ...` rather than waiting on the blocked page; `handle_dialog` answers it.
- Browser protocol errors are reported in plain words, never as raw protocol text.
- `screenshot` returns an image at most 1280 px wide: a model pays for an image by its area, on every later turn. A wider viewport or element is scaled down. `fullSize: true` (a parameter the core profile accepts but does not list) returns every pixel, and the copy `save` stores is always full size.
- `screenshot` of one element (`ref` or `selector`) leaves out the fixed and sticky elements drawn over it, such as a site's sticky header or a floating chat button: they are hidden for the capture and shown again right after. The element's own ancestors and descendants stay, so an element inside a sticky header keeps it.

### Session lifetime

A session from `session_create` ends after 30 minutes with no tool call (`timeoutSeconds` sets another window, 60 to 21600 seconds; a value outside that range is clamped and the result says which value it used, as `session_extend seconds` is). Every tool call on it moves the end forward by the window, and a long call (`wait_for`, `wait_for_human`) keeps it alive for as long as it runs, and `session_extend seconds=N` keeps it longer before a pause (and makes N the new window). A session never runs past 24 hours from its creation. When fewer than 60 seconds remain, the result of a call ends with a warning line naming the end time. On the Docker runtime the sandbox also freezes after 2 minutes without browser traffic and thaws on the next call, so a long pause costs no CPU. Passing `timeout` in `options` keeps the old fixed lifetime. A session that ends because its time ran out is `TIMED_OUT` in `session_info` and the REST API, whatever `keepAlive` says; `keepAlive` only decides whether a disconnect ends it. When the client ends its MCP session (HTTP `DELETE`, which `openbase mcp` sends when the agent exits) or the MCP session idles out after an hour, the sessions it created with `session_create` are released; sessions it only chose with `session_use` keep running.

`navigate` starts a session itself when the connection has none, or when its current session was released, with the defaults `session_create` uses, and its result begins `Started session <id> with the defaults because ...`. Other page tools with no session fail with `no current session: navigate to a URL starts one, or call session_create (or pass sessionId)`. When the current session failed (its browser crashed or ran out of memory) or ran out its time, the next call that needs a page (navigate, click, snapshot and the other page tools) starts a session in its place with the same context (its logins) and viewport, reopens the tabs the old one had open, and says which session ended, why, and what it reopened; refs from before do not carry over. A released session is not replaced for other page tools, and a session named by `sessionId` is never replaced: those calls say the session ended and that `navigate` without `sessionId` starts a new one. `session_create` and these automatic starts wait up to 60 seconds for a free slot when the server or project is at capacity, instead of returning `429` at once.

When a tab's page crashes (its renderer ran out of memory or died) the session keeps running: the next call reloads the page at the URL it was on before it acts, and its result says the page crashed, why, and that it was reloaded (page state such as form input is lost). A call that opens another page in that tab does not reload the crashed one first, since a page that crashes each time it loads would crash the tab again during the call: `navigate` to a URL, `back` or `forward`, `perf_trace`, `visual_baseline_save` and `visual_compare` with a `url`, `check_page` with `inTab`, and `record_flow` whose first step is `navigate`. Their result says the page crashed and was not reloaded, and they open their page. A page that crashes again within 30 seconds of being reloaded is not reloaded a third time: the tab is left on `about:blank`, and the result says so and to navigate to another page.

A call on a session that has ended says which session, when and why it ended, the page it was last on, and how to carry on, for example: `session 6f1c… ended at 2026-11-28T10:45:00Z (idle timeout 1800 s); last URL https://shop.example/cart; create a new one with session_create (contextId 1b2e… keeps its logins)`.

`contextId` takes a context id or name. With `persistContext: true`, a name no context has yet creates that context, so `session_create contextId=shop-login persistContext=true` is enough to start keeping a login. One session at a time persists a context: while another does, `session_create` fails and says which session it is and how to continue in it. A session `navigate` starts by itself has no context; when the project has saved ones, the result names up to five.

### evaluate

`evaluate` runs arbitrary JavaScript in the page, so it is off by default. An operator turns it on per project:

```sh
curl -X PUT https://openbase.example.com/v1/x/admin/projects/$PROJECT/mcp \
  -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" -H "Content-Type: application/json" -d '{"evaluate":true}'
```

The setting governs what the MCP surface lets an agent run. With it off, `evaluate` is left out of the project's `tools/list` (a call by name is refused with the reason), `javascript:` URLs are refused by every tool that opens a URL (`navigate`, `tabs open`, `record_flow`, `check_page`, `visual_*`, `perf_trace`), and `session_create` does not return the CDP connect URL (it still returns the live view). Direct CDP through the REST API is a separate capability: anyone holding the project's API key can get a session's connect URL from `POST /v1/sessions` and run any script over it, whatever this setting says.

### Visual regression

`visual_baseline_save name=main label=home url=... viewports=[desktop,mobile]` stores PNGs as shots `home@desktop` and `home@mobile` in the set `main`, replacing only those shots. `visual_compare name=main label=home` captures the page again at the same viewports and compares pixel by pixel: a pixel differs when any channel differs by more than `tolerance` (default 8); a shot fails when more than `maxDiffRatio` of its pixels differ (default 0.001) or its size changed. Failing shots return a diff image (unchanged pixels greyed, changes in red) and a link to it. Replacing a shot deletes its old image. Saves to the same set are serialized, so concurrent saves of different labels all land.

### Human handoff

`handoff message="Log in with your SSO account, then press Done"` returns a link that expires (default 15 minutes, at most 24 hours). The result starts with the link on a line of its own and tells the agent to show it in its reply, since people often see the agent's reply and not its tool results. The link opens a page with one thin bar (the message, when the link expires, an optional note and Done) over the live view of the session, with mouse, keyboard, touch and paste unless `allowInput=false`. With input allowed, the page is laid out at the size of the person's window while they have it open, so it fills the window and its frames show 1:1 rather than stretched; the agent's own layout comes back when they close it.

Through `openbase mcp` (the stdio bridge), a `handoff` or `account_connect` link from the server is also opened in the default browser when the bridge runs on a machine with a screen (Windows, macOS, or Linux with a display); `OPENBASE_OPEN_LINKS=off` turns that off. A server left at the default `OPENBASE_PUBLIC_URL` (loopback) hands out links that work only on its own machine; the bridge rewrites such a link to the address it reaches the server at (a tunnel's local port, say), so it opens where the bridge runs. For people on other machines, set `OPENBASE_PUBLIC_URL` to the address they open. `wait_for_human handoffId=...` blocks until Done (sending MCP progress notifications every 10 seconds) or its timeout (default 10 minutes, at most an hour), and returns the note. Pressing Done ends the link, and so does its expiry: live views already open through it are closed with WebSocket code 4001 within about a second. The link carries a random secret; only its SHA-256 is stored.

### Take control

An app that embeds the session (see [embed.md](embed.md#control)) can let a
person take control of the browser. While they hold it, driving tools
(`navigate`, `click`, `type`, `fill`, `press`, `tabs open` and the rest)
return at once with a `human_in_control` error (structured content
`{"error":"human_in_control","sessionId","holder","by","since","next"}`);
read-only tools still work. `wait_for_human` without `handoffId` waits until
the person gives control back, and `control_state` or `session_info` shows
who holds it.

### Live view in the conversation

Clients that draw [MCP Apps](https://modelcontextprotocol.io/extensions/apps)
views (the `io.modelcontextprotocol/ui` extension) show the session's screen
inside the conversation. When the client's `initialize` names the extension
with an HTML view type, `session_create`, `session_use` and `live_view`
show one session live, and `live_wall` shows every running session of the
project (this client's by default, all with `all: true`), as a grid to pick
from. `live_view` is listed to these clients in every profile, so an agent
on the core profile can open the view too. Clients without the extension see
none of this and keep the links `live_view` returns; `OPENBASE_MCP_APPS=off`
in the server's environment turns the views off for every client.

From the view a person can:

- **Watch.** Frames stream while the view is open (JPEG, at most 1280 pixels
  wide), with the tab's title and address, the agent's latest calls, and a tab
  list to follow another tab.
- **Take control and give it back.** While they hold it, the agent's driving
  tools return `human_in_control` as in [take control](#take-control), and a
  driving call already running stops. Their clicks, scrolling and typing go to
  the page. Giving control back tells the agent where the page is now.
- **Point at an element.** A click or a dragged box, with an optional note,
  becomes an annotation (`annotations` lists it, and the agent's next call
  says so). A note is also sent to the agent as a message.
- **Write to the agent.** The view's message box posts into the conversation.

Held actions are not decided from the view: it shows how many wait and a
button that opens the dashboard, where a person decides them.

The view runs in the client's sandbox and makes no network requests. It reads
frames and steers through app-only tools (`live_poll`, `live_input`,
`live_control`, `live_annotate`, `live_sessions`), which the client calls
for it over the same MCP connection; clients hide them from the model. On a
server, watching uses the session agent's own page connection, the one the
live viewer uses: it never keeps a session alive, is not recorded in eval
runs, and keeps working while a person holds control. A person's private
tabs ([tab ownership](tab-ownership.md)) are left out of the view.

Taking or giving back control, input and pointing also need the view's
grant: the results that open a view carry it in `_meta.openbase.viewGrant`,
which the client gives the view and not the model. A grant steers only its
own MCP connection and lasts 24 hours; opening the view again gives a fresh
one. A view without one can still watch.

### `_meta`

`session_create` and `session_use` results carry
`_meta.openbase = {sessionId, viewerUrl, eventsUrl, embedToken, embedTokenExpiresAt}`
(a 15-minute view token), plus `viewGrant` for a client that draws views
([live view in the conversation](#live-view-in-the-conversation)); every driving tool's result carries
`_meta.openbase.sessionId`, and a page that asks to sign in adds
`connectRequest`. See [embed.md](embed.md#the-_meta-contract).

### Test inbox

With `OPENBASE_INBOX_SMTP_ADDR` set (compose maps it to 127.0.0.1:2525), `inbox_create` returns a fresh address under `OPENBASE_INBOX_DOMAIN`. Point the app under test's SMTP at the listener; `inbox_messages inbox=<address> waitSeconds=30` returns each message's sender, subject, text and links, newest first. Storage is capped: an inbox keeps its newest 200 messages and a project its newest 100 MiB of mail, evicting the oldest first, and inboxes (with their mail) are deleted when they expire: after 24 hours by default, at most 7 days. One SMTP connection may name at most 100 recipients (`452` after that) and deliver at most 32 MiB in total (`552`). See [configuration](configuration.md).

### Artifacts

Screenshots, diffs, recordings, GIFs and HAR files are stored in the blob store and returned as links `/v1/x/artifacts/{id}?expires=...&token=...`. The token is an HMAC of the artifact id and the expiry, so a link works without an API key for 24 hours (for example in a PR description) and cannot be turned into another artifact's link or extended. Afterwards, or with an API key instead of a token, only the owning project can read it. Add `download=1` for an attachment.

HAR files are redacted before they are stored. Headers keep their values only when they describe the transfer (type, length, caching, encoding, CORS and fetch metadata, `Location`, `Referer`, `User-Agent`); every other header, `Authorization`, `Cookie` and `Set-Cookie` among them, keeps its name only. Sensitive query parameters in URLs, `Location` and `Referer` (`code`, `access_token`, `token`, `signature`, `X-Amz-*` and anything named like a key, secret or password) and URL user info are masked. Request bodies are never stored, only their size and type. Under the `strict` [privacy setting](privacy.md), `perf_trace` keeps only each request's method, URL without its query, status, sizes and timings.

## Eval runs

Every tool call on a connection is recorded as a step of an eval run (see [spec/runs.md](../spec/runs.md)): tool name, redacted input (anything named like a password, secret, token or file content is replaced by its length), a short output, timing, error and, after page-changing tools, a small JPEG of the page. Values typed or chosen with `type`, `fill` and `select_option` are stored as `[N chars]`, whatever the field; values typed by `record_flow` into password inputs or fields that look secret (by type, autocomplete, name, id, label or placeholder) are stored as `[N chars]` wherever they appear in the step. Field values in stored page text (`value="..."` attributes, and the value a snapshot shows next to a field) and the new text an action's report shows are replaced by their length too. Signing keys, handoff, artifact and grader tokens, and OAuth or cloud-storage signatures in URLs are stored as `[redacted]`. `extract` shows password field values as `[hidden]`. In a run started with `run_start compile=true`, outside the `strict` privacy setting, browser steps also store a capture for compiling: the elements acted on and the page's XHR and fetch calls as templates, with typed values as placeholders and answers as their shape only (see [compile.md](compile.md#what-is-recorded)); other runs keep only each call's method, address without the query and field types. The run starts with the first call (task "MCP session from <client>") or explicitly with `run_start task=... model=...`; `run_end status=passed score=1` ends it and returns the grader URL an external grader posts verdicts to. The dashboard shows the run's steps next to the session recording; `GET /v1/x/runs/{id}/export` returns JSONL. When the client ends its MCP session (HTTP `DELETE`), its run ends as `completed`. Runs nobody ended are swept to `aborted` with the outcome `abandoned: no activity` at startup and every 10 minutes: MCP runs idle for 2 hours (the MCP session idles out after one, so it was lost), API runs idle for 24 hours. The grader URL accepts verdicts until 30 days after the run ends; after that it returns 403 and verdicts need an API key.

## Protocol notes

- The server negotiates MCP 2025-11-25, 2025-06-18 or 2025-03-26. Those keep a session per connection (`Mcp-Session-Id`), which holds the current browser session and the eval run. MCP sessions are bound to the project of the key that created them, and expire after an hour idle.
- Long tool calls (`wait_for_human`, `inbox_messages` with a wait, `record_flow`) answer over SSE; the server lifts its 2 minute request read limit for `/mcp`.
- Requests larger than 24 MiB are refused.

### Send sessions through a home exit

`openbase mcp --exit NAME` (or `OPENBASE_EXIT=NAME` in the server's
environment) adds `options.egress.exit` to every `session_create` that names
no exit and no proxies, so sites see that machine's address instead of the
server's. It applies to the stdio bridge only. See [home-exit.md](home-exit.md).
`options.egress.exit: "none"` creates a session without a home exit even with
`--exit` set. When a page cannot load because the session's exit is
unreachable (`net::ERR_TUNNEL_CONNECTION_FAILED`), `navigate` names the exit
the session uses, says whether it is paused, and gives both ways on: bring the
exit back online, or create a session with `exit: "none"`.

## When the server stops answering

In remote mode, `openbase mcp` (the stdio bridge) keeps working when the
OpenBase server, or the tunnel or VPN in front of it, stops answering.
`OPENBASE_FALLBACK=local` (the default) turns this on; `off` reports the outage
instead.

- **What counts as not answering:** a refused or reset connection, a timeout,
  a dropped MCP connection, a gateway that cannot reach the server (HTTP 502,
  503, 504), or a server that stops answering pings while a call waits (the
  bridge pings after 20 seconds and every 20 seconds after, and gives a ping
  10 seconds). Any other HTTP status, such as 401, 413 or 429, is the
  server's answer: the call is not sent again, and the agent gets the status
  (`413` says the call is too large for the server).
- **Trying again:** for about 10 seconds the bridge tries the server again.
  A call is sent again only when it cannot have run (it never reached the
  server) or it only reads: read-only tools, and `navigate` to an `http`,
  `https` or `about:blank` URL. `navigate` to `javascript:`, `data:` or
  other URLs, `back`, `forward` and `reload` are not sent twice. A call that
  may have run is reported with an unknown outcome instead.
- **Serving on this machine:** after that, the page and session tools run on
  this machine's browser under the same names. The next result says so once
  and reopens the page the agent was on. The bridge goes back to the server at
  the next `session_create` that finds it answering. When the server did not
  answer as the bridge started and no call has run here yet, the bridge goes
  to the server as soon as it answers.
- **What this machine opens for the server:** only `http` and `https` pages
  (and `about:blank`, `back`, `forward`, `reload`), never a private, LAN,
  loopback, link-local or cloud metadata address, nor an address of this
  machine. Every address a name resolves to is checked. Loopback is allowed
  for a port that `tunnel_open` serves from this bridge. Links the agent
  clicks on a page loaded here are not checked.
- **Home exit:** a bridge started with `--exit NAME` usually runs on the
  exit's own machine. When a `navigate` fails because that exit is
  offline (not connected to the server), the bridge loads the page on this
  machine's browser, which is on the exit's network. It does so only when
  the server reports the exit as offline in the result's `_meta`
  (`openbase/homeExit`). A paused exit, and an exit that refused the address
  or could not reach it, refused on purpose: the bridge passes that error on.
  Pages loaded here then follow the exit's rules: ports 80 and 443 only, and
  no private or local addresses.

## Replicas

MCP session state (project, client, the API key and owner label it acts as, the sessions it started or chose to use, current browser session, eval run and its screenshot setting) is stored in Postgres, not in the replica's memory, so a client may reach any replica behind the load balancer with no sticky sessions. If the replica serving a client dies, its next request goes to another one and carries on with the same `Mcp-Session-Id`, the same current session and the same run; a tool call that was in flight when the replica died fails and can be retried. The server sends no standalone event stream (`GET /mcp` answers `405`), so nothing is lost with a replica but in-flight calls. An unknown or expired `Mcp-Session-Id` answers `404`, and the client starts a new MCP session.

### Site memory

OpenBase remembers the pages a project's agents reached on each site (host and path only, no query string). When navigate lands on a missing page, an error page or a bot check, its result lists up to five pages on that site that worked, closest to the requested URL first:

    pages on example.com that this project's agents reached:
    - https://example.com/news/public-relations "Press releases"

Pages are kept per project, are not recorded for sessions with strict privacy or stealth sessions, expire with OPENBASE_RETENTION_DAYS and are deleted with the project.

### Site atlas

Beyond pages, OpenBase learns how each site works: its search box, login form, pagination and filters (with locators to act on directly), the endpoints its pages call, its rate limits and the pace to keep, and compiled skills registered for it. The first time a connection's navigate reaches an origin the atlas knows, the result ends with a note of at most five lines:

    site atlas for https://shop.example.com (learned by this project's agents; site_atlas lists all):
    - search: type into input[name="q"] (form GET /search); used before
    - pacing: HTTP 429 seen 2x; keep 2s between page loads

`site_atlas` lists every entry with its provenance, confidence and expiry. Structure only, never page text, values or secrets. See [site-atlas.md](site-atlas.md).
