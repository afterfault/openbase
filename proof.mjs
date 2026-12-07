// Drives a running openbase server: a person's tab and an agent's tab in one
// session; the agent's raw CDP client types into each; the person points at
// an element in the agent's tab; the agent reads it with the annotations tool.
import fs from "node:fs";
const { BASE, KEY, SITE, OUT, MODE } = process.env;
const lines = [];
const log = (s) => { lines.push(s); console.log(s); };
const H = { "X-BB-API-Key": KEY, "Content-Type": "application/json" };
async function rest(method, path, body, headers = H) {
  const r = await fetch(BASE + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
  const t = await r.text();
  let j; try { j = JSON.parse(t); } catch { j = t; }
  return { status: r.status, body: j };
}
// MCP over Streamable HTTP.
let mcpSession = "", rpcId = 0;
async function rpc(method, params, notify) {
  const msg = { jsonrpc: "2.0", method, params };
  if (!notify) msg.id = ++rpcId;
  const h = { ...H, Accept: "application/json, text/event-stream" };
  if (mcpSession) h["Mcp-Session-Id"] = mcpSession;
  const r = await fetch(BASE + "/mcp", { method: "POST", headers: h, body: JSON.stringify(msg) });
  if (r.headers.get("mcp-session-id")) mcpSession = r.headers.get("mcp-session-id");
  const t = await r.text();
  if (notify) return null;
  const docs = (r.headers.get("content-type") || "").includes("event-stream")
    ? t.split("\n").filter((l) => l.startsWith("data:")).map((l) => JSON.parse(l.slice(5)))
    : [JSON.parse(t)];
  const d = docs.find((x) => x.id === msg.id);
  if (!d) throw new Error(method + ": no reply: " + t.slice(0, 300));
  if (d.error) throw new Error(method + ": " + JSON.stringify(d.error));
  return d.result;
}
async function tool(name, args) {
  const r = await rpc("tools/call", { name, arguments: args || {} });
  const text = (r.content || []).filter((c) => c.type === "text").map((c) => c.text).join("");
  const images = (r.content || []).filter((c) => c.type === "image");
  return { text, images, isError: !!r.isError, sc: r.structuredContent };
}
// Raw CDP.
function cdp(url) {
  const ws = new WebSocket(url);
  let id = 0; const wait = new Map();
  ws.onmessage = (e) => { const m = JSON.parse(e.data); if (m.id && wait.has(m.id)) { wait.get(m.id)(m); wait.delete(m.id); } };
  const open = new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
  return {
    open,
    send(method, params = {}, sessionId) {
      const m = { id: ++id, method, params }; if (sessionId) m.sessionId = sessionId;
      ws.send(JSON.stringify(m));
      return new Promise((res) => wait.set(m.id, res));
    },
    close() { ws.close(); },
  };
}
const withClient = (u, name) => { const x = new URL(u); x.searchParams.set("client", name); return x.toString(); };
const result = { mode: MODE, claims: {} };

const s = await rest("POST", "/v1/sessions", { keepAlive: true });
if (s.status !== 201) throw new Error("create session: " + s.status + " " + JSON.stringify(s.body));
const sid = s.body.id;
log("session created: " + sid);
await rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "proof-agent", version: "1" } });
await rpc("notifications/initialized", {}, true);
await tool("session_use", { sessionId: sid });
await tool("navigate", { url: SITE + "/person" });
const ctl = await rest("POST", "/v1/x/sessions/" + sid + "/embed-tokens", { scope: "control", ttlSeconds: 900 });
const live = (p) => "/live/" + sid + p + "?live=" + encodeURIComponent(ctl.body.token);
async function pages() {
  const probe = cdp(s.body.connectUrl); await probe.open;
  const t = (await probe.send("Target.getTargets")).result.targetInfos.filter((t) => t.type === "page");
  probe.close();
  return t;
}
const person = (await pages()).find((t) => t.url.endsWith("/person")).targetId;
const take = await fetch(BASE + live("/tabs/" + person + "/owner"), { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ owner: "human", by: "Ana" }) });
log("the person takes the /person tab in the live view: HTTP " + take.status);
const opened = await tool("tabs", { action: "open", url: SITE + "/agent" });
const you = /you are (agent:[^\n]+)/.exec(opened.text);
const agentName = you ? you[1] : "agent:proof-agent";
log("the MCP agent opens the /agent tab; it is " + (you ? agentName : "(this build names no owner)"));
const agentTab = (await pages()).find((t) => t.url.endsWith("/agent")).targetId;
const tabs = await rest("GET", "/v1/x/sessions/" + sid + "/tabs");
if (tabs.status === 200) for (const t of tabs.body.tabs) log("  tab " + t.url.slice(t.url.lastIndexOf("/")) + " owner=" + (t.owner || "(none)"));
else log("  GET /tabs: HTTP " + tabs.status);

