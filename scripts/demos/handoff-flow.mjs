// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// handoff-flow.mjs: an agent that meets a sign-in it must not do itself. It
// hands the live browser to a person with the MCP handoff tool, waits for
// Done, then carries on in the signed-in session. Scripted, no model.
import { writeFileSync } from "node:fs";
import { startDevApp } from "./devapp.mjs";
import { env, Mcp, say, sleep, style } from "./lib.mjs";

const e = env();
const port = Number(process.env.DEMOS_APP_PORT ?? 18611);
const app = `http://localhost:${port}`;
const pause = Number(process.env.DEMOS_PAUSE ?? 1100);
const call = async (m, name, args, summary) => {
  await say(`${style.dim("mcp ›")} ${style.bold(name)} ${style.dim(summary ?? "")}`);
  return m.call(name, args);
};
const out = (s) => say(`      ${s}`);
const children = [];
try {
  children.push(...(await startDevApp(e, port)));
  const m = new Mcp(e.OPENBASE_URL, e.OPENBASE_API_KEY);
  await m.init("scripted-agent");
  const created = await call(m, "session_create", { viewport: "1280x800" });
  const sid = /session ([0-9a-f-]{36})/.exec(created.text)[1];
  await out(`session ${sid.slice(0, 8)} RUNNING`);
  await call(m, "tunnel_attach", {});
  await call(m, "navigate", { url: `${app}/login.html` }, "/login.html");
  const snap = await call(m, "snapshot", {});
  const needsLogin = /Sign in/.test(snap.text) && /password/i.test(snap.text);
  await out(needsLogin ? style.red("sign-in form: single sign-on required") : "already signed in");
  await sleep(pause);
  await say(style.dim("  agent: I can't sign in for you. Handing over."));
  await sleep(pause);

  const h = await call(m, "handoff", { message: "Sign in to Fieldnotes with your SSO account, then press Done." }, "message");
  const link = /(https?:\/\/\S+\/handoff\/\S+)/.exec(h.text)[1];
  const hid = /handoff\/([0-9a-f-]+)/.exec(link)[1];
  if (process.env.DEMOS_HANDOFF_FILE) writeFileSync(process.env.DEMOS_HANDOFF_FILE, link, { mode: 0o600 });
  await out(`link for a person: /handoff/${hid.slice(0, 8)}…`);
  await sleep(pause);
  await say(`${style.dim("mcp ›")} ${style.bold("wait_for_human")} ${style.dim("…")}`);
  const waited = await m.call("wait_for_human", { handoffId: hid, timeoutSeconds: 300 });
  const note = /note:?\s*(.*)/i.exec(waited.text)?.[1] ?? waited.text;
  await out(`${style.green("Done pressed")}  ${style.dim("note:")} ${note.replace(/^"|"$/g, "")}`);
  await sleep(pause);

  await say(style.dim("  agent: continuing in the signed-in session"));
  const page = await call(m, "extract", { format: "text" });
  const who = /Signed in as [^\n]+/.exec(page.text)?.[0] ?? "not signed in";
  await out(who.includes("Signed in") ? style.green(who) : style.red(who));
  await call(m, "navigate", { url: "reload" }, "reload");
  const again = await m.call("extract", { format: "text" });
  await out(style.dim(/Signed in as/.test(again.text) ? "still signed in after a reload" : "lost the sign-in on reload"));
  if (process.env.DEMOS_DONE_FILE) writeFileSync(process.env.DEMOS_DONE_FILE, "done");
  await sleep(Number(process.env.DEMOS_RELEASE_AFTER_MS ?? 0));
  await m.call("session_release", {});
  await m.close();
} finally {
  for (const c of children) c.kill();
}
