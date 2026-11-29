// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// shots.mjs: the still screenshots, 2560x1600 PNG (1280x800 at 2x). It sets up
// what each shot shows through the public API, SDK and MCP: an SDK session
// that ends (for its replay), the scripted coding agent's run with a grader
// verdict (live view, runs panel, check_page, visual diff), a deployed and
// invoked Function, and a pending human handoff. Usage: node shots.mjs OUTDIR
// (term-shot.mjs takes the terminal still.)
import { spawn } from "node:child_process";
import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { api, dashboard, env, Mcp, sleep } from "./lib.mjs";

const out = process.argv[2] ?? "out";
const shots = join(out, "shots");
const work = join(out, "shots-work");
mkdirSync(shots, { recursive: true });
mkdirSync(work, { recursive: true });
const e = env();
const here = (f) => new URL(f, import.meta.url).pathname;
const bin = process.env.DEMOS_OPENBASE_BIN ?? here("../../bin/openbase");
const log = (...a) => console.error("[shots]", ...a);

function run(cmd, args, extra = {}) {
  return new Promise((resolve, reject) => {
    const p = spawn(cmd, args, { stdio: ["ignore", "pipe", "inherit"], env: { ...process.env, NODE_NO_WARNINGS: "1", ...extra } });
    let s = "";
    p.stdout.on("data", (b) => (s += b));
    p.on("exit", (code) => (code === 0 ? resolve(s) : reject(new Error(`${cmd} ${args.join(" ")} exited ${code}`))));
  });
}

async function until(what, fn, ms = 120000, every = 1500) {
  for (let t = 0; t < ms; t += every) {
    const v = await fn().catch(() => undefined);
    if (v) return v;
    await sleep(every);
  }
  throw new Error(`timed out waiting for ${what}`);
}

// 1. State for the shots.
log("SDK session with recordSession, for the replay");
const replayFile = join(work, "replay.session");
await run("node", [here("agent.mjs")], { DEMOS_SESSION_FILE: replayFile, DEMOS_PAUSE: "0.4" });
const replaySid = readFileSync(replayFile, "utf8").trim();

log("scripted coding agent over MCP (keeps its session)");
const artifacts = join(work, "mcp");
await run("node", [here("mcp-flow.mjs")], { DEMOS_ARTIFACTS: artifacts, DEMOS_PAUSE: "0", DEMOS_KEEP_SESSION: "1", DEMOS_APP_PORT: "18612" });
const runSid = readFileSync(join(artifacts, "session.txt"), "utf8").trim();

log("deploy and invoke a Function");
const deployed = await run(bin, ["functions", "deploy", "--dir", here("fn"), "--entrypoint", "index.ts"], { OPENBASE_URL: e.OPENBASE_URL, OPENBASE_API_KEY: e.OPENBASE_API_KEY });
const fnId = deployed.trim().split("\n").pop().split("\t")[0];
for (const category of ["Mystery", "Poetry", "Travel"]) {
  const inv = await api(e, "POST", `/v1/functions/${fnId}/invoke`, { params: { category, limit: 3 } });
  await until(`invocation ${inv.id}`, async () => {
    const s = await api(e, "GET", `/v1/functions/invocations/${inv.id}`);
    if (s.status === "FAILED") throw new Error(`invocation failed: ${JSON.stringify(s)}`);
    return s.status === "COMPLETED";
  }, 180000);
}

log("a pending human handoff");
const hm = new Mcp(e.OPENBASE_URL, e.OPENBASE_API_KEY);
await hm.init("scripted-agent");
await hm.call("session_create", { viewport: "1280x800" });
await hm.call("navigate", { url: "https://books.toscrape.com/catalogue/category/books/mystery_3/index.html" });
const handoff = await hm.call("handoff", { message: "Pick the book you want, add it to the basket, then press Done." });
const handoffLink = /(https?:\/\/\S+\/handoff\/\S+)/.exec(handoff.text)[1];

