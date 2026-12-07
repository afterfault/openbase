// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// compare.mjs measures what a browser MCP server costs an agent: the tokens
// its tool list adds to every turn, the tokens and calls one task takes, and
// how long each click and fill takes. It drives OpenBase (openbase mcp, local
// mode), Playwright MCP and Chrome DevTools MCP through the same task on the
// local fixture site (fixture.mjs), the way an agent would: read the page,
// act by ref, and take a snapshot only when the last result does not show
// the element it needs next. Tokens are counted with o200k_base.
//
//   cd bench/mcp && npm install
//   node compare.mjs [--runs 5] [--verbose] [--servers openbase,playwright,devtools] [--openbase /path/to/openbase] [--json out.json]
//
// OPENBASE_CHROME, or --chrome, picks the browser binary for all three.
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { performance } from "node:perf_hooks";
import { parseArgs } from "node:util";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";
import { encode } from "gpt-tokenizer/encoding/o200k_base";
import { start } from "./fixture.mjs";

const { values: opt } = parseArgs({
  options: {
    runs: { type: "string", default: "5" },
    servers: { type: "string", default: "openbase,playwright,devtools" },
    openbase: { type: "string", default: "openbase" },
    "openbase-args": { type: "string", default: "" },
    label: { type: "string", default: "" },
    chrome: { type: "string", default: process.env.OPENBASE_CHROME || "" },
    json: { type: "string", default: "" },
    verbose: { type: "boolean", default: false },
  },
});
const tokens = (s) => encode(s).length;
const chrome = opt.chrome;
const bin = (name) => new URL(`./node_modules/.bin/${name}`, import.meta.url).pathname;
const root = process.getuid?.() === 0;

// Each server: how to start it and how its tools are named and called.
const servers = {
  openbase: {
    command: opt.openbase,
    args: ["mcp", ...opt["openbase-args"].split(" ").filter(Boolean)],
    env: {
      OPENBASE_MODE: "local",
      OPENBASE_LOCAL_DISPLAY: "headless",
      ...(chrome ? { OPENBASE_CHROME: chrome } : {}),
    },
    navigate: (url) => ["navigate", { url }],
    snapshot: () => ["snapshot", {}],
    fill: (ref, value) => ["fill", { ref, value }],
    click: (ref) => ["click", { ref }],
    ref: /\[(?:ref=)?(e\d+)\]/,
    // A change report leaves out elements that were only re-rendered:
    // their old refs still find them.
    stableRefs: true,
  },
  playwright: {
    command: bin("playwright-mcp"),
    args: [
      "--headless",
      "--output-dir",
      mkdtempSync(join(tmpdir(), "pw-mcp-")),
      "--isolated",
      ...(root ? ["--no-sandbox"] : []),
      ...(chrome ? ["--executable-path", chrome] : []),
    ],
    navigate: (url) => ["browser_navigate", { url }],
    snapshot: () => ["browser_snapshot", {}],
    fill: (target, text) => ["browser_type", { target, text }],
    click: (target) => ["browser_click", { target }],
    ref: /\[ref=((?:f\d+)?e\d+)\]/,
  },
  devtools: {
    command: bin("chrome-devtools-mcp"),
    args: [
      "--headless",
      "--isolated",
      "--no-page-id-routing",
      "--no-usage-statistics",
      "--no-performance-crux",
      ...(root ? ["--chrome-arg=--no-sandbox"] : []),
      ...(chrome ? ["--executablePath", chrome] : []),
    ],
    navigate: (url) => ["navigate_page", { type: "url", url }],
    snapshot: () => ["take_snapshot", {}],
    fill: (uid, value) => ["fill", { uid, value }],
    click: (uid) => ["click", { uid }],
    ref: /uid=(\S+)/,
  },
};

const textOf = (res) =>
  (res.content || []).map((c) => (c.type === "text" ? c.text : `[${c.type}]`)).join("\n");

// findRef finds the ref of the element with this role and name in text.
function findRef(s, text, role, name) {
  for (const line of text.split("\n")) {
    if (line.includes(role) && line.includes(name)) {
      const m = line.match(s.ref);
      if (m) return m[1];
    }
  }
  return "";
}

async function connect(s) {
  const t = new StdioClientTransport({
    command: s.command,
    args: s.args,
    env: { ...process.env, ...s.env },
    stderr: "ignore",
  });
  const c = new Client({ name: "openbase-mcp-bench", version: "1" });
  await c.connect(t);
  return c;
}

async function toolList(name) {
  const c = await connect(servers[name]);
  const { tools } = await c.listTools();
  const listed = tools.map((t) =>
    JSON.stringify({ name: t.name, description: t.description, inputSchema: t.inputSchema }),
  );
  const instructions = c.getInstructions() || "";
  await c.close();
  return {
    tools: tools.length,
    toolTokens: tokens(listed.join("\n")),
    instructionTokens: tokens(instructions),
    names: tools.map((t) => t.name),
  };
}

