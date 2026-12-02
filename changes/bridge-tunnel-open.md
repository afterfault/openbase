### MCP

- `tunnel_open port=<port>`: an agent behind the stdio bridge (`openbase mcp`, which the Claude Code plugin and `openbase connect` use) opens a tunnel to a dev server on its own machine and attaches it to its session in one call. It needs no shell, no CLI and no API key in its environment, and says plainly when nothing listens on the port. The server's instructions, `navigate` and the Claude Code skills now point agents to it.
