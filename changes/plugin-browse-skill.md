### Claude Code plugin

- New `browse` skill (`/openbase:browse`): QA passes, design reviews and dev-server checks with `openbase b` shell commands on the local browser, with no MCP tool schemas in context. It covers the command loop (goto, snapshot refs, act, verify), screenshots saved to files and read back, console and failed-request checks, responsive sets, sign-ins through `handoff` and `--profile`, per-session isolation, and `stop` when done. docs/claude-code.md explains when to use it instead of the MCP tools and maps a browse CLI's commands to `openbase b`.
