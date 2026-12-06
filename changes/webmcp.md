### MCP

- New tools `site_tools` and `site_tool_call`: when a page declares tools through WebMCP (`document.modelContext`), agents can list them, with their input schemas, and call them instead of clicking through the page. `navigate` says when a page offers tools. Everything the page writes about its tools is capped and labelled page-provided. Requests a tool makes go through safe-action holds like a click's. See [docs/webmcp.md](docs/webmcp.md).
- New setting `OPENBASE_BROWSER_WEBMCP` (default `false`) runs non-stealth sessions, and local-mode browsers, with Chromium's WebMCP feature, so every page can declare tools; without it only sites in Chrome's WebMCP origin trial can.
