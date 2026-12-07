### MCP Registry

- OpenBase is listed in the official MCP Registry as `io.github.afterfault/openbase`, installed from npm as `@afterfault/openbase` and run with `openbase mcp` over stdio. The npm package carries the matching `mcpName`, `scripts/release-version.sh` keeps `server.json` on the release version, and the `MCP Registry` workflow publishes it (run it from the release tag once the npm wrapper is out).