// 2. Browser shots, 1280x800 at 2x.
const d = await dashboard(e, { scale: 2, width: 1280, height: 800 });
const page = d.page;
const base = `${e.OPENBASE_URL}/dashboard/#/p/${e.OPENBASE_PROJECT}`;
const shot = async (name) => {
  await sleep(600);
  await page.screenshot({ path: join(shots, `${name}.png`) });
  log("wrote", name);
};
const top = (sel) => page.evaluate((s) => {
  const el = document.querySelector(s);
  el?.scrollIntoView({ block: "start" });
  window.scrollBy(0, -16);
}, sel);
try {
  await page.goto(`${base}/sessions`);
  await page.locator(`a[href$="/s/${runSid}"]`).waitFor({ timeout: 20000 });
  await shot("dashboard-sessions");

  await page.goto(`${base}/s/${runSid}`);
  await page.locator("iframe.viewer").waitFor({ timeout: 20000 });
  await page.frameLocator("iframe.viewer").locator("#screen").waitFor({ state: "visible", timeout: 20000 });
  await sleep(2500);
  await shot("session-live-view");
  await top(".panel.runs");
  await shot("runs-verdict");

  await page.goto(`${base}/s/${replaySid}`);
  await until("the replay", async () => {
    if (await page.locator("video.viewer").count()) return true;
    await page.reload();
    return false;
  }, 120000, 5000);
  await page.evaluate(() => [...document.querySelectorAll("h2")].find((h) => h.textContent === "Recording").closest(".panel").scrollIntoView({ block: "start" }));
  await page.evaluate(() => window.scrollBy(0, -16));
  await until("replay frames", () => page.evaluate(() => {
    const v = document.querySelector("video.viewer");
    if (v.readyState >= 1 && v.currentTime === 0) v.currentTime = v.duration * 0.62;
    return v.readyState >= 2 && v.currentTime > 0 && !v.seeking;
  }), 60000, 500);
  await shot("replay");

  await page.goto(`${base}/functions`);
  await page.getByText("cheapest-books").first().waitFor({ timeout: 20000 });
  await page.locator("td", { hasText: "COMPLETED" }).first().waitFor({ timeout: 20000 }).catch(() => {});
  await shot("functions");

  await page.goto(handoffLink);
  await page.frameLocator("#view").locator("#screen").waitFor({ state: "visible", timeout: 20000 });
  await sleep(2500);
  await shot("handoff");

  // Result cards drawn from the MCP artifacts, in the dashboard's font.
  await page.goto(`${base}/sessions`);
  const fontCss = await page.evaluate(() => [...document.styleSheets].flatMap((s) => {
    try {
      return [...s.cssRules].filter((r) => r instanceof CSSFontFaceRule).map((r) => r.cssText.replace(/url\("?([^")]+)"?\)/g, (_, u) => `url("${new URL(u, s.href ?? location.href).href}")`));
    } catch {
      return [];
    }
  }).join("\n"));
  const img = (f) => `data:image/${f.endsWith(".png") ? "png" : "jpeg"};base64,${readFileSync(join(artifacts, f)).toString("base64")}`;
  const report = (() => {
    const t = readFileSync(join(artifacts, "check_page.txt"), "utf8");
    return JSON.parse(t.slice(t.indexOf("[")));
  })();
  const cardCss = `${fontCss}
    * { box-sizing: border-box; }
    body { margin: 0; width: 1280px; height: 800px; background: #f5f4f0; color: #1a1a18; font: 15px/1.45 "Geist Variable", system-ui, sans-serif; padding: 36px 40px; overflow: hidden; }
    h1 { font-size: 22px; margin: 0 0 4px; font-weight: 600; }
    .sub { color: #6b6962; margin: 0 0 24px; }
    .row { display: flex; gap: 20px; align-items: flex-start; }
    .col { background: #ebe9e3; border-radius: 10px; padding: 14px; }
    .col img { display: block; border-radius: 6px; }
    .col h2 { font-size: 14px; margin: 12px 0 6px; font-weight: 600; }
    .bad { color: #b3261e; }
    .muted { color: #6b6962; font-size: 13px; }
    code { font-family: ui-monospace, "DejaVu Sans Mono", monospace; font-size: 12.5px; }`;
  const vp = (v, h) => {
    const issues = [
      ...(v.failedRequests ?? []).map((r) => `${r.method} ${new URL(r.url).pathname} → ${r.status}`),
      ...(v.contrast ?? []).map((c) => `contrast ${c.ratio} &lt; ${c.required} on ${c.element.split(" ")[0]}`),
      ...(v.consoleErrors ?? []).map((c) => `console: ${c.text ?? c}`),
    ];
    const w = Math.round((h * v.width) / v.height);
    return `<div class="col" style="width:${w + 28}px"><img src="${img(`check-${v.viewport}.png`)}" style="width:${w}px;height:${h}px">
      <h2>${v.viewport} <span class="muted">${v.width}×${v.height}</span> <span class="bad">${issues.length} issues</span></h2>
      ${issues.map((i) => `<div><code>${i}</code></div>`).join("")}</div>`;
  };
  await page.setContent(`<style>${cardCss}</style><h1>check_page</h1><p class="sub">One call checks the page at three viewports: console errors, failed requests, contrast and overflow, with a screenshot of each.</p>
    <div class="row">${report.map((v) => vp(v, v.viewport === "desktop" ? 310 : 490)).join("")}</div>`);
  await page.evaluate(() => document.fonts.ready);
  await shot("check-page");

  const cmp = readFileSync(join(artifacts, "visual_compare.txt"), "utf8");
  const lines = Object.fromEntries([...cmp.matchAll(/^(home@\w+) FAIL: .*?\(([\d.]+)%\), changes within (\S+ \S+)/gm)].map((m) => [m[1], [Number(m[2]).toFixed(1), m[3]]]));
  const diffCol = (name, file, w) => `<div class="col"><img src="${img(file)}" style="width:${w}px">
      <h2>${name} <span class="bad">FAIL · ${lines[name]?.[0]}% of pixels changed</span></h2><div class="muted">changes within <code>${lines[name]?.[1]}</code></div></div>`;
  await page.setContent(`<style>${cardCss}</style><h1>visual_compare</h1><p class="sub">After an edit, the agent compares the page with its saved baseline. Changed pixels show in red.</p>
    <div class="row">${diffCol("home@desktop", "visual-diff-desktop.png", 820)}${diffCol("home@mobile", "visual-diff-mobile.png", 262)}</div>`);
  await page.evaluate(() => document.fonts.ready);
  await shot("visual-diff");
} finally {
  await d.close();
  await hm.call("session_release", {}).catch(() => {});
  await hm.close();
  await api(e, "POST", `/v1/sessions/${runSid}`, { status: "REQUEST_RELEASE" }).catch(() => {});
}

