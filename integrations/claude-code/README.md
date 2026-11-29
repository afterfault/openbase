# OpenBase plugin for Claude Code

This plugin connects Claude Code to OpenBase and teaches it how to use it:

- **MCP server**: runs `openbase mcp`, the stdio bridge to your OpenBase
  server, so Claude Code gets the browser tools (`session_create`,
  `navigate`, `snapshot`, `click`, `check_page`, `handoff` and the rest;
  see [docs/mcp.md](../../docs/mcp.md)).
- **Skill** (`openbase`): when to open a session, reuse a saved login, fork,
  verify a change, hold state-changing actions, hand off to a person, read
  console and network, and close sessions. Source:
  [skills/openbase/SKILL.md](skills/openbase/SKILL.md).

## Install

You need the `openbase` CLI on your PATH and a running server
(`openbase up`; see [docs/agents/SETUP.md](../../docs/agents/SETUP.md)).

From GitHub:

```sh
claude plugin marketplace add afterfault/openbase
claude plugin install openbase@openbase
```

From a git URL or a local clone, pass that instead of `afterfault/openbase`:

```sh
claude plugin marketplace add https://github.com/afterfault/openbase.git
claude plugin marketplace add ./openbase      # the root of a clone
```

Then start a new Claude Code session (or run `/reload-plugins`). `/mcp`
lists the `openbase` server and its tools.

## Which server it talks to

`openbase mcp` reads the key that `openbase up` saved on this machine and
talks to that server. For another server, set `OPENBASE_URL` and
`OPENBASE_API_KEY` in the environment Claude Code starts in; the bridge uses
them instead.

If you already added OpenBase with `openbase connect claude-code`, remove
that entry (`openbase connect claude-code --remove`) or keep only one of the
two, so the tools are not listed twice.

## Uninstall

```sh
claude plugin uninstall openbase@openbase
```
