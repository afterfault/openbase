### MCP sessions that start and heal themselves

- A page tool called with no session open starts one with the
  `session_create` defaults, instead of failing with "no current session".
- When the current session's browser crashes, runs out of memory or times out,
  the next page call starts a session in its place with the same context and
  viewport, reopens its tabs, and says what happened. Released sessions and
  sessions named by `sessionId` are never replaced.
- `session_create` waits up to 60 seconds for a free slot when the server or
  project is at capacity, instead of answering `429` at once.
- `drag` is refused while a person holds control of the browser, like the
  other tools that act on the page.
