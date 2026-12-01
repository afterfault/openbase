---
type: regex
target: trace
# A tool_use block that calls an OpenBase tool. The bare tool name also
# appears in the trace's list of available tools, so match the call.
pattern: '"name"\s*:\s*"mcp__plugin_openbase_openbase__'
match: not_contains
---
