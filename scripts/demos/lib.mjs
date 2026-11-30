// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Shared helpers for the demo capture scripts. They drive OpenBase only through
// its public API, the Browserbase SDK and MCP, with scripted steps: no model
// calls and no model keys.
import { spawn } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { chromium } from "playwright-core";

// env reads the stack written by stack.sh (DEMOS_ENV, default
// .demos-work/stack/demo.env) on top of the process environment.
export function env() {
  const file = process.env.DEMOS_ENV ?? new URL("../../.demos-work/stack/demo.env", import.meta.url).pathname;
  const out = { ...process.env };
  for (const line of readFileSync(file, "utf8").split("\n")) {
    const m = /^([A-Z_]+)=(.*)$/.exec(line);
    if (m) out[m[1]] = m[2];
  }
  for (const k of ["OPENBASE_URL", "OPENBASE_API_KEY", "OPENBASE_ADMIN_KEY", "OPENBASE_PROJECT"]) {
    if (!out[k]) throw new Error(`${k} is missing from ${file}; run scripts/demos/stack.sh up`);
  }
  return out;
}

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// redact hides link secrets (artifact, handoff and grader tokens, signed
// query parameters) before anything is printed on screen.
export function redact(text) {
  return String(text)
    .replace(/https?:\/\/\S*\/v1\/x\/artifacts\/([0-9a-f]{8})[^\s)]*/g, "artifact $1…")
    .replace(/https?:\/\/\S*\/handoff\/([0-9a-f]{8})[^\s)]*/g, "/handoff/$1…?token=…")
    .replace(/([?&](?:token|signature|sig|key|apiKey|signingKey|expires)=)[^&\s)"']+/gi, "$1…")
    .replace(/ob_[a-z]+_[0-9a-f]{16,}/gi, "ob_…");
}

// say prints one line in the style the terminal clips use: a dim prefix and
// the text, with an optional pause so a viewer can read it.
const dim = (s) => `\x1b[90m${s}\x1b[0m`;
const bold = (s) => `\x1b[1m${s}\x1b[0m`;
const green = (s) => `\x1b[32m${s}\x1b[0m`;
const red = (s) => `\x1b[31m${s}\x1b[0m`;
const blue = (s) => `\x1b[34m${s}\x1b[0m`;
export const style = { dim, bold, green, red, blue };
export async function say(text, pause = 0) {
  process.stdout.write(redact(text) + "\n");
  if (pause) await sleep(pause);
}

// Mcp is a minimal Streamable HTTP client: JSON-RPC over POST /mcp, answers as
// JSON or SSE.
export class Mcp {
  constructor(base, key) {
    this.base = base.replace(/\/$/, "");
    this.key = key;
    this.seq = 0;
    this.sid = undefined;
    this.proto = undefined;
  }
  async rpc(method, params, notification = false) {
    const body = { jsonrpc: "2.0", method, params };
    if (!notification) body.id = ++this.seq;
    const headers = {
      authorization: `Bearer ${this.key}`,
      "content-type": "application/json",
      accept: "application/json, text/event-stream",
    };
    if (this.sid) headers["mcp-session-id"] = this.sid;
    if (this.proto) headers["mcp-protocol-version"] = this.proto;
    const res = await fetch(`${this.base}/mcp`, { method: "POST", headers, body: JSON.stringify(body) });
    this.sid ??= res.headers.get("mcp-session-id") ?? undefined;
    const text = await res.text();
    if (!res.ok) throw new Error(`MCP ${method}: HTTP ${res.status} ${text.slice(0, 300)}`);
    if (notification) return undefined;
    const messages = (res.headers.get("content-type") ?? "").includes("text/event-stream")
      ? text.split(/\r?\n\r?\n/).map((ev) => ev.split(/\r?\n/).filter((l) => l.startsWith("data:")).map((l) => l.slice(5).trimStart()).join("\n")).filter(Boolean).map((d) => JSON.parse(d))
      : [JSON.parse(text)];
    const reply = messages.find((m) => m.id === body.id);
    if (!reply) throw new Error(`MCP ${method}: no reply in ${text.slice(0, 300)}`);
    if (reply.error) throw new Error(`MCP ${method}: ${reply.error.message}`);
    return reply.result;
  }
  async init(client = "openbase-demos") {
    const r = await this.rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: client, version: "1.0.0" } });
    this.proto = r.protocolVersion;
    await this.rpc("notifications/initialized", {}, true);
    return r;
  }
  // call runs a tool and returns { text, images }; a tool error throws.
  async call(name, args = {}) {
    const r = await this.rpc("tools/call", { name, arguments: args });
    const text = (r.content ?? []).filter((c) => c.type === "text").map((c) => c.text).join("\n");
    const images = (r.content ?? []).filter((c) => c.type === "image");
    if (r.isError) throw new Error(`${name}: ${text}`);
    return { text, images };
  }
  async close() {
    if (!this.sid) return;
    await fetch(`${this.base}/mcp`, { method: "DELETE", headers: { authorization: `Bearer ${this.key}`, "mcp-session-id": this.sid } }).catch(() => {});
  }
}

