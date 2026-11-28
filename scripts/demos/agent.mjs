// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// agent.mjs: the hero clip's "agent". A scripted Playwright flow (no model)
// that uses OpenBase exactly as Browserbase code does: the Browserbase SDK
// creates a session, Playwright drives it over CDP, the SDK releases it.
import { writeFileSync } from "node:fs";
import Browserbase from "@browserbasehq/sdk";
import { chromium } from "playwright-core";
import { env, say, sleep, style } from "./lib.mjs";

const e = env();
const t0 = Date.now();
const step = (s) => say(`${style.dim("→")} ${s}`);
const info = (s, pause = 600) => say(`  ${style.dim(s)}`, pause);

const bb = new Browserbase({ apiKey: e.OPENBASE_API_KEY, baseURL: e.OPENBASE_URL });
await step("bb.sessions.create()");
const session = await bb.sessions.create({
  browserSettings: { recordSession: true, viewport: { width: 1280, height: 800 } },
});
await info(`session ${session.id.slice(0, 8)}  ${session.status}`, 300);
if (process.env.DEMOS_SESSION_FILE) writeFileSync(process.env.DEMOS_SESSION_FILE, session.id);

await step("chromium.connectOverCDP(session.connectUrl)");
const browser = await chromium.connectOverCDP(session.connectUrl);
const page = browser.contexts()[0].pages()[0];
await info("connected", 2200);

await step("goto books.toscrape.com");
await page.goto("https://books.toscrape.com/", { waitUntil: "domcontentloaded" });
await info(await page.title(), 2200);

await step('click category "Mystery"');
await page.getByRole("link", { name: "Mystery", exact: true }).click();
await page.waitForURL(/mystery/);
await info(`${await page.locator("form.form-horizontal strong").first().textContent()} results`, 1500);

await step("read the first five books");
const books = await page.locator("article.product_pod").evaluateAll((els) =>
  els.slice(0, 5).map((el) => ({ title: el.querySelector("h3 a").getAttribute("title"), price: el.querySelector(".price_color").textContent })),
);
for (const b of books) await info(`${b.price.padEnd(7)} ${b.title.slice(0, 34)}`, 250);
await sleep(900);

const cheapest = books.reduce((a, b) => (Number(a.price.slice(1)) <= Number(b.price.slice(1)) ? a : b));
await step(`open the cheapest: "${cheapest.title.slice(0, 30)}"`);
await page.getByRole("link", { name: cheapest.title, exact: true }).first().click();
await page.waitForLoadState("domcontentloaded");
await page.mouse.wheel(0, 260);
const stock = (await page.locator(".product_main .availability").textContent()).trim();
await info(stock, 2600);

await step("bb.sessions.update(REQUEST_RELEASE)");
await browser.close();
await bb.sessions.update(session.id, { status: "REQUEST_RELEASE" });
await say(`${style.green("done")} in ${((Date.now() - t0) / 1000).toFixed(1)} s`);
if (process.env.DEMOS_DONE_FILE) writeFileSync(process.env.DEMOS_DONE_FILE, "done");
