// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// fleet/server.ts: the agent app in the README hero. Four scripted agents
// (no model) each drive their own OpenBase session over MCP, and this page
// embeds every session live with @afterfault/openbase-embed. One agent reaches a
// sign-in and asks for a person; the person takes control, signs in and
// gives the browser back; the agent finishes and the page shows the run's
// steps and page snapshots as stored by OpenBase. hero.mjs records it.
//
// The API key stays here: this server mints the embed tokens and fetches
// the run, and the page gets only links.
import { readFileSync } from "node:fs";
import { api, env, Mcp, sleep } from "../lib.mjs";

const e = env();
const port = Number(process.env.DEMOS_FLEET_PORT ?? 18612);
const pause = Number(process.env.DEMOS_FLEET_PAUSE ?? 1100);
const here = new URL(".", import.meta.url).pathname;

const built = await Bun.build({ entrypoints: [here + "../../../packages/embed/src/index.ts"], minify: true, target: "browser" });
if (!built.success || !built.outputs[0]) throw new Error("could not build @afterfault/openbase-embed");
const embedJS = await built.outputs[0].text();
const page = readFileSync(here + "index.html", "utf8");
const fonts = {
  "/geist.woff2": readFileSync(here + "../node_modules/@fontsource-variable/geist/files/geist-latin-wght-normal.woff2"),
  "/geist-mono.woff2": readFileSync(here + "../node_modules/@fontsource-variable/geist-mono/files/geist-mono-latin-wght-normal.woff2"),
};

// Messages to the page; a page that opens later gets the history.
const history = [];
const listeners = new Set();
const post = (m) => { history.push(m); for (const fn of listeners) fn(m); };
const status = (id, state, note) => post({ kind: "status", id, state, note, at: Date.now() });

// The agents. Each background agent loops over its steps until the scene ends;
// "quotes" is the one that needs a person.
const agents = [
  { id: "books", title: "Find the cheapest travel book", host: "books.toscrape.com", steps: [
    ["navigate", { url: "https://books.toscrape.com/" }, "Opening the catalogue"],
    ["click", { selector: 'a[href*="travel_2"]' }, "Opening Travel"],
    ["scroll", { dy: 420 }, "Comparing prices"],
    ["click", { selector: "ol.row li:nth-child(2) h3 a" }, "Reading a book page"],
    ["scroll", { dy: 360 }, "Checking stock"],
    ["navigate", { url: "back" }, "Back to Travel"],
    ["click", { selector: "ol.row li:nth-child(5) h3 a" }, "Reading a book page"],
    ["navigate", { url: "back" }, "Back to Travel"],
  ] },
  { id: "quotes", title: "Sign in and collect quotes about life", host: "quotes.toscrape.com" },
  { id: "hn", title: "Read the top Show HN thread", host: "news.ycombinator.com", steps: [
    ["navigate", { url: "https://news.ycombinator.com/show" }, "Opening Show HN"],
    ["scroll", { dy: 360 }, "Reading the list"],
    ["click", { selector: "text=comments" }, "Opening the thread"],
    ["scroll", { dy: 520 }, "Reading comments"],
    ["scroll", { dy: 520 }, "Reading comments"],
    ["navigate", { url: "back" }, "Back to the list"],
  ] },
  { id: "wiki", title: "Summarise the Chromium article", host: "en.wikipedia.org", steps: [
    ["navigate", { url: "https://en.wikipedia.org/wiki/Chromium_(web_browser)" }, "Opening the article"],
    ["scroll", { dy: 480 }, "Reading Licensing"],
    ["scroll", { dy: 480 }, "Reading History"],
    ["navigate", { url: "https://en.wikipedia.org/wiki/Blink_(browser_engine)" }, "Following Blink"],
    ["scroll", { dy: 420 }, "Reading"],
    ["navigate", { url: "back" }, "Back to the article"],
  ] },
];

let go;
const started = new Promise((r) => (go = r));
let controlTaken;
const taken = new Promise((r) => (controlTaken = r));
let stopping = false;
const marks = {};

// open starts an MCP client and a session for one agent, and posts the
// session's embed links.
async function open(a, viewport = "1280x800") {
  status(a.id, "starting");
  const m = new Mcp(e.OPENBASE_URL, e.OPENBASE_API_KEY);
  await m.init("fleet-" + a.id);
  await m.call("run_start", { task: a.title, model: "scripted (no model)" });
  const r = await m.rpc("tools/call", { name: "session_create", arguments: { viewport, recordSession: true } });
  const sid = r._meta?.openbase?.sessionId;
  if (r.isError || !sid) throw new Error(a.id + ": session_create failed");
  const links = await api(e, "POST", `/v1/x/sessions/${sid}/embed-tokens`, { scope: "control", ttlSeconds: 1800 });
  post({ kind: "browser", id: a.id, viewerUrl: links.viewerUrl, eventsUrl: links.eventsUrl });
  return { m, sid };
}

