// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Checks the MCP configs in ../mcp the way Claude Code and Cursor use them:
// Streamable HTTP at /mcp with a bearer key, and the stdio bridge (openbase mcp)
// that reads the URL and key saved by openbase up: it runs with no key or URL
// in its environment. Each opens a session, navigates and
// releases it. No model is involved.
//
//   eval "$(openbase up | grep '^  export')"
//   bun install && bun mcp.ts
import { readFileSync } from "node:fs";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";

const url = process.env.EXAMPLE_URL ?? "https://example.com";
const base = process.env.BROWSERBASE_BASE_URL ?? "http://localhost:8080";

// Fill in the variables the way the clients do: ${VAR} (Claude Code), ${env:VAR} (Cursor).
function config(file: string) {
  const text = readFileSync(new URL(file, import.meta.url), "utf8")
    .replaceAll("http://localhost:8080", base)
    .replace(/\$\{(?:env:)?(\w+)\}/g, (_, name) => process.env[name] ?? "");
  return JSON.parse(text).mcpServers.openbase;
}

async function check(name: string, transport: StdioClientTransport | StreamableHTTPClientTransport) {
  const client = new Client({ name: "openbase-example", version: "0.0.0" });
  await client.connect(transport);
  try {
    const { tools } = await client.listTools();
    // The stdio bridge lists the core profile, which leaves session_create
    // out (page tools start a session); it still answers by name below.
    for (const tool of ["navigate", "session_release"]) {
      if (!tools.some((t) => t.name === tool)) throw new Error(`${name}: tool ${tool} is missing`);
    }
    for (const [tool, args] of [["session_create", {}], ["navigate", { url }], ["session_release", {}]] as const) {
      const result = await client.callTool({ name: tool, arguments: args });
      if (result.isError) throw new Error(`${name}: ${tool} failed: ${JSON.stringify(result.content)}`);
    }
    console.log(`${name}: ${tools.length} tools, session_create, navigate and session_release ok`);
  } finally {
    await client.close();
  }
}

const http = config("../mcp/cursor-mcp.json");
await check("http (Cursor config)", new StreamableHTTPClientTransport(new URL(http.url), { requestInit: { headers: http.headers } }));
const claude = config("../mcp/.mcp.json");
await check("http (Claude Code config)", new StreamableHTTPClientTransport(new URL(claude.url), { requestInit: { headers: claude.headers } }));
const stdio = config("../mcp/stdio-mcp.json");
// The bridge must find the key openbase up saved (in OPENBASE_HOME), so no
// key or URL is passed to it.
const env = Object.fromEntries(Object.entries(process.env).filter(([name, value]) =>
  value !== undefined && !["OPENBASE_API_KEY", "OPENBASE_URL", "BROWSERBASE_API_KEY", "BROWSERBASE_BASE_URL"].includes(name))) as Record<string, string>;
await check("stdio bridge (saved key)", new StdioClientTransport({
  command: process.env.OPENBASE_BIN ?? stdio.command,
  args: stdio.args,
  env,
}));
