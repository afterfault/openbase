// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { Tool } from "effect/ai";
import { PreviewToolkit } from "./src/mcp/toolkits/preview/tools.ts";
import { PreviewControlsToolkit } from "./src/mcp/toolkits/previewControls/tools.ts";

const tools = [
  ...Object.values(PreviewToolkit.tools),
  ...Object.values(PreviewControlsToolkit.tools),
];
const list = tools.map((t: any) => ({
  name: t.name,
  title: undefined,
  description: t.description,
  inputSchema: Tool.getJsonSchema(t),
}));
await (await import("node:fs")).writeFileSync(
  `${process.env.OUT}/t3-tools.json`,
  JSON.stringify({ tools: list }),
);
console.log(list.length, JSON.stringify({ tools: list }).length);
