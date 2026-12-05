// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// hero.mjs: the README hero clip, 1600x1000. fleet/ is a small agent app:
// four scripted agents (no model) each drive their own OpenBase session, and
// the app embeds all four live with @afterfault/openbase-embed. One agent reaches a
// sign-in; a person takes control in the embedded view, signs in and gives
// the browser back; the agent finishes and the app shows the run's steps
// and page snapshots. This script plays the person and records the screen.
import { spawn } from "node:child_process";
import { join } from "node:path";
import { dashboard, env, sleep } from "./lib.mjs";
import { record, startX, stopAll } from "./xscene.mjs";

const out = process.argv[2] ?? "out";
const W = 1600;
const H = 1000;
const port = Number(process.env.DEMOS_FLEET_PORT ?? 18612);
const app = `http://localhost:${port}`;
const here = new URL(".", import.meta.url).pathname;
const e = env();

const server = spawn("bun", [here + "fleet/server.ts"], { stdio: ["ignore", "pipe", "inherit"], env: { ...process.env, DEMOS_FLEET_DUMP: join(out, "hero-run.json") } });
const post = (path) => fetch(app + path, { method: "POST" });
let close;
let stop;
try {
  await new Promise((resolve, reject) => {
    server.stdout.on("data", (d) => String(d).includes("listening") && resolve());
    server.on("exit", (code) => reject(new Error("fleet server exited " + code)));
  });
  await startX(Number(process.env.DEMOS_DISPLAY ?? 186), W, H);
  const d = await dashboard(e, { headed: true, scale: 1, x: 0, y: 0, width: W, height: H, url: app });
  close = d.close;
  const page = d.page;
  await page.goto(app);
  await post("/api/start");
  // Start once all four browsers are on their first page and showing it.
  await page.waitForFunction(() => document.querySelectorAll(".tile[data-ready]").length === 4, null, { timeout: 120000, polling: 250 });
  await sleep(1500);
  await page.mouse.move(W * 0.62, H * 0.9);
  stop = record(join(out, "hero-raw.mp4"), { width: W, height: H });
  await sleep(600);
  await post("/api/go");

  // The person: move like a hand, not a teleport.
  const glide = async (loc, dx = 0.5, dy = 0.5) => {
    const box = await loc.boundingBox();
    await page.mouse.move(box.x + box.width * dx, box.y + box.height * dy, { steps: 28 });
    await sleep(250);
  };
  const tile = page.locator("#tile-quotes openbase-browser");
  await page.locator('.run[data-id="quotes"][data-state="needs"]').waitFor({ timeout: 120000 });
  await sleep(900);
  const take = tile.locator("button", { hasText: "Take control" });
  await glide(take);
  await take.click();
  await page.locator('.run[data-id="quotes"][data-state="human"]').waitFor({ timeout: 30000 });
  await sleep(500);
  // Typing goes to the sign-in page's focused field (the agent focused it).
  await glide(tile.locator("img").first(), 0.42, 0.32);
  await page.keyboard.type("ada", { delay: 140 });
  await page.keyboard.press("Tab");
  await sleep(200);
  await page.keyboard.type("fieldnotes", { delay: 90 });
  await sleep(300);
  await page.keyboard.press("Enter");
  await sleep(1600);
  const give = tile.locator("button", { hasText: "Give back" });
  await glide(give);
  await give.click();
  await sleep(300);
  await page.mouse.move(W * 0.6, H * 0.95, { steps: 20 });
  await page.locator(".proof.shown").waitFor({ timeout: 120000 });
  await sleep(Number(process.env.DEMOS_HERO_HOLD_MS ?? 6000));
  await stop();
  stop = undefined;
  await page.screenshot({ path: join(out, "hero-final.png") });
} finally {
  await post("/api/stop").catch(() => {});
  await stop?.();
  await sleep(2500);
  server.kill();
  await close?.();
  await stopAll();
}
