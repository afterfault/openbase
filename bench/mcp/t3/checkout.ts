// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// T3 Code's arm of the checkout task (compare.mjs --tasks checkout). It runs
// inside a t3code checkout's apps/server (t3.sh copies it there) and calls
// the code behind T3 Code's preview_snapshot and preview_act tools for
// server-hosted tabs (src/preview/ServerBrowserPage.ts), with the same
// Chromium. Each result is written as the tool returns it (JSON). The
// timings leave out T3 Code's MCP transport and preview broker, so they are
// a lower bound. Like the other arms, it snapshots only when it has no ref
// for the next element; preview_act takes one field per call.
import { writeFileSync } from "node:fs";
import { chromium } from "playwright-core";
import * as SBP from "./src/preview/ServerBrowserPage.ts";

const origin = process.env.ORIGIN!;
const out: { tool: string; kind: string; args: unknown; ms: number; result: string }[] = [];
const browser = await chromium.launch({
  ...(process.env.CHROME ? { executablePath: process.env.CHROME } : {}),
  args: ["--disable-gpu", "--no-sandbox"],
});
const ctx = await browser.newContext({
  viewport: { width: 1280, height: 800 },
  deviceScaleFactor: 2,
});
const page = await ctx.newPage();
const cdp = await ctx.newCDPSession(page);
const icon = () => ({ toolIcon: { _tag: "website", pageUrl: page.url() } });
async function step<T>(
  tool: string,
  kind: string,
  args: unknown,
  fn: () => Promise<T>,
  shape: (r: T) => unknown,
) {
  const t = performance.now();
  const r = await fn();
  const ms = performance.now() - t;
  out.push({ tool, kind, args, ms, result: JSON.stringify(shape(r) ?? null) });
  return r;
}
let tree = "";
const snapshot = () =>
  step(
    "preview_snapshot",
    "snapshot",
    {},
    () =>
      SBP.snapshotMetadata({
        page,
        cdp,
        renderScale: 2,
        consoleEntries: [],
        networkEntries: [],
        actionTimeline: [],
      } as any),
    (r: any) => {
      tree = r.accessibilityTree;
      return { ...r, ...icon() };
    },
  );
const ref = (role: string, name: string) => {
  const esc = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const m = new RegExp(`${role} "${esc}"[^\\n]*?\\[ref=(\\S+?)\\]`).exec(tree);
  if (!m) throw new Error(`no ref for ${role} ${name}\n${tree.slice(0, 2000)}`);
  return `aria-ref=${m[1]}`;
};
// preview_act's arguments: the action and its target.
const act = (kind: string, args: Record<string, unknown>, fn: (a: any) => Promise<unknown>) =>
  step(
    "preview_act",
    kind,
    args,
    () => fn(args),
    () => icon(),
  );

await step(
  "preview_open",
  "navigate",
  { url: `${origin}/catalog` },
  () => page.goto(`${origin}/catalog`),
  () => ({ ...icon(), url: page.url() }),
);
await snapshot();
await act("click", { action: "click", locator: ref("link", "View Desk lamp") }, (a) =>
  SBP.click(page, a),
);
await page.waitForLoadState();
await snapshot();
await act("click", { action: "click", locator: ref("link", "Buy now") }, (a) => SBP.click(page, a));
await page.waitForLoadState();
await snapshot();
const text: [string, string][] = [
  ["Full name", "Ada Lovelace"],
  ["Email", "ada@example.com"],
  ["Address", "12 Analytical Way"],
  ["City", "London"],
];
for (const [name, value] of text)
  await act("fill", { action: "type", locator: ref("textbox", name), text: value }, (a) =>
    SBP.type(page, a),
  );
const sel = { action: "select", locator: ref("combobox", "Country"), values: ["United Kingdom"] };
await step(
  "preview_act",
  "fill",
  sel,
  () => SBP.select(page, sel as any),
  (r) => ({ ...(r as any), ...icon() }),
);
await act("click", { action: "click", locator: ref("radio", "Express ($12)") }, (a) =>
  SBP.click(page, a),
);
await act("click", { action: "click", locator: ref("checkbox", "I accept the terms") }, (a) =>
  SBP.click(page, a),
);
await act("click", { action: "click", locator: ref("button", "Place order") }, (a) =>
  SBP.click(page, a),
);
await page.waitForURL(/done/);
await snapshot();
const last = out.at(-1)!.result;
const ok =
  last.includes("Order HG-48213 confirmed") &&
  last.includes("Shipping: exp") &&
  last.includes("Country: United Kingdom");
writeFileSync(process.env.OUT!, JSON.stringify({ ok, out }));
await browser.close();
