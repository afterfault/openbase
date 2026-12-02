### MCP browse profile and query

- `?profile=browse` on the MCP URL (`openbase mcp --profile browse`,
  `OPENBASE_MCP_PROFILE`) lists 21 browsing tools instead of every tool,
  about half the size of the tool list on every turn, with instructions for
  browsing. Tools left out still answer a call by name.
- New `query` tool: the elements a selector matches as JSON (count, text,
  chosen attributes, and a selector for each match), read-only and without
  running page script; a password field's value is never returned.
