# OpenBase plugin for Claude Code

Gives Claude Code a real browser through OpenBase, and the habits to use it.
Full guide: [docs/claude-code.md](../../docs/claude-code.md).

- **MCP server**: runs `openbase mcp`, the stdio bridge to your OpenBase
  server (tools: [docs/mcp.md](../../docs/mcp.md)).
- **Skills**: `verify-ui-change`, `test-user-flow`, `login-with-handoff`,
  `prove-it-for-a-pr`, `check-page-responsive`, `debug-in-browser`,
  `signup-with-inbox`, the general `browser-sessions` skill, and `browse`,
  which drives the local browser with `openbase b` shell commands and no MCP
  tools ([skills/](skills/)).
- **Agent**: `browser-tester` runs a check in its own context and returns
  PASS or FAIL with evidence links ([agents/](agents/)).
- **Hooks and pane** ([hooks/register.tsx](hooks/register.tsx)):
  - one line of context at session start when OpenBase is reachable;
  - one reminder per turn to check frontend edits in a browser;
  - an opt-in check that stops a turn ending with unchecked frontend edits
    (`requireBrowserCheck`);
  - `/openbase view`: a live pane of the current session with Take control,
    Give back and Open in browser;
  - a status line, and screenshots drawn under the tool call.

## Install

You need the `openbase` CLI on your PATH and a running server
(`openbase up`; see [docs/agents/SETUP.md](../../docs/agents/SETUP.md)).

```text
/plugin marketplace add afterfault/openbase
/plugin install openbase@openbase
/reload-plugins
```

A git URL or the path of a clone works in place of `afterfault/openbase`.
For a server other than the one `openbase up` saved, set `server_url` and
`api_key` in the plugin's options (`/plugin`), or export `OPENBASE_URL` and
`OPENBASE_API_KEY` in your shell, which take precedence.

If you already added OpenBase with `openbase connect claude-code`, remove
that entry (`openbase connect claude-code --remove`), so the tools are not
listed twice.

## Develop

```sh
claude plugin validate .
claude plugin test .              # tests/*.test.ts(x)
claude plugin eval . --runs 3     # evals/: do the skills fire on the right prompts?
claude --plugin-dir .             # a session with this working copy loaded
```