// task runs the shop task once and returns its calls, tokens and timings.
async function task(name, origin) {
  const s = servers[name];
  const c = await connect(s);
  const calls = [];
  let last = "";
  let unclocked = 0;
  // The agent remembers what earlier results showed: refs of the current
  // document (since doc), and of the part a step re-rendered (since fresh).
  const seen = [];
  let doc = 0;
  let fresh = 0;
  const newDocument = () => {
    doc = fresh = seen.length - 1;
  };
  const rerendered = () => {
    fresh = seen.length - 1;
  };
  const call = async (kind, [tool, args], { count = true } = {}) => {
    const t0 = performance.now();
    const res = await c.callTool({ name: tool, arguments: args });
    const ms = performance.now() - t0;
    const text = textOf(res);
    if (res.isError) throw new Error(`${tool}: ${text.slice(0, 300)}`);
    if (!count) {
      unclocked += ms;
      return text;
    }
    calls.push({ kind, tool, ms, tokens: tokens(text) + tokens(JSON.stringify(args)) });
    if (opt.verbose)
      console.error(`--- ${tool} ${JSON.stringify(args)} (${Math.round(ms)} ms)\n${text}`);
    last = text;
    seen.push(text);
    return text;
  };
  // ref returns the element's ref from what the agent has seen, newest
  // first, else from a new snapshot. A re-rendered element needs a ref
  // seen since the re-render.
  const recall = (role, label, from) => {
    for (let i = seen.length - 1; i >= from; i--) {
      const r = findRef(s, seen[i], role, label);
      if (r) return r;
    }
    return "";
  };
  const ref = async (role, label, { rerender = false } = {}) => {
    let r = recall(role, label, rerender && !s.stableRefs ? fresh : doc);
    if (!r) {
      await call("snapshot", s.snapshot());
      r = findRef(s, last, role, label);
    }
    if (!r) throw new Error(`${name}: no ref for ${role} "${label}" in:\n${last.slice(0, 1500)}`);
    return r;
  };
  // see reports whether text shows in the last result, else in a snapshot.
  const see = async (want) => {
    if (last.includes(want)) return true;
    await call("snapshot", s.snapshot());
    return last.includes(want);
  };
  const t0 = performance.now();
  await call("navigate", s.navigate(`${origin}/shop.html`));
  newDocument();
  await call("fill", s.fill(await ref("searchbox", "Search products"), "desk"));
  await call("click", s.click(await ref("button", "Search")));
  rerendered();
  const searched = await see("2 results for desk");
  await call("click", s.click(await ref("button", "Add Desk lamp to cart", { rerender: true })));
  // Checked outside the task (not counted): the click reached the new button.
  const added = (await call("check", s.snapshot(), { count: false })).includes("Added Desk lamp");
  await call("click", s.click(await ref("link", "Sign in")));
  newDocument();
  await call("fill", s.fill(await ref("textbox", "Email"), "ada@example.com"));
  await call("fill", s.fill(await ref("textbox", "Password"), "correct horse"));
  await call("click", s.click(await ref("button", "Sign in")));
  newDocument();
  const signedIn = await see("Welcome, ada@example.com");
  const wall = performance.now() - t0 - unclocked;
  await c.close();
  return { ok: searched && added && signedIn, calls, wall };
}

const median = (xs) => {
  const s = [...xs].sort((a, b) => a - b);
  return s.length
    ? s.length % 2
      ? s[(s.length - 1) / 2]
      : (s[s.length / 2 - 1] + s[s.length / 2]) / 2
    : 0;
};

const f = await start();
const out = { label: opt.label, at: new Date().toISOString(), results: {} };
try {
  for (const name of opt.servers.split(",")) {
    const list = await toolList(name);
    const runs = [];
    for (let i = 0; i < Number(opt.runs); i++) runs.push(await task(name, f.origin));
    const acts = runs.flatMap((r) =>
      r.calls.filter((c) => c.kind === "fill" || c.kind === "click"),
    );
    const r = {
      ...list,
      passed: runs.filter((r) => r.ok).length,
      runs: runs.length,
      taskCalls: median(runs.map((r) => r.calls.length)),
      snapshots: median(runs.map((r) => r.calls.filter((c) => c.kind === "snapshot").length)),
      taskTokens: median(runs.map((r) => r.calls.reduce((n, c) => n + c.tokens, 0))),
      actionMs: Math.round(median(acts.map((c) => c.ms))),
      fillMs: Math.round(median(acts.filter((c) => c.kind === "fill").map((c) => c.ms))),
      clickMs: Math.round(median(acts.filter((c) => c.kind === "click").map((c) => c.ms))),
      taskMs: Math.round(median(runs.map((r) => r.wall))),
      perCall: runs[0].calls.map((c) => ({
        tool: c.tool,
        kind: c.kind,
        tokens: c.tokens,
        ms: Math.round(c.ms),
      })),
    };
    out.results[name] = r;
    console.error(`${name}: done`);
  }
} finally {
  f.close();
}

console.log(
  `\n${opt.label ? `${opt.label}\n` : ""}| Server | Tools | Tool list tokens | Task tokens | Calls (snapshots) | Click ms | Fill ms | Task ms | Passed |`,
);
console.log("|---|---|---|---|---|---|---|---|---|");
for (const [name, r] of Object.entries(out.results)) {
  console.log(
    `| ${name} | ${r.tools} | ${r.toolTokens} | ${r.taskTokens} | ${r.taskCalls} (${r.snapshots}) | ${r.clickMs} | ${r.fillMs} | ${r.taskMs} | ${r.passed}/${r.runs} |`,
  );
}
if (opt.json) {
  const fs = await import("node:fs");
  fs.writeFileSync(opt.json, `${JSON.stringify(out, null, 2)}\n`);
}
