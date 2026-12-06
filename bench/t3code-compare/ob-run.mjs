// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { writeFileSync } from "node:fs";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";

const mode = process.argv[2] || "default"; // default | interactive | compact
const BASE = "http://localhost:4173";
const t = new StdioClientTransport({
  command: process.env.OPENBASE_BIN || "openbase",
  args: ["mcp", "--profile", "browse"],
  env: { ...process.env, ...(process.env.CHROME ? { OPENBASE_CHROME: process.env.CHROME } : {}) },
});
const c = new Client({ name: "bench", version: "1" });
await c.connect(t);
const out = [];
const text = (r) => r.content.map((x) => x.text ?? "").join("\n");
async function call(step, name, args) {
  const t0 = performance.now();
  const r = await c.callTool({ name, arguments: args });
  const ms = performance.now() - t0;
  const s = text(r);
  out.push({ step, tool: name, ms, text: s, isError: !!r.isError });
  if (r.isError) throw new Error(step + ": " + s);
  return s;
}
let last = "";
const snapArgs =
  mode === "interactive" ? { interactive: true } : mode === "compact" ? { compact: true } : {};
const snap = async (step) => (last = await call(step, "snapshot", snapArgs));
const ref = (label) => {
  const esc = label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const m = new RegExp(`(?:"${esc}"[^\\n]*?\\[?ref=(e\\d+)|\\[(e\\d+)\\][^\\n]*?${esc})`).exec(
    last,
  );
  if (!m) throw new Error("no ref for " + label + "\n" + last.slice(0, 4000));
  return m[1] || m[2];
};
// warm-up: start the browser outside the timed run (T3's pane is already open too)
await c.callTool({ name: "navigate", arguments: { url: BASE + "/p/warm" } });
await call("open", "navigate", { url: BASE + "/" });
await snap("snapshot listing");
await call("click product", "click", { ref: ref("View Trail Runner 3") });
await snap("snapshot product");
await call("click buy", "click", { ref: ref("Buy now") });
await snap("snapshot checkout");
await call("fill form", "fill", {
  fields: [
    { ref: ref("Full name"), value: "Ada Lovelace" },
    { ref: ref("Email"), value: "ada@example.com" },
    { ref: ref("Address"), value: "12 Analytical Way" },
    { ref: ref("City"), value: "London" },
  ],
});
await call("select country", "select_option", { ref: ref("Country"), values: ["United Kingdom"] });
await call("express", "click", { ref: ref("Express ($12)") });
await call("terms", "click", { ref: ref("I accept the terms") });
const done = await call("place order", "click", { ref: ref("Place order") });
// openbase's click result already reports the new page; a careful agent still reads it
const fin = await call("read result", "extract", {});
const ok = /NP-48213/.test(fin) && /exp/.test(fin) && /United Kingdom/.test(fin);
writeFileSync(
  `${process.env.OUT || "results"}/ob-run-${mode}.json`,
  JSON.stringify({ ok, out }, null, 1),
);
console.log(mode, "ok", ok, out.map((o) => `${o.step} ${o.ms.toFixed(0)}ms`).join(" | "));
await c.close();
