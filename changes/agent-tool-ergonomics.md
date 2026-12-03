### MCP

- `navigate` with no session, or after the current session was released, starts a session with the defaults and its result begins `Started session <id> ...`. Other page tools with no session say that `navigate` or `session_create` starts one.
- `session_create timeoutSeconds` and `session_extend seconds` outside 60 to 21600 are clamped, and the result says which value was used, instead of failing.
- `navigate` failing with `net::ERR_TUNNEL_CONNECTION_FAILED` names the home exit the session uses (and whether it is paused) and how to go on. `egress.exit: "none"` creates a session without a home exit, also over the bridge's `--exit` default; no exit can be named `none`.
- `select_option` also works on a `<label>` of a `<select>`, on a wrapper holding one `<select>`, and on a wrapper holding one combobox (ng-select, react-select).
- `screenshot` of one element leaves out fixed and sticky elements drawn over it (a sticky header, a floating button), and shows them again right after.
