### Local mode

- `live_view` works in local mode. It returns a watch-only link on `127.0.0.1` that streams the session's active tab while a page is open on it, follows the agent between tabs and across a browser restart, and lasts until the MCP connection ends. It needs the random token in its path and answers only to its own address. A person takes over with `handoff`, as before.