// The agent's own CDP client, named like its MCP connection.
const cl = cdp(withClient(s.body.connectUrl, agentName.replace(/^agent:/, ""))); await cl.open;
for (const [page, who, claim] of [[person, "the person's tab", "refusedOnPerson"], [agentTab, "its own tab", "worksOnOwn"]]) {
  const a = await cl.send("Target.attachToTarget", { targetId: page, flatten: true });
  if (a.error) { log("agent CDP client attach to " + who + ": refused: " + a.error.message); result.claims[claim] = claim === "refusedOnPerson"; continue; }
  const r = await cl.send("Input.insertText", { text: "typed by the agent" }, a.result.sessionId);
  log("agent CDP client Input.insertText on " + who + ": " + (r.error ? "refused: " + r.error.message : "ok"));
  result.claims[claim] = claim === "refusedOnPerson" ? !!r.error : !r.error;
}
cl.close();
// What each input holds now, read by the agent's MCP snapshot (reads are allowed).
for (const [tab, who] of [["t1", "person"], [/opened (t\d+)/.exec(opened.text)?.[1] || "t2", "agent"]]) {
  const shot = await tool("screenshot", { tab });
  if (shot.images[0]) { fs.writeFileSync(OUT + "/" + MODE + "-" + who + "-tab.png", Buffer.from(shot.images[0].data, "base64")); log("saved " + MODE + "-" + who + "-tab.png"); }
  else log("screenshot of " + who + " tab: " + shot.text.slice(0, 200));
}

// Point and annotate.
const ann = await fetch(BASE + live("/annotations"), { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ pageId: agentTab, x: 80, y: 60, note: "Use this button, not the one below", by: "Ana" }) });
const annBody = await ann.json().catch(() => ({}));
log("the person points at (80,60) in the agent's tab with a note: HTTP " + ann.status);
if (ann.status === 201) {
  const got = await tool("annotations", { after: annBody.id - 1 });
  log("the agent's annotations tool returns:");
  for (const l of got.text.split("\n").slice(0, 8)) log("  " + l);
  if (got.images[0]) { fs.writeFileSync(OUT + "/" + MODE + "-annotation-crop.png", Buffer.from(got.images[0].data, "base64")); log("saved " + MODE + "-annotation-crop.png"); }
  result.claims.annotationReachesAgent = got.text.includes("Use this button, not the one below");
} else result.claims.annotationReachesAgent = false;

await rest("POST", "/v1/sessions/" + sid, { status: "REQUEST_RELEASE" });
log("session released");
const text = lines.join("\n").split(sid).join("<session>").split(person).join("<person-tab>").split(agentTab).join("<agent-tab>").split(SITE).join("<site>");
fs.writeFileSync(OUT + "/" + MODE + "-run.txt", text + "\n");
fs.writeFileSync(OUT + "/" + MODE + "-result.json", JSON.stringify(result, null, 2) + "\n");
