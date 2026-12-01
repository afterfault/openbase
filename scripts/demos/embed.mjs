// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// embed.mjs records examples/embed-ade end to end: the agent drives, a person
// takes control and gives it back, and an account is connected. Start the
// example first (SIGNIN_URL pointing at a sign-in page the session can reach),
// then:
//   EMBED_APP=http://localhost:5178 OUT=.demos-work/raw/embed node scripts/demos/embed.mjs
// The person's typing goes to the sign-in page's focused field: SIGNIN_USER,
// then Tab, SIGNIN_PASSWORD and Enter.
import { mkdirSync, readdirSync, renameSync } from "node:fs";
import { chromium } from "playwright-core";

const app = process.env.EMBED_APP ?? "http://localhost:5178";
const out = process.env.OUT ?? "/tmp/embed-raw";
const exe = process.env.DEMOS_CHROMIUM || chromium.executablePath();
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
mkdirSync(out, { recursive: true });

const browser = await chromium.launch({ executablePath: exe, chromiumSandbox: false });
const ctx = await browser.newContext({ viewport: { width: 1440, height: 860 }, deviceScaleFactor: 1, colorScheme: "light", recordVideo: { dir: out, size: { width: 1440, height: 860 } } });
const page = await ctx.newPage();
const log = (...a) => console.log(new Date().toISOString().slice(11, 19), ...a);
page.on("console", (m) => { if (m.type() === "error") log("page error:", m.text()); });
const chat = (text, timeout = 90000) => page.locator("#log .msg", { hasText: text }).first().waitFor({ timeout });
try {
  await page.goto(app);
  await sleep(1500);
  await page.click("#run");
  await page.locator("openbase-browser").waitFor({ timeout: 60000 });
  log("browser shown");
  await chat("snapshot:");
  log("agent read the page");
  await sleep(600);
  // A person takes control mid-run, before the agent's next click.
  const take = page.locator("openbase-browser").locator("button", { hasText: "Take control" });
  await take.click({ timeout: 30000 });
  log("took control");
  await chat("waiting until you give it back", 60000);
  log("agent waiting");
  // The person scrolls the page and clicks a link of their own.
  const stage = page.locator("openbase-browser").locator("img").first();
  const box = await stage.boundingBox();
  if (box) {
    await page.mouse.move(box.x + box.width * 0.5, box.y + box.height * 0.6, { steps: 12 });
    for (let i = 0; i < 4; i++) { await page.mouse.wheel(0, 220); await sleep(500); }
    await sleep(1500);
    for (let i = 0; i < 4; i++) { await page.mouse.wheel(0, -220); await sleep(400); }
  }
  await sleep(2500);
  await page.locator("openbase-browser").locator("button", { hasText: "Give back" }).click();
  log("gave back");
  await chat("Carrying on", 60000);
  await chat("Done.", 120000);
  log("agent done");
  await sleep(3500);
  // Connect an account.
  await page.click("#connect");
  await page.locator("openbase-connect").waitFor({ timeout: 60000 });
  log("connect shown");
  await sleep(8000);
  await page.keyboard.type(process.env.SIGNIN_USER ?? "Ana", { delay: 110 });
  await page.keyboard.press("Tab");
  await sleep(300);
  await page.keyboard.type(process.env.SIGNIN_PASSWORD ?? "practice-only", { delay: 90 });
  await sleep(500);
  await page.keyboard.press("Enter");
  await sleep(5000);
  await page.locator("openbase-connect").locator("button", { hasText: "Done" }).click();
  log("pressed done");
  await chat("Connected", 120000);
  log("connected");
  await sleep(5000);
  await page.screenshot({ path: out + "/final.png" });
} catch (err) {
  await page.screenshot({ path: out + "/failed.png" }).catch(() => {});
  console.error("record failed:", err);
  process.exitCode = 1;
} finally {
  await ctx.close();
  await browser.close();
  const video = readdirSync(out).find((f) => f.endsWith(".webm") && f !== "embed-raw.webm");
  if (video) renameSync(out + "/" + video, out + "/embed-raw.webm");
  log("video", video);
}
