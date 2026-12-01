### Session start

- A session whose browser misses its start time, never answers its health
  check, or exits while starting gets a fresh sandbox instead of failing
  (`OPENBASE_SESSION_START_ATTEMPTS`, default 2). With the Docker runtime the
  start timeout grows with the host's load, up to
  `OPENBASE_SESSION_START_TIMEOUT_MAX` (default 4 × the start timeout).
- MCP `session_create` tries once more when the browser did not start, and
  then says how many creates it made and what to do next.
- A stack from `openbase up` keeps two browsers ready in a warm pool
  (`OPENBASE_WARM_POOL_SIZE=2` in its `.env`).
- MCP `tools/list` leaves out `evaluate` while the project has it off, and
  connected clients (the `openbase mcp` bridge included) are told to list
  their tools again when the setting changes.
