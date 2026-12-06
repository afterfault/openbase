// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only
// TEMPORARY diagnostics: crash a renderer over CDP and time what the browser reports.
const base = process.argv[2] || "http://127.0.0.1:9222";
const limit = Number(process.argv[3] || 120000);
let v;
for (let i = 0; i < 100; i++) {
  try { v = await (await fetch(base + "/json/version")).json(); break; } catch { await new Promise(r => setTimeout(r, 200)); }
}
if (!v) { console.log("no browser"); process.exit(2); }
const ws = new WebSocket(v.webSocketDebuggerUrl);
await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
let id = 0; const pending = new Map(); const t0 = { v: 0 };
const ms = () => (t0.v ? (performance.now() - t0.v).toFixed(0) + " ms" : "-");
const events = [];
ws.onmessage = (m) => {
  const e = JSON.parse(m.data);
  if (e.id && pending.has(e.id)) { pending.get(e.id)(e); pending.delete(e.id); return; }
  if (e.method) { console.log("event", ms(), e.method, JSON.stringify(e.params).slice(0, 200)); events.push(e); }
};
const send = (method, params = {}, sessionId) => new Promise((res) => { const i = ++id; pending.set(i, res); ws.send(JSON.stringify({ id: i, method, params, sessionId })); });
await send("Target.setDiscoverTargets", { discover: true });
const { result: { targetId } } = await send("Target.createTarget", { url: "about:blank" });
const { result: { sessionId } } = await send("Target.attachToTarget", { targetId, flatten: true });
await send("Inspector.enable", {}, sessionId);
await send("Page.enable", {}, sessionId);
await send("Runtime.evaluate", { expression: "document.body.innerHTML='alive';1" }, sessionId);
const info = await send("SystemInfo.getProcessInfo");
console.log("processes", JSON.stringify(info.result?.processInfo));
t0.v = performance.now();
console.log("Page.crash sent");
send("Page.crash", {}, sessionId).then((r) => console.log("Page.crash answered", ms(), JSON.stringify(r).slice(0, 200)));
const got = await new Promise((res) => {
  const iv = setInterval(() => { if (events.some(e => e.method === "Inspector.targetCrashed")) { clearInterval(iv); res(true); } }, 20);
  setTimeout(() => { clearInterval(iv); res(false); }, limit);
});
console.log(got ? "RESULT targetCrashed after " + ms() : "RESULT no targetCrashed within " + limit + " ms");
ws.close();
process.exit(0);
