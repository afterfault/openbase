// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Writes T3 Code's browser tools (preview_* and the preview controls) as its
// MCP server lists them, for the tool list tokens. Runs in apps/server.
import { writeFileSync } from "node:fs";
import { Tool } from "effect/ai";
import { PreviewToolkit } from "./src/mcp/toolkits/preview/tools.ts";
import { PreviewControlsToolkit } from "./src/mcp/toolkits/previewControls/tools.ts";

const tools = [
  ...Object.values(PreviewToolkit.tools),
  ...Object.values(PreviewControlsToolkit.tools),
];
const list = tools.map((t: any) => ({
  name: t.name,
  description: t.description,
  inputSchema: Tool.getJsonSchema(t),
}));
writeFileSync(process.env.OUT!, JSON.stringify(list));
