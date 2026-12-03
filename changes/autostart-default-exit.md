### MCP

- Sessions the MCP server starts by itself (`navigate` with no session open, or a replacement for one that ended) now use the home exit set with `openbase mcp --exit` or `OPENBASE_EXIT`. Before, only `session_create` used it, so an agent that just navigated browsed from the server's own address. HTTP clients can send the exit in the `X-OpenBase-Exit` header.
