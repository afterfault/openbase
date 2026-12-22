### Local mode: local files

- **Security:** in local mode the MCP tools `navigate`, `tabs` and `handoff`
  no longer open local files (`file:` URLs, `view-source:file:` and Windows
  paths). A page that steered the agent could have it read any file the person
  running it can, saved logins included. To open pages from disk, serve the
  folder over `http://localhost`, or set `OPENBASE_LOCAL_FILES=true` in the
  MCP server's env. `openbase b` is unchanged.
