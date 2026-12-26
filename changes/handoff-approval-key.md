### Security

- A handoff or sign-in link that an MCP tool made could approve the agent's own
  held actions even where `safeActions.mcpApprove` was off, because the agent
  gets the link too. Approving from such a link now needs a project API key,
  and so does approving with the session's signing key in projects with
  `evaluate` on. Rejecting, watching, typing and Done work as before, and links
  made over the REST API do not change.