// api calls the REST API with the project key.
export async function api(e, method, path, body) {
  const res = await fetch(e.OPENBASE_URL + path, {
    method,
    headers: { "X-BB-API-Key": e.OPENBASE_API_KEY, ...(body ? { "content-type": "application/json" } : {}) },
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${path}: HTTP ${res.status} ${text.slice(0, 300)}`);
  return text ? JSON.parse(text) : undefined;
}

// artifact downloads an artifact link (as printed by an MCP tool) to a file.
export async function artifact(e, link, file) {
  const url = new URL(link, e.OPENBASE_URL);
  const res = await fetch(e.OPENBASE_URL + url.pathname + url.search, { headers: { "X-BB-API-Key": e.OPENBASE_API_KEY } });
  if (!res.ok) throw new Error(`artifact ${url.pathname}: HTTP ${res.status}`);
  writeFileSync(file, Buffer.from(await res.arrayBuffer()));
  return file;
}

// links returns every artifact link in a tool's text, in order.
export const links = (text) => [...String(text).matchAll(/\S*\/v1\/x\/artifacts\/[^\s)]+/g)].map((m) => m[0]);

// dashboard opens a Chromium on the dashboard, signed in with the admin key
// (kept in sessionStorage, as the sign-in form does). headed windows go to
// the X display for screen captures; headless ones are for screenshots.
export async function dashboard(e, { headed = false, scale = 2, width = 1280, height = 800, x = 0, y = 0, url = "about:blank" } = {}) {
  const exe = process.env.DEMOS_CHROMIUM || chromium.executablePath();
  if (!headed) {
    const browser = await chromium.launch({ executablePath: exe, chromiumSandbox: false, env: { ...process.env, TZ: "UTC" } });
    const context = await browser.newContext({ viewport: { width, height }, deviceScaleFactor: scale });
    await context.addInitScript((key) => sessionStorage.setItem("openbase.adminKey", key), e.OPENBASE_ADMIN_KEY);
    return { browser, context, page: await context.newPage(), close: () => browser.close() };
  }
  // A headed window is a plain Chromium app window (no tab strip or address
  // bar) placed on the X display, driven over CDP.
  const profile = mkdtempSync(join(tmpdir(), "openbase-demos-chromium-"));
  const port = 18690 + Math.floor(Math.random() * 9);
  const proc = spawn(exe, [
    `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`, `--app=${url}`,
    `--window-position=${x},${y}`, `--window-size=${width},${height}`, `--force-device-scale-factor=${scale}`,
    "--no-first-run", "--no-default-browser-check", "--disable-infobars", "--hide-scrollbars", "--disable-features=Translate",
    "--password-store=basic", "--disable-dev-shm-usage",
    // Chromium refuses to run as root with its sandbox; demo hosts often are root.
    ...(process.getuid?.() === 0 ? ["--no-sandbox", "--test-type"] : []),
  ], { stdio: "ignore", detached: false, env: { ...process.env, TZ: "UTC" } });
  let browser;
  for (let i = 0; i < 100 && !browser; i++) {
    await sleep(100);
    browser = await chromium.connectOverCDP(`http://127.0.0.1:${port}`).catch(() => undefined);
  }
  if (!browser) {
    proc.kill("SIGKILL");
    throw new Error("headed Chromium did not start");
  }
  const context = browser.contexts()[0];
  await context.addInitScript((key) => sessionStorage.setItem("openbase.adminKey", key), e.OPENBASE_ADMIN_KEY);
  let page = context.pages()[0];
  for (let i = 0; i < 50 && !page; i++) {
    await sleep(100);
    page = context.pages()[0];
  }
  const close = async () => {
    await browser.close().catch(() => {});
    proc.kill("SIGKILL");
    rmSync(profile, { recursive: true, force: true });
  };
  return { browser, context, page, close };
}
