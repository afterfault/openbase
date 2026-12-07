### Local mode

- MCP agents can keep their logins. `OPENBASE_LOCAL_LOGIN=<name>` (written by `openbase connect <client> --local --login <name>`) or `session_create login: "<name>"` starts the session signed in with that saved login and writes back what changes after each driving action and when the session ends, so a login outlasts the connection that made it. Each connection still has its own tabs. `handoff login: "<name>"` saves what the person hands back, and `openbase_status` names the session's login.
- Saved logins merge localStorage per key, as they do cookies, and serialise writes with a lock file, so two `openbase mcp` processes or `openbase b` sessions that sign in at once both keep what they added.
