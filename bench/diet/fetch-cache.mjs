// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Does CDP Fetch interception make Chromium download cached subresources again?
// Starts a local fixture server (cacheable subresources), drives a Chromium
// whose CDP port is given, loads the page twice in fresh tabs under each mode
// and prints one JSON row per mode: how many times the server was hit on the
// second load and where Chromium says each response came from.
// Usage: node fetch-cache.mjs <cdp host:port> <fixture port> <mode>

import { randomBytes } from "node:crypto";
import { createServer } from "node:http";

const [cdpHost, port, mode] = process.argv.slice(2);
const blob = randomBytes(50_000);
const pages = {
  "/": [
    "text/html",
    "<!doctype html><link rel=stylesheet href=/style.css><script src=/app.js></script><style>@font-face{font-family:F;src:url(/font.woff2)}body{font-family:F}</style><h1>cache test</h1><img src=/img.png>",
  ],
  "/style.css": ["text/css", "h1{color:red}" + " ".repeat(20_000)],
  "/app.js": ["application/javascript", "window.x=1;" + " ".repeat(20_000)],
  "/img.png": ["image/png", blob],
  "/font.woff2": ["font/woff2", blob],
};
let hits = {};
const server = createServer((req, res) => {
  const path = new URL(req.url, "http://x").pathname;
  const page = pages[path];
  if (!page) return res.writeHead(404).end();
  hits[path] = (hits[path] ?? 0) + 1;
  res.writeHead(200, {
    "Content-Type": page[0],
    "Cache-Control": path === "/" ? "no-cache" : "public, max-age=3600",
  });
  res.end(page[1]);
});
await new Promise((r) => server.listen(Number(port), "127.0.0.1", r));
const fixture = "http://127.0.0.1:" + port;

const version = await (await fetch("http://" + cdpHost + "/json/version")).json();
const ws = new WebSocket(version.webSocketDebuggerUrl);
await new Promise((resolve, reject) => {
  ws.onopen = resolve;
  ws.onerror = reject;
});
let next = 0;
const pending = new Map();
let listener = () => {};
ws.onmessage = (event) => {
  const m = JSON.parse(event.data);
  const p = m.id && pending.get(m.id);
  if (p) {
    pending.delete(m.id);
    m.error ? p.reject(new Error(m.error.message)) : p.resolve(m.result);
  } else listener(m);
};
const call = (method, params = {}, sessionId) =>
  new Promise((resolve, reject) => {
    const id = ++next;
    pending.set(id, { resolve, reject });
    ws.send(JSON.stringify({ id, method, params, sessionId }));
  });
const patterns = {
  "fetch-request": [{ urlPattern: "*", requestStage: "Request" }],
  "fetch-types": [
    { urlPattern: "*", resourceType: "Image", requestStage: "Request" },
    { urlPattern: "*", resourceType: "Font", requestStage: "Request" },
  ],
  "fetch-response": [{ urlPattern: "*", requestStage: "Response" }],
};
async function load() {
  const { targetId } = await call("Target.createTarget", { url: "about:blank" });
  const { sessionId } = await call("Target.attachToTarget", { targetId, flatten: true });
  const sources = [];
  let loaded;
  const done = new Promise((r) => (loaded = r));
  listener = (m) => {
    if (m.sessionId !== sessionId) return;
    if (m.method === "Fetch.requestPaused") {
      const method =
        m.params.responseStatusCode === undefined
          ? "Fetch.continueRequest"
          : "Fetch.continueResponse";
      call(method, { requestId: m.params.requestId }, sessionId).catch(() => {});
    }
    if (m.method === "Network.responseReceived") {
      const r = m.params.response;
      sources.push([
        new URL(r.url).pathname,
        r.fromDiskCache ? "disk" : r.fromMemoryCache ? "memory" : "network",
      ]);
    }
    if (m.method === "Page.loadEventFired") loaded();
  };
  await call("Page.enable", {}, sessionId);
  await call("Network.enable", {}, sessionId);
  if (patterns[mode]) await call("Fetch.enable", { patterns: patterns[mode] }, sessionId);
  if (mode === "cache-disabled")
    await call("Network.setCacheDisabled", { cacheDisabled: true }, sessionId);
  await call("Page.navigate", { url: fixture + "/" }, sessionId);
  await Promise.race([done, new Promise((r) => setTimeout(r, 15_000))]);
  await new Promise((r) => setTimeout(r, 1_000));
  await call("Target.closeTarget", { targetId });
  return sources.sort();
}
await load();
const firstHits = hits;
hits = {};
const secondSources = await load();
console.log(
  JSON.stringify({ mode, chromium: version.Browser, firstHits, secondHits: hits, secondSources }),
);
ws.close();
server.close();
process.exit(0);
