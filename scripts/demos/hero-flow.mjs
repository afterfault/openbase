// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// hero-flow.mjs: the README hero's "coding agent". A scripted loop (no model)
// that makes the MCP calls a coding agent makes when asked to check a change:
// it attaches a tunnel to a local dev server, opens the page in a session,
// runs check_page, signs up through the form and records the run's outcome.
// Every line it prints is the result of a real call.
import { writeFileSync } from "node:fs";
import { startDevApp } from "./devapp.mjs";
import { env, Mcp, say, sleep, style } from "./lib.mjs";

const e = env();
const port = Number(process.env.DEMOS_APP_PORT ?? 18610);
const app = `http://localhost:${port}`;
const pause = Number(process.env.DEMOS_PAUSE ?? 700);
const children = [];

const secs = (ms) => (ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`);
// call prints the tool line, runs the tool, and adds how long it took.
const call = async (m, name, args, label = "") => {
  const t = Date.now();
  const r = await m.call(name, args);
  await say(`${style.blue("●")} ${style.bold(name)} ${label}  ${style.dim(secs(Date.now() - t))}`);
  return r;
};
const out = (s) => say(`  ${style.dim("└")} ${s}`);

try {
  children.push(...(await startDevApp(e, port)));
  await say("");
  await say(`${style.blue("›")} ${style.bold("Check that sign-up works on my dev")}`);
  await say(`  ${style.bold("server, and prove it.")}`);
  await say("", pause);

  const m = new Mcp(e.OPENBASE_URL, e.OPENBASE_API_KEY);
  await m.init("scripted-coding-agent");
  await m.call("run_start", { task: "Check sign-up on the dev server and prove it", model: "scripted (no model)" });
  const created = await call(m, "session_create", { viewport: "1280x800" });
  const sid = /session ([0-9a-f-]{36})/.exec(created.text)[1];
  if (process.env.DEMOS_SESSION_FILE) writeFileSync(process.env.DEMOS_SESSION_FILE, sid);
  await out(`session ${sid.slice(0, 8)}, live in the dashboard`);
  await sleep(pause * 2);

  await call(m, "tunnel_attach", {});
  await out(`localhost:${port} → the session`);
  const nav = await call(m, "navigate", { url: app }, style.dim(`localhost:${port}`));
  await out(/"(.*)"/.exec(nav.text)?.[0] ?? nav.text.split("\n")[0]);
  await sleep(pause);

  const check = await call(m, "check_page", {}, style.dim("mobile, tablet, desktop"));
  const report = JSON.parse(check.text.slice(check.text.indexOf("[")));
  const issues = new Set();
  for (const v of report) {
    for (const r of v.failedRequests ?? []) issues.add(`${r.method} ${new URL(r.url).pathname} → ${r.status}`);
    for (const c of v.contrast ?? []) issues.add(`contrast ${c.ratio} < ${c.required} (${c.element.split(" ")[0]})`);
    for (const c of v.consoleErrors ?? []) issues.add(`console: ${String(c.text ?? c.message ?? c).slice(0, 34)}`);
  }
  await out(style.red(`${issues.size} issues`));
  for (const i of [...issues].slice(0, 3)) await say(`    ${style.dim(i)}`);
  await sleep(pause);

  await call(m, "navigate", { url: app }, style.dim("back to desktop"));
  await call(m, "type", { selector: "#email", text: "ada@example.com" }, style.dim('"ada@example.com"'));
  await call(m, "click", { selector: "button[type=submit]" }, style.dim('"Join the beta"'));
  await call(m, "wait_for", { text: "Thanks" }, style.dim('"Thanks"'));
  const seen = await m.call("extract", { selector: "#thanks", format: "text" });
  await out(style.green(seen.text.trim().split("\n").pop().slice(0, 40)));
  await sleep(pause);

  const outcome = `sign-up works; ${issues.size} issues to fix`;
  await call(m, "run_end", { status: "passed", score: 1, outcome }, style.green("passed"));
  await say("");
  await say(`Sign-up works. ${issues.size} issues to fix:`);
  for (const i of [...issues].slice(0, 3)) await say(`${style.dim("·")} ${i}`);
  if (process.env.DEMOS_DONE_FILE) writeFileSync(process.env.DEMOS_DONE_FILE, "done");
  await sleep(Number(process.env.DEMOS_RELEASE_AFTER_MS ?? 0));
  await m.call("session_release", {});
  await m.close();
} finally {
  for (const c of children) c.kill();
}
