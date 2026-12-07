// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { writeFileSync } from "node:fs";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";

const profile = process.argv[2] || "full";
const t = new StdioClientTransport({
  command: process.env.OPENBASE_BIN || "openbase",
  args: ["mcp", "--profile", profile],
  env: { ...process.env, ...(process.env.CHROME ? { OPENBASE_CHROME: process.env.CHROME } : {}) },
});
const c = new Client({ name: "bench", version: "1" });
await c.connect(t);
const { tools } = await c.listTools();
writeFileSync(
  `${process.env.OUT || "results"}/ob-tools-${profile}.json`,
  JSON.stringify({ tools }),
);
console.log(profile, tools.length, tools.map((x) => x.name).join(","));
for (const n of ["snapshot", "fill", "click", "select_option", "navigate"])
  console.log(
    n,
    JSON.stringify(
      tools.find((x) => x.name === n)?.inputSchema?.properties &&
        Object.keys(tools.find((x) => x.name === n).inputSchema.properties),
    ),
  );
await c.close();
