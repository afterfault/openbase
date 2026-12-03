### Local mode

- `openbase mcp` drives a Chrome (or Edge) on your own machine by default: no Docker, server or network needed, `localhost` reachable directly, and `initialize` answers at once. See [docs/local-mode.md](../docs/local-mode.md).
- `OPENBASE_MODE=auto|local|remote` chooses where tools run. In `auto`, a configured server still serves the server-only tools, page tools fall back to the local browser when the server does not answer, and a Linux box with no display and a server on loopback keeps using that server.
- Every result ends with the mode that served it and carries `_meta.openbase.mode`; `openbase_status` reports both modes and why.
- Many `openbase mcp` processes share one browser through a per-user daemon, each in its own browser context, so one agent never sees or closes another's tabs.
- New commands: `openbase browser install` (Chrome for Testing into `~/.openbase/browsers`) and `openbase browser status`. New settings: `OPENBASE_CHROME`, `OPENBASE_LOCAL_HEADED`, `OPENBASE_LOCAL_PROFILE`, `OPENBASE_LOCAL_DIR`.
