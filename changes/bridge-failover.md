### MCP

- When the OpenBase server, or the tunnel or VPN in front of it, stops answering, `openbase mcp` in remote mode tries it again for about 10 seconds, then serves the page and session tools on this machine's browser under the same names, says so once in the next result and reopens the page the agent was on. It goes back to the server at the next `session_create` that finds it answering. `OPENBASE_FALLBACK=off` turns this off.
- A `navigate` that fails because the bridge's home exit is unreachable runs on this machine's browser the same way.
- The bridge no longer sends a call twice after a dropped connection unless the call never reached the server or only reads: an action that may have run is reported with an unknown outcome instead of being repeated.
- A panic while serving a call becomes that call's error instead of ending `openbase mcp`, and each run logs to `~/.openbase/logs`, including the stack of a crash.
- A page call that names an ended session, or an id the project has no session for, gets a new session (with the old one's context and tabs when it failed or timed out and was this connection's) instead of an error; later calls naming the old id reach the new session.
- Tools accept the argument names agents commonly guess, such as `x`/`y` for `scroll`'s `dx`/`dy`, `href` for `navigate`'s `url` and `session_id` for `sessionId`; the documented schemas are unchanged.
