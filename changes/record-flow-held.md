### MCP record_flow in safe-action sessions

- When a step gets its page load held, `record_flow` reports the hold at once,
  so the agent can still decide it before the hold times out. The video of the
  flow up to the hold is saved after the call returns, and the next call to the
  session gives its links.
- A page load held just after a step finished, or after the last step, also
  stops the flow with "recorded N of M steps: step K (...) got a page load
  held" instead of the recording waiting on the frozen page.
- A failed MCP tool call always says something: an error with no text reads
  "the call failed without saying why" rather than an empty message.
