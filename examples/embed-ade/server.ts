// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// A minimal ADE: a chat log on the left and the live browser on the right.
// A scripted agent drives OpenBase over MCP; the page embeds the session
// with @afterfault/openbase-embed and a control token, so the person can take control
// and give it back. No model is involved, and the page never sees the API
// key: this server mints the embed tokens.
//
//   eval "$(openbase up | grep '^  export')"
//   export OPENBASE_LIVE_ALLOWED_ORIGINS=http://localhost:5178   # on the server
//   bun install && bun server.ts                                # http://localhost:5178
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";

const base = (process.env.BROWSERBASE_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");
const key = process.env.OPENBASE_API_KEY ?? process.env.BROWSERBASE_API_KEY ?? "";
const port = Number(process.env.PORT ?? 5178);
const host = process.env.HOST ?? "localhost";
// The site the agent shops, and the two links it clicks on the way.
const site = process.env.EXAMPLE_URL ?? "https://books.toscrape.com/";
const clicks = (process.env.EXAMPLE_CLICKS ?? 'a[href*="travel_2"]|article.product_pod h3 a').split("|");
// The sign-in page for "Connect an account". The default is this server's
// own practice page, which the browser must be able to reach.
const signIn = process.env.SIGNIN_URL ?? `http://${host}:${port}/demo/sign-in`;
const pause = Number(process.env.STEP_PAUSE_MS ?? 2500);
if (!key) throw new Error("export OPENBASE_API_KEY (openbase up prints it)");

const built = await Bun.build({ entrypoints: [new URL("../../packages/embed/src/index.ts", import.meta.url).pathname], minify: true, target: "browser" });
if (!built.success || !built.outputs[0]) throw new Error("could not build @afterfault/openbase-embed");
const embedJS = await built.outputs[0].text();
const page = await Bun.file(new URL("index.html", import.meta.url)).text();

// The chat log: every message goes to every open page, and a page that
// opens later gets the history.
type Message = { who: "agent" | "tool" | "you" | "system"; text: string } | { kind: "browser" | "connect"; [k: string]: unknown };
const history: Message[] = [];
const listeners = new Set<(m: Message) => void>();
function post(m: Message) {
  history.push(m);
  for (const fn of listeners) fn(m);
}
const say = (who: "agent" | "tool" | "system", text: string) => post({ who, text });
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

async function api<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(base + path, { method, headers: { "X-BB-API-Key": key, "Content-Type": "application/json" }, body: body === undefined ? undefined : JSON.stringify(body) });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${(data as { message?: string }).message ?? ""}`);
  return data as T;
}

type ToolResult = { isError?: boolean; content?: { type: string; text?: string }[]; structuredContent?: { error?: string }; _meta?: { openbase?: { sessionId: string } } };

let running = false;
async function runAgent() {
  const client = new Client({ name: "embed-ade-example", version: "0.0.0" });
  await client.connect(new StreamableHTTPClientTransport(new URL(base + "/mcp"), { requestInit: { headers: { Authorization: `Bearer ${key}` } } }));
  const call = async (name: string, args: Record<string, unknown> = {}) => (await client.callTool({ name, arguments: args })) as ToolResult;
  try {
    say("agent", "Opening a browser.");
    const created = await call("session_create", {});
    const sessionId = created._meta?.openbase?.sessionId;
    if (created.isError || !sessionId) throw new Error("session_create failed");
    // _meta carries a short view token for watching. This app lets the
    // person take control, so it mints a control token of its own.
    const links = await api<{ viewerUrl: string; eventsUrl: string }>("POST", `/v1/x/sessions/${sessionId}/embed-tokens`, { scope: "control", ttlSeconds: 1800 });
    post({ kind: "browser", viewerUrl: links.viewerUrl, eventsUrl: links.eventsUrl });
    const steps: [string, string, Record<string, unknown>][] = [
      [`Going to ${new URL(site).host}.`, "navigate", { url: site }],
      ["Reading the page.", "snapshot", {}],
      ...clicks.map((selector, i): [string, string, Record<string, unknown>] => [i === 0 ? "Opening a category." : "Opening the first item.", "click", { selector }]),
      ["Reading what is there.", "snapshot", {}],
    ];
    for (const [text, tool, args] of steps) {
      await sleep(pause);
      say("agent", text);
      let r = await call(tool, args);
      if (r.structuredContent?.error === "human_in_control") {
        say("agent", "You have the browser, so I am waiting until you give it back.");
        await call("wait_for_human", { timeoutSeconds: 600 });
        say("agent", "Thanks. Carrying on from where you left the page.");
        r = await call(tool, args);
      }
      const first = r.content?.find((c) => c.type === "text")?.text?.split("\n")[0] ?? "";
      say("tool", `${tool}: ${r.isError ? "failed: " : ""}${first.slice(0, 120)}`);
    }
    say("agent", "Done. The browser stays open for two minutes; take control any time.");
    await sleep(120000);
    await call("session_release", {});
  } catch (err) {
    say("system", `The agent stopped: ${(err as Error).message}`);
  } finally {
    await client.close().catch(() => {});
    running = false;
  }
}

async function connectAccount() {
  const c = await api<{ connectId: string; viewerUrl: string; eventsUrl: string; doneUrl: string; url: string }>("POST", "/v1/x/accounts/connect", { url: signIn, name: "example sign-in" });
  post({ kind: "connect", connectId: c.connectId, viewerUrl: c.viewerUrl, eventsUrl: c.eventsUrl, doneUrl: c.doneUrl, site: new URL(c.url).host });
  say("system", "Sign in on the right, then press Done. The sign-in is saved to a context of this project.");
}

const practice = (body: string) => new Response(`<!doctype html><meta charset="utf-8"><title>Practice sign-in</title><style>body{font:16px system-ui,sans-serif;max-width:360px;margin:64px auto;padding:0 16px}input,button{font:inherit;display:block;width:100%;margin:8px 0;padding:8px}</style>${body}`, { headers: { "Content-Type": "text/html" } });

Bun.serve({
  hostname: host,
  port,
  async fetch(req, server) {
    const url = new URL(req.url);
    if (url.pathname === "/") return new Response(page, { headers: { "Content-Type": "text/html" } });
    if (url.pathname === "/embed.js") return new Response(embedJS, { headers: { "Content-Type": "text/javascript" } });
    if (url.pathname === "/api/chat") {
      // Each message's id is its place in the history, so a page that
      // reconnects (EventSource sends Last-Event-ID) gets only what it missed.
      server.timeout(req, 0);
      const seen = Number(req.headers.get("Last-Event-ID") ?? -1);
      let send: (m: Message) => void = () => {};
      const stream = new ReadableStream({
        start(c) {
          const enc = new TextEncoder();
          send = (m) => c.enqueue(enc.encode(`id: ${history.indexOf(m)}\ndata: ${JSON.stringify(m)}\n\n`));
          history.forEach((m, i) => i > seen && send(m));
          listeners.add(send);
        },
        cancel() {
          listeners.delete(send);
        },
      });
      return new Response(stream, { headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-store" } });
    }
    if (url.pathname === "/api/run" && req.method === "POST") {
      if (running) return Response.json({ error: "the agent is already running" }, { status: 409 });
      running = true;
      void runAgent();
      return Response.json({ ok: true });
    }
    if (url.pathname === "/api/connect" && req.method === "POST") {
      try {
        await connectAccount();
        return Response.json({ ok: true });
      } catch (err) {
        say("system", (err as Error).message);
        return Response.json({ error: (err as Error).message }, { status: 502 });
      }
    }
    if (url.pathname === "/api/say" && req.method === "POST") {
      const { text } = (await req.json()) as { text: string };
      post({ who: "you", text: String(text).slice(0, 500) });
      return Response.json({ ok: true });
    }
    // The practice sign-in page.
    if (url.pathname === "/demo/sign-in" && req.method === "GET")
      return practice('<h1>Sign in</h1><form method="post"><input name="user" placeholder="Name" autocomplete="username" autofocus><input name="password" type="password" placeholder="Password" autocomplete="current-password"><button>Sign in</button></form>');
    if (url.pathname === "/demo/sign-in" && req.method === "POST") {
      const user = String((await req.formData()).get("user") || "you").slice(0, 40);
      return new Response(null, { status: 303, headers: { Location: "/demo/account", "Set-Cookie": `sid=${encodeURIComponent(user)}; Path=/; HttpOnly; Max-Age=86400; SameSite=Lax` } });
    }
    if (url.pathname === "/demo/account") {
      const sid = /(?:^|; )sid=([^;]+)/.exec(req.headers.get("Cookie") ?? "")?.[1];
      return practice(sid ? `<h1>Signed in</h1><p>Signed in as ${decodeURIComponent(sid).replace(/[<>&"]/g, "")}.</p>` : '<h1>Not signed in</h1><a href="/demo/sign-in">Sign in</a>');
    }
    return new Response("not found", { status: 404 });
  },
});
console.log(`embed-ade example on http://${host}:${port} (OpenBase at ${base})`);
