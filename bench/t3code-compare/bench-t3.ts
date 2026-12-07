// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { writeFileSync } from "node:fs";
// Drives T3 Code's own preview code path (ServerBrowserPage.ts) on the bench fixture and
// records each tool result as T3 would return it (JSON), with wall time per call.
import { chromium } from "playwright-core";
import * as SBP from "./src/preview/ServerBrowserPage.ts";

const BASE = "http://localhost:4173";
const out: { step: string; tool: string; ms: number; result: unknown }[] = [];
const browser = await chromium.launch({
  ...(process.env.CHROME ? { executablePath: process.env.CHROME } : {}),
  args: ["--disable-gpu"],
});
const ctx = await browser.newContext({
  viewport: { width: 1280, height: 800 },
  deviceScaleFactor: 2,
});
const page = await ctx.newPage();
const cdp = await ctx.newCDPSession(page);
const timeline: any[] = [];
const status = () => ({
  available: true,
  visible: true,
  tabId: "tab-1",
  url: page.url(),
  title: "",
  loading: false,
  control: { owner: "agent", ownedByCaller: true, generation: 1 },
  dialog: null,
  viewport: { width: 1280, height: 800 },
  toolIcon: { _tag: "website", pageUrl: page.url() },
});
const icon = () => ({ toolIcon: { _tag: "website", pageUrl: page.url() } });
async function step<T>(name: string, tool: string, fn: () => Promise<T>, shape: (r: T) => unknown) {
  const t = performance.now();
  const r = await fn();
  const ms = performance.now() - t;
  out.push({ step: name, tool, ms, result: shape(r) });
  return r;
}
let last = "";
const snap = (name: string) =>
  step(
    name,
    "preview_snapshot",
    () =>
      SBP.snapshotMetadata({
        page,
        cdp,
        renderScale: 2,
        consoleEntries: [],
        networkEntries: [],
        actionTimeline: timeline,
      } as any),
    (r: any) => {
      last = r.accessibilityTree;
      return { ...r, toolIcon: icon().toolIcon };
    },
  );
const ref = (re: RegExp) => {
  const m = re.exec(last);
  if (!m) throw new Error("no ref " + re + "\n" + last.slice(0, 3000));
  return `aria-ref=${m[1]}`;
};
const navTitle = async () => {
  const s = status() as any;
  s.title = await page.title();
  return s;
};

await step(
  "open",
  "preview_open",
  () => page.goto(BASE + "/"),
  () => null,
).then(async () => {
  out[out.length - 1].result = await navTitle();
});
await snap("snapshot listing");
await step(
  "click product",
  "preview_act",
  () => SBP.click(page, { locator: ref(/link "View Trail Runner 3" \[ref=(\S+?)\]/) } as any),
  icon,
);
await page.waitForLoadState();
await snap("snapshot product");
await step(
  "click buy",
  "preview_act",
  () => SBP.click(page, { locator: ref(/link "Buy now" \[ref=(\S+?)\]/) } as any),
  icon,
);
await page.waitForLoadState();
await snap("snapshot checkout");
const fields: [RegExp, string][] = [
  [/textbox "Full name" \[ref=(\S+?)\]/, "Ada Lovelace"],
  [/textbox "Email" \[ref=(\S+?)\]/, "ada@example.com"],
  [/textbox "Address" \[ref=(\S+?)\]/, "12 Analytical Way"],
  [/textbox "City" \[ref=(\S+?)\]/, "London"],
];
for (const [re, text] of fields)
  await step("type", "preview_act", () => SBP.type(page, { locator: ref(re), text } as any), icon);
await step(
  "select country",
  "preview_act",
  () =>
    SBP.select(page, {
      locator: ref(/combobox "Country" \[ref=(\S+?)\]/),
      values: ["United Kingdom"],
    } as any),
  (r) => ({ ...(r as any), ...icon() }),
);
await step(
  "express",
  "preview_act",
  () => SBP.click(page, { locator: ref(/radio "Express \(\$12\)" \[ref=(\S+?)\]/) } as any),
  icon,
);
await step(
  "terms",
  "preview_act",
  () => SBP.click(page, { locator: ref(/checkbox "I accept the terms" \[ref=(\S+?)\]/) } as any),
  icon,
);
await step(
  "place order",
  "preview_act",
  () => SBP.click(page, { locator: ref(/button "Place order" \[ref=(\S+?)\]/) } as any),
  icon,
);
await page.waitForURL(/done/);
await snap("snapshot done");
const ok =
  (out.at(-1)!.result as any).visibleText.includes("NP-48213") &&
  page.url().includes("ship=exp") &&
  page.url().includes("United+Kingdom");
writeFileSync(`${process.env.OUT}/t3-run.json`, JSON.stringify({ ok, out }, null, 1));
console.log("ok", ok, out.map((o) => `${o.step} ${o.ms.toFixed(0)}ms`).join(" | "));
await browser.close();
