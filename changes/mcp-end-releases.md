### MCP sessions

- When an MCP client ends its session (HTTP `DELETE /mcp`, which `openbase mcp`
  sends when the agent exits) or the session idles out, the browser sessions it
  created with `session_create` are released instead of holding a slot until
  their idle timeout. Sessions it only chose with `session_use` keep running.
