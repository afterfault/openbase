### MCP: live view in the conversation

- Clients that draw MCP Apps views (`io.modelcontextprotocol/ui`) show the
  session's screen inside the conversation: `session_create`, `session_use`
  and `live_view` show one session live, and the new `live_wall` tool shows
  every running session of the project. Other clients are unchanged.
- From the view a person can take control and give it back (the agent's
  driving tools return `human_in_control` meanwhile), click and type into the
  page, point at elements (listed by `annotations`), and write to the agent.
  Held actions are still decided in the dashboard.
- Works for server sessions and for local mode, where `wait_for_human`,
  `control_state` and `annotations` now work without a server.
- `OPENBASE_MCP_APPS=off` turns the views off.
