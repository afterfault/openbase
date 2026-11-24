# MCP server for coding agents

OpenBase serves the [Model Context Protocol](https://modelcontextprotocol.io) so coding agents (Claude Code, Claude Desktop, Cursor, Codex and any other MCP client) can open real Chromium sessions to see, test and prove the web UIs they build.

- **Streamable HTTP** at `/mcp` on the public listener, authenticated with a project API key (`Authorization: Bearer <key>` or `X-BB-API-Key`), exactly like the REST API.
- **stdio** through `openbase mcp`, a small bridge that forwards a local stdio client to a server's `/mcp`. Use it for clients that only launch MCP servers as commands.

Every MCP connection keeps a *current session* (set by `session_create` or `session_use`); every tool also takes an explicit `sessionId`, and page tools take a `tab` (default: the active tab).

## Connect a client

Create a project key first (`openbase keys create --project ID --name agent`, or the admin API). In the examples, `https://openbase.example.com` is your server and `OB_KEY` the key.

### Claude Code

```sh
claude mcp add --transport http openbase https://openbase.example.com/mcp --header "Authorization: Bearer $OB_KEY"
```

Or with the stdio bridge (also tunnels your dev server on port 3000):

```sh
claude mcp add openbase --env OPENBASE_URL=https://openbase.example.com --env OPENBASE_API_KEY=$OB_KEY -- openbase mcp --tunnel 3000
```

### Claude Desktop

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

Sessions run on the OpenBase server, so `localhost` in a session is the session itself. Run a reverse tunnel on the machine with the dev server:

```sh
OPENBASE_URL=https://openbase.example.com OPENBASE_API_KEY=$OB_KEY openbase tunnel 3000
```

Then the agent calls `tunnels_list` and `tunnel_attach`, and opens `http://localhost:3000` in the session. The tunnel carries HTTP and WebSockets (hot reload works), only for sessions of the same project it was attached to. `openbase tunnel 3000 --session ID` attaches it to one session at once; `openbase mcp --tunnel 3000` runs the bridge and the tunnel together. Ports below 1024 and 9222/9223 are refused.

## Tools

Results are short text meant for a model: one line per item, ids first, actionable errors ("the session is not running ...; create a new one with session_create"). Images come back as MCP image content.

| Group | Tools |
| --- | --- |
| Sessions | `session_create` (contextId, persistContext, viewport, proxies, recordSession, timeoutSeconds, keepAlive, any other `POST /v1/sessions` field in `options`), `sessions_list`, `session_use`, `session_info`, `session_release`, `live_view`, `replay` |
| Reading | `snapshot` (accessibility tree with stable refs like `[ref=e42]` and accessibility issues), `screenshot` (viewport, full page or element; `save` returns a link), `extract` (Markdown or text), `console_logs`, `network_requests` |
| Acting | `navigate` (URL, back, forward, reload), `click`, `hover`, `type`, `fill` (one or many fields), `select_option`, `press`, `scroll`, `wait_for`, `handle_dialog`, `tabs` (list, open, switch, close), `upload_file`, `downloads`, `evaluate` |
| Checking | `check_page` (mobile, tablet, desktop: console errors, exceptions, failed requests, horizontal overflow, contrast, accessibility, a screenshot each), `visual_baseline_save`, `visual_compare`, `perf_trace` |
| Proving | `record_flow` (MP4, GIF and a screenshot per step, with optional captions), `run_start`, `run_end`, `run_info` |
| People and mail | `handoff`, `wait_for_human`, `inbox_create`, `inbox_messages` |
| Tunnels | `tunnels_list`, `tunnel_attach` |

Element tools take `ref` (from `snapshot`) or a CSS `selector`. Refs are Chromium backend node ids, so they stay valid for as long as the element exists, across snapshots.

### evaluate

`evaluate` runs arbitrary JavaScript in the page, so it is off by default. An operator turns it on per project:

```sh
curl -X PUT https://openbase.example.com/v1/x/admin/projects/$PROJECT/mcp \
  -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" -H "Content-Type: application/json" -d '{"evaluate":true}'
```

### Visual regression

`visual_baseline_save name=main label=home url=... viewports=[desktop,mobile]` stores PNGs as shots `home@desktop` and `home@mobile` in the set `main`, replacing only those shots. `visual_compare name=main label=home` captures the page again at the same viewports and compares pixel by pixel: a pixel differs when any channel differs by more than `tolerance` (default 8); a shot fails when more than `maxDiffRatio` of its pixels differ (default 0.001) or its size changed. Failing shots return a diff image (unchanged pixels greyed, changes in red) and a link to it.

### Human handoff

`handoff message="Log in with your SSO account, then press Done"` returns a link that expires (default 15 minutes, at most 24 hours). It opens a page with the message, the live view of the session (with mouse and keyboard unless `allowInput=false`) and a Done button with an optional note. `wait_for_human handoffId=...` blocks until Done (sending MCP progress notifications every 10 seconds) or its timeout (default 10 minutes, at most an hour), and returns the note. Pressing Done ends the link. The link carries a random secret; only its SHA-256 is stored.

### Test inbox

With `OPENBASE_INBOX_SMTP_ADDR` set (compose maps it to 127.0.0.1:2525), `inbox_create` returns a fresh address under `OPENBASE_INBOX_DOMAIN`. Point the app under test's SMTP at the listener; `inbox_messages inbox=<address> waitSeconds=30` returns each message's sender, subject, text and links. See [configuration](configuration.md).

### Artifacts

Screenshots, diffs, recordings, GIFs and HAR files are stored in the blob store and returned as links `/v1/x/artifacts/{id}?token=...`. The token is an HMAC of the artifact id, so a link works without an API key (for example in a PR description) and cannot be turned into another artifact's link. With an API key instead of a token, only the owning project can read it. Add `download=1` for an attachment.

## Eval runs

Every tool call on a connection is recorded as a step of an eval run (see [spec/runs.md](../spec/runs.md)): tool name, redacted input (anything named like a password, secret, token or file content is replaced by its length), a short output, timing, error and, after page-changing tools, a small JPEG of the page. The run starts with the first call (task "MCP session from <client>") or explicitly with `run_start task=... model=...`; `run_end status=passed score=1` ends it and returns the grader URL an external grader posts verdicts to. The dashboard shows the run's steps next to the session replay; `GET /v1/x/runs/{id}/export` returns JSONL. When the connection closes, its run ends as `completed`.

## Protocol notes

- The server negotiates MCP 2025-11-25, 2025-06-18 or 2025-03-26. Those keep a session per connection (`Mcp-Session-Id`), which holds the current browser session and the eval run. MCP sessions are bound to the project of the key that created them, and expire after an hour idle.
- Long tool calls (`wait_for_human`, `inbox_messages` with a wait, `record_flow`) answer over SSE; the server lifts its 2 minute request read limit for `/mcp`.
- Requests larger than 24 MiB are refused.
