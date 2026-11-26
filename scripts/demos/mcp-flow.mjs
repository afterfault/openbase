// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// mcp-flow.mjs: a coding agent's loop over OpenBase MCP, scripted (no model).
// It tunnels a local dev server into a cloud session, checks the page at three
// viewports, compares it with a visual baseline after an edit, proves the
// sign-up flow with record_flow, and ends the eval run; a scripted grader then
// posts its verdict to the run's grader URL. Artifacts land in DEMOS_ARTIFACTS.
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { startDevApp } from "./devapp.mjs";
import { artifact, env, links, Mcp, say, sleep, style } from "./lib.mjs";

const e = env();
const port = Number(process.env.DEMOS_APP_PORT ?? 18610);
const outDir = process.env.DEMOS_ARTIFACTS ?? "out/mcp";
mkdirSync(outDir, { recursive: true });
const flag = join(outDir, "app-v2.flag");
rmSync(flag, { force: true });
const app = `http://localhost:${port}`;
const children = [];
const pause = Number(process.env.DEMOS_PAUSE ?? 1100);

const call = async (m, name, args, summary) => {
  await say(`${style.dim("mcp ›")} ${style.bold(name)} ${style.dim(summary ?? "")}`);
  const r = await m.call(name, args);
  return r;
};
const out = (s) => say(`      ${s}`);

try {
  children.push(...(await startDevApp(e, port, flag)));
  await out(style.dim("open to this project's sessions"));
  await sleep(pause);

  const m = new Mcp(e.OPENBASE_URL, e.OPENBASE_API_KEY);
  await m.init("scripted-coding-agent");
  await call(m, "run_start", { task: "Check the Fieldnotes landing page and prove sign-up", model: "scripted (no model)" }, "task, model");
  await out(style.dim("eval run started"));
  const created = await call(m, "session_create", { viewport: "1280x800" });
  const sid = /session ([0-9a-f-]{36})/.exec(created.text)[1];
  if (process.env.DEMOS_SESSION_FILE) writeFileSync(process.env.DEMOS_SESSION_FILE, sid);
  await out(`session ${sid.slice(0, 8)} RUNNING`);
  await sleep(pause * 2);

  await call(m, "tunnel_attach", {});
  await out(`${app} → session ${sid.slice(0, 8)}`);
  const nav = await call(m, "navigate", { url: app }, app);
  await out(/"(.*)"/.exec(nav.text)?.[0] ?? nav.text);
  await sleep(pause * 1.5);

  const check = await call(m, "check_page", {}, "mobile, tablet, desktop");
  const report = JSON.parse(check.text.slice(check.text.indexOf("[")));
  for (const v of report) {
    const issues = [
      ...(v.consoleErrors ?? []).map((c) => `console: ${c.text ?? c.message ?? c}`),
      ...(v.failedRequests ?? []).map((r) => `${r.method} ${new URL(r.url).pathname} → ${r.status}`),
      ...(v.contrast ?? []).map((c) => `contrast ${c.ratio} < ${c.required}  ${c.element.split(" ")[0]}`),
      ...(v.overflow ? [`horizontal overflow ${JSON.stringify(v.overflow)}`] : []),
    ];
    await out(`${v.viewport.padEnd(8)}${v.width}x${v.height}  ${style.red(issues.length + " issues")}`);
    for (const i of issues.slice(0, 2)) await out(style.dim("  " + i));
  }
  check.images.forEach((img, i) => writeFileSync(join(outDir, `check-${report[i]?.viewport ?? i}.png`), Buffer.from(img.data, "base64")));
  writeFileSync(join(outDir, "check_page.txt"), check.text);
  await sleep(pause * 2);

  const base = await call(m, "visual_baseline_save", { name: "fieldnotes", label: "home", url: app, viewports: ["desktop", "mobile"] }, "fieldnotes/home");
  await out(style.dim("saved home@desktop, home@mobile"));
  await sleep(pause);

  await say(`${style.dim("✎")} edit app/style.css ${style.dim("(bigger call to action, one-column plans)")}`);
  writeFileSync(flag, "v2");
  await sleep(pause);

  const cmp = await call(m, "visual_compare", { name: "fieldnotes", label: "home" }, "fieldnotes/home");
  for (const line of cmp.text.split("\n").filter((l) => / FAIL| ok|PASS/.test(l))) {
    const [shot, rest] = line.split(/ (?=FAIL|ok|PASS)/);
    const pct = /\(([\d.]+)%\)/.exec(rest)?.[1];
    await out(`${shot.padEnd(13)}${rest.startsWith("FAIL") ? style.red(`FAIL  ${Number(pct).toFixed(1)}% of pixels changed`) : style.green(rest)}`);
  }
  const diffs = links(cmp.text);
  for (const [i, l] of diffs.entries()) await artifact(e, l, join(outDir, `visual-diff-${["desktop", "mobile"][i] ?? i}.png`));
  writeFileSync(join(outDir, "visual_compare.txt"), cmp.text);
  await sleep(pause * 2);

  const flow = await call(m, "record_flow", {
    width: 1280,
    steps: [
      { action: "navigate", url: app, caption: "Open the Fieldnotes landing page", holdMs: 1200 },
      { action: "scroll", dy: 320, caption: "Read the plans", holdMs: 1200 },
      { action: "click", selector: "#email", caption: "Sign up with a work email", holdMs: 400 },
      { action: "type", selector: "#email", text: "ada@example.com", holdMs: 900 },
      { action: "click", selector: "button[type=submit]", caption: "Join the beta", holdMs: 600 },
      { action: "wait", text: "Thanks", caption: "The confirmation shows: sign-up works", holdMs: 1800 },
    ],
  }, "6 steps, captions");
  await out(flow.text.split("\n")[0]);
  const [mp4, gif] = links(flow.text);
  await artifact(e, mp4, join(outDir, "record-flow.mp4"));
  await artifact(e, gif, join(outDir, "record-flow.gif"));
  await out(style.dim("flow.mp4 + flow.gif + step screenshots"));
  await sleep(pause);

  const end = await call(m, "run_end", { status: "passed", score: 1, outcome: "sign-up works; 2 issues to fix: /api/plans 404, footer contrast" }, "passed");
  await out(end.text.split("\n")[0].replace(/run ([0-9a-f]{8})[0-9a-f-]*/, "run $1"));
  const grader = /POST (\S+verdicts\?token=\S+)/.exec(end.text)[1];
  const res = await fetch(grader.replace(/^https?:\/\/[^/]+/, e.OPENBASE_URL), {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ grader: "flow-grader", passed: true, score: 1, reason: "record_flow reached the confirmation text; MP4 attached" }),
  });
  if (!res.ok) throw new Error(`grader verdict: HTTP ${res.status}`);
  await say(`${style.dim("grader ›")} ${style.green("verdict passed")} ${style.dim("(via the grader URL)")}`);
  writeFileSync(join(outDir, "session.txt"), sid);
  if (process.env.DEMOS_DONE_FILE) writeFileSync(process.env.DEMOS_DONE_FILE, "done");
  await sleep(Number(process.env.DEMOS_RELEASE_AFTER_MS ?? 0));
  if (process.env.DEMOS_KEEP_SESSION !== "1") await m.call("session_release", {});
  await m.close();
} finally {
  for (const c of children) c.kill();
}
