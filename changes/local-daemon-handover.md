### Local mode

- After an upgrade, a newer `openbase` no longer refuses local sessions while
  MCP clients hold a browser daemon an older one started. Clients and the
  daemon now exchange a protocol version when they connect; a newer client
  asks an older daemon to hand over, and the daemon takes no new session and
  exits when its last one ends. The newer client waits up to 15 seconds,
  then starts its own daemon, or fails naming the clients that still hold
  sessions. Two daemons never run a browser on the same profile at once.
- A daemon from v0.3.3 or earlier cannot hand over: the message now names
  what to restart (the apps running `openbase mcp` with the older
  `openbase`) instead of only "end it".
- `openbase browser status` shows the daemon's version and protocol and
  lists its clients by name, with the profiles they hold sessions on.
- New: `openbase browser stop` ends the daemon on request.
