# Claude Code, Codex, Cursor and other coding agents

Give a coding agent a real browser with one command, so it checks its own UI
changes before it calls them done.

## Use case

You ask your agent to fix a layout bug. Without a browser it edits CSS and
hopes. With OpenBase it opens `localhost:3000`, reads the console and failed
requests, takes a screenshot at phone and desktop widths, and tells you what
changed, or that the fix did not work.

## Setup

Install the CLI, then connect your tool in local mode (a Chrome on this
machine; no Docker, server or key):

```sh
brew install afterfault/tap/openbase      # or: npx @afterfault/openbase connect claude-code --local
openbase connect claude-code --local      # or codex, cursor, gemini-cli, opencode, vscode, zed, windsurf, cline, roo, antigravity
openbase connect --check claude-code
```

`--check` starts the server the way your tool will, lists its tools, and opens
and releases a session. `connect` also installs the `openbase` skill and adds
a short "use OpenBase for browser work" section to the tool's instructions
file, so the agent reaches for it without being told (`--no-skill` and
`--no-rule` leave those out).

What it writes, for example in Codex's `~/.codex/config.toml`:

```toml
[mcp_servers.openbase]
command = "/opt/homebrew/bin/openbase"
args = ["mcp"]

[mcp_servers.openbase.env]
OPENBASE_MODE = "local"
```

Every tool, its config file and the by-hand entries are in
[MCP: connect a client](../mcp.md#connect-a-client).

### Claude Code: the plugin

The [Claude Code plugin](../claude-code.md) adds skills (`verify-ui-change`,
`test-user-flow`, `prove-it-for-a-pr` and more), a status line, and a live
browser pane beside the chat:

```text
/plugin marketplace add afterfault/openbase
/plugin install openbase@openbase
/reload-plugins
```

Use the plugin or `openbase connect claude-code`, not both.

### Any other MCP client

```sh
openbase connect --print generic --local
```

prints an `mcpServers` entry to paste into any client that launches commands.

## Prompts that work well

- "I changed the navbar. Open localhost:3000 and check it looks right on
  phone and desktop."
- "Click through sign-up with a throwaway email and tell me which step
  fails."
- "Record the checkout flow working and add it to the pull request."

## Benefits

- Each agent session gets its own browser context, so parallel agents never
  share cookies or tabs.
- Local mode reaches `localhost` directly; with a server, `openbase mcp
  --tunnel 3000` brings your dev server to the remote browser
  ([testing a local dev server](../mcp.md#testing-a-local-dev-server)).
- A login you make once (by hand, through `handoff`) is saved under a
  profile name and reused, and stays on your machine
  ([saved logins](../local-mode.md#saved-logins)).
