# Use OpenBase with T3 Code

[T3 Code](https://github.com/pingdotgg/t3code) runs coding agents (Codex,
Claude and others) in threads, each on its own branch or worktree. Add
OpenBase as an MCP server and every agent in every thread gets a browser of
its own to open the app it is changing, click through it and report what it
saw.

## Use case

You run three threads at once: one fixes the sign-up form, one restyles the
pricing page, one chases a console error. Each agent starts its branch's dev
server, opens it in its own OpenBase session (separate cookies, storage and
tabs, so a test login in one thread never leaks into another), checks the
change, and attaches a screenshot to its summary. When a page needs a real
login, the agent hands the browser to you instead of guessing a password.

T3 Code's own browser pane is still the place where you preview the app
yourself. OpenBase is the agent's browser: isolated per session, scriptable,
and able to keep logins on your machine between runs.

## Setup

1. Install the CLI (macOS and Linux shown; Windows and npm options are in the
   [quickstart](../../README.md#quickstart)):

   ```sh
   brew install afterfault/tap/openbase
   ```

2. Print the server entry for any MCP client. `--local` drives a Chrome on
   this machine, with no Docker, server or key:

   ```sh
   openbase connect --print generic --local
   ```

   ```json
   {
     "mcpServers": {
       "openbase": {
         "command": "/opt/homebrew/bin/openbase",
         "args": ["mcp"],
         "env": { "OPENBASE_MODE": "local" }
       }
     }
   }
   ```

3. Add it to T3 Code. In T3 Code's settings, add an MCP server and paste the
   `openbase` entry (T3 reads the `{command, args, env}` shape), or merge it
   into the `mcpServers` of T3's `settings.json`. A thread can switch the
   server on or off for itself; the settings give the default.

   On a T3 Code build without shared MCP servers, connect the provider CLIs
   T3 drives instead. Codex reads `~/.codex/config.toml`, so this covers its
   threads:

   ```sh
   openbase connect codex --local
   openbase connect --check codex
   ```

4. Start a thread and ask for something that needs a browser: "Run the dev
   server, open the sign-up page and tell me if the form submits."

## Tips

- **Many threads, one Chrome.** In local mode every `openbase mcp` shares one
  Chrome, and each session is a browser context of its own. A thread costs
  about 55 MB more, not another browser.
- **A longer tool list.** `openbase mcp` lists 13 core tools. Add
  `"--profile", "full"` to `args` for console, network and dev-server
  tunnels, or `"--profile", "browse"` for the 22 tools for using websites.
- **See the browser.** `OPENBASE_LOCAL_HEADED=true` in `env` shows the window
  ([local mode](../local-mode.md#headless-headed-or-off-screen)).
- **A team server instead.** Point the entry at a shared server with
  `openbase connect --print generic --transport http` and a project key; see
  [Run OpenBase for a team](self-hosting.md).

## Benefits

- Sessions and logins stay on your machine; nothing goes to a hosted
  browser vendor.
- Parallel threads never share a tab, a cookie or a login.
- `handoff` gives you the browser when a site needs a person, then the
  agent carries on.