// Each agent opens its first page before the scene starts, so the first
// frame shows four real pages.
async function background(a) {
  const { m } = await open(a);
  await m.call(...a.steps[0].slice(0, 2));
  post({ kind: "ready", id: a.id });
  await started;
  status(a.id, "running", a.steps[0][2]);
  await sleep(pause);
  for (let i = 1; !stopping; i++) {
    const [tool, args, note] = a.steps[i % a.steps.length];
    status(a.id, "running", note);
    await m.call(tool, args).catch((err) => console.error(a.id, err.message.slice(0, 200)));
    await sleep(pause + Math.random() * 500);
  }
  await m.call("session_release", {}).catch(() => {});
  await m.close();
}

async function quotes(a) {
  // A taller viewport, so the page fills more of the focused view.
  const { m, sid } = await open(a, "1280x1040");
  await m.call("navigate", { url: "https://quotes.toscrape.com/" });
  post({ kind: "ready", id: a.id });
  await started;
  status(a.id, "running", "Opening the site");
  await sleep(pause + 1800);
  status(a.id, "running", "Going to sign in");
  await m.call("click", { selector: 'a[href="/login"]' });
  await sleep(500);
  await m.call("click", { selector: "#username" });
  status(a.id, "needs", "Needs your sign-in");
  await taken;
  // The agent's next action meets the person's control and waits for it back.
  const r = await m.rpc("tools/call", { name: "click", arguments: { selector: "input[type=submit]" } });
  if (r.structuredContent?.error !== "human_in_control") throw new Error("expected human_in_control, got " + JSON.stringify(r).slice(0, 300));
  await m.call("wait_for_human", { timeoutSeconds: 300 });
  marks.back = Date.now();
  status(a.id, "running", "Carrying on");
  await m.call("wait_for", { selector: 'a[href="/logout"]' });
  await sleep(300);
  status(a.id, "running", "Collecting quotes");
  await m.call("navigate", { url: "https://quotes.toscrape.com/tag/life/" });
  const text = (await m.call("extract", { format: "text", mode: "full" })).text;
  const count = (text.match(/“/g) ?? []).length;
  await sleep(300);
  await m.call("scroll", { dy: 260 });
  await m.call("run_end", { status: "passed", score: 1, outcome: `signed in; ${count} quotes collected` });
  // The proof: the run and its steps as OpenBase stored them.
  const runs = await api(e, "GET", `/v1/x/runs?sessionId=${sid}`);
  const run = await api(e, "GET", `/v1/x/runs/${runs.runs[0].id}`);
  const steps = (await api(e, "GET", `/v1/x/runs/${run.id}/steps?limit=100`)).steps;
  if (process.env.DEMOS_FLEET_DUMP) await Bun.write(process.env.DEMOS_FLEET_DUMP, JSON.stringify({ run, steps }, null, 2));
  status(a.id, "passed", `${count} quotes collected`);
  post({ kind: "proof", id: a.id, run, steps, controlMs: marks.back - marks.taken });
}

Bun.serve({
  hostname: "127.0.0.1",
  port,
  async fetch(req, server) {
    const url = new URL(req.url);
    if (url.pathname === "/") return new Response(page, { headers: { "Content-Type": "text/html" } });
    if (url.pathname === "/embed.js") return new Response(embedJS, { headers: { "Content-Type": "text/javascript" } });
    if (fonts[url.pathname]) return new Response(fonts[url.pathname], { headers: { "Content-Type": "font/woff2" } });
    if (url.pathname === "/api/events") {
      server.timeout(req, 0);
      let send = () => {};
      const stream = new ReadableStream({
        start(c) {
          const enc = new TextEncoder();
          send = (m) => c.enqueue(enc.encode(`data: ${JSON.stringify(m)}\n\n`));
          history.forEach(send);
          listeners.add(send);
        },
        cancel() { listeners.delete(send); },
      });
      return new Response(stream, { headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-store" } });
    }
    // Page snapshots of the run's steps, fetched with the key on the page's behalf.
    const shot = /^\/api\/shot\/([\w-]+)$/.exec(url.pathname);
    if (shot) {
      const res = await fetch(`${e.OPENBASE_URL}/v1/x/artifacts/${shot[1]}`, { headers: { "X-BB-API-Key": e.OPENBASE_API_KEY } });
      return new Response(res.body, { status: res.status, headers: { "Content-Type": res.headers.get("Content-Type") ?? "image/jpeg" } });
    }
    if (req.method === "POST" && url.pathname === "/api/start") {
      for (const a of agents) post({ kind: "agent", id: a.id, title: a.title, host: a.host });
      for (const a of agents) (a.steps ? background(a) : quotes(a)).catch((err) => { console.error(a.id, err); status(a.id, "failed", err.message.slice(0, 80)); });
      return Response.json({ ok: true });
    }
    if (req.method === "POST" && url.pathname === "/api/go") { go(); return Response.json({ ok: true }); }
    if (req.method === "POST" && url.pathname === "/api/control") {
      const { id, holder } = await req.json();
      if (id === "quotes" && holder === "human") { marks.taken = Date.now(); status(id, "human", "You have control"); controlTaken(); }
      return Response.json({ ok: true });
    }
    if (req.method === "POST" && url.pathname === "/api/stop") { stopping = true; return Response.json({ ok: true }); }
    return new Response("not found", { status: 404 });
  },
});
console.log(`fleet: listening on http://localhost:${port}`);
