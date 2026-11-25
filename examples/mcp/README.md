# MCP

OpenBase serves MCP at `/mcp` (Streamable HTTP, bearer API key) and through
`openbase mcp`, a stdio bridge. Full tool list: [docs/mcp.md](../../docs/mcp.md).

| File | Client | Where it goes |
|---|---|---|
| `.mcp.json` | Claude Code | the root of your project (`${OPENBASE_API_KEY}` is read from the environment) |
| `cursor-mcp.json` | Cursor | `.cursor/mcp.json` in your project, or `~/.cursor/mcp.json` |
| `stdio-mcp.json` | any client that launches commands | its MCP config; `openbase mcp` uses the key `openbase up` saved |

Change `http://localhost:8080` if your server runs elsewhere.

Claude Code can also add it from the command line:

```sh
claude mcp add --transport http openbase http://localhost:8080/mcp --header "Authorization: Bearer $OPENBASE_API_KEY"
```

`../node/mcp.ts` loads these three files and drives a session through each,
which is how CI checks them.
