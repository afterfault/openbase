### MCP

- `openbase mcp` no longer exits when the OpenBase server is unreachable or its settings are missing, which MCP clients showed only as "connection closed". It starts within seconds and lists `openbase_status`, which says what is wrong (nothing answers at the URL, a refused key, no key at all) and how to fix it, then retries by itself and lists the browser tools once the server answers. The missing-key error now explains that MCP clients pass the key in the server's settings, which a shell run does not have.
