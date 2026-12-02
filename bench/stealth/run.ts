// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Stealth bench: the same checks with browserSettings.stealth off and on.
//
//   node bench/stealth/run.ts [fingerprint|sites|all]
//
// Settings: STATE_ENV (a bench/scripts/stack.sh env file) or OPENBASE_BASE_URL
// and OPENBASE_API_KEY; BENCH_PROXY, an http, https or socks5 URL with
// optional user:password, that both modes leave through (unset: direct);
// BENCH_EXIT, the name of a home exit of the key's project that both modes
// leave through instead (docs/home-exit.md);
// BENCH_SITES, a file of URLs to use instead of sites.txt; BENCH_WAIT_MS,
// how long a site may take to settle after load (default 8000);
// BENCH_LOCALE and BENCH_TIMEZONE, the locale and IANA time zone of where
// the sessions leave from, given to each session as its profile's (the way
// `openbase login` records them), since a direct exit has no stated geo.
//
// The sites part loads each public page once per mode, never logs in and
// never submits anything, and records whether the site served the page, a
// challenge or a block. Rows go to bench/stealth/runs/<time>.jsonl; the
// summary tables print as Markdown.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { type Browser, chromium, type Page } from "playwright";

const here = dirname(fileURLToPath(import.meta.url));
const env: Record<string, string> = { ...(process.env as Record<string, string>) };
if (process.env.STATE_ENV) {
  for (const line of readFileSync(process.env.STATE_ENV, "utf8").trim().split("\n")) {
    const i = line.indexOf("=");
    if (i > 0) env[line.slice(0, i)] ??= line.slice(i + 1);
  }
}
const base = env.OPENBASE_BASE_URL;
const key = env.OPENBASE_API_KEY;
if (!base || !key) throw new Error("set STATE_ENV, or OPENBASE_BASE_URL and OPENBASE_API_KEY");
const wait = Number(env.BENCH_WAIT_MS || 8000);
const part = process.argv[2] || "all";
const modes = ["off", "on"] as const;
type Mode = (typeof modes)[number];

function proxies(): unknown {
  if (!env.BENCH_PROXY) return undefined;
  const u = new URL(env.BENCH_PROXY);
  const p: Record<string, string> = { type: "external", server: `${u.protocol}//${u.host}` };
  if (u.username) p.username = decodeURIComponent(u.username);
  if (u.password) p.password = decodeURIComponent(u.password);
  return [p];
}

const api = async (path: string, init: RequestInit = {}) => {
  const r = await fetch(base + path, {
    ...init,
    headers: { "X-BB-API-Key": key, "content-type": "application/json", ...(init.headers || {}) },
  });
  const text = await r.text();
  if (!r.ok) throw new Error(`${path}: HTTP ${r.status} ${text.slice(0, 300)}`);
  return text ? JSON.parse(text) : {};
};

type Session = { id: string; browser: Browser; page: Page; mode: Mode };

async function open(mode: Mode): Promise<Session> {
  const browserSettings: Record<string, unknown> = { stealth: mode === "on" };
  if (env.BENCH_LOCALE || env.BENCH_TIMEZONE) {
    // One context per session: a context has one writer at a time.
    const c = await api("/v1/contexts", {
      method: "POST",
      body: JSON.stringify({ locale: env.BENCH_LOCALE, timezone: env.BENCH_TIMEZONE }),
    });
    browserSettings.context = { id: c.id };
  }
  // A busy host can fail a sandbox start; try three times before giving up.
  let s: any;
  for (let attempt = 1; ; attempt++) {
    try {
      s = await api("/v1/sessions", {
        method: "POST",
        body: JSON.stringify({
          browserSettings,
          proxies: proxies(),
          egress: env.BENCH_EXIT ? { exit: env.BENCH_EXIT } : undefined,
        }),
      });
      break;
    } catch (e) {
      if (attempt === 3 || !/HTTP 503/.test(String(e))) throw e;
      await new Promise((r) => setTimeout(r, 10_000 * attempt));
    }
  }
  const browser = await chromium.connectOverCDP(s.connectUrl, { timeout: 180_000 });
  const ctx = browser.contexts()[0];
  const page = ctx.pages()[0] ?? (await ctx.newPage());
  return { id: s.id, browser, page, mode };
}

async function close(s: Session) {
  await s.browser.close().catch(() => {});
  await api(`/v1/sessions/${s.id}`, {
    method: "POST",
    body: JSON.stringify({ status: "REQUEST_RELEASE" }),
  }).catch(() => {});
}

// What a page can read about the browser. Run on a real https page so
// secure-context APIs are present.
const facts = (p: Page) =>
  p.evaluate(async () => {
    const w = window as any;
    const n = navigator as any;
    const gl = document.createElement("canvas").getContext("webgl");
    const dbg = gl?.getExtension("WEBGL_debug_renderer_info");
    let perm = "";
    try {
      perm = (await navigator.permissions.query({ name: "notifications" as PermissionName })).state;
    } catch {
      perm = "error";
    }
    const fonts = [
      "Arial",
      "Helvetica",
      "Times New Roman",
      "Courier New",
      "Verdana",
      "Georgia",
      "DejaVu Sans",
      "Liberation Sans",
      "Noto Sans",
      "Ubuntu",
      "Roboto",
      "Noto Color Emoji",
    ].filter((f) => document.fonts.check(`12px "${f}"`));
    let voices = 0;
    try {
      voices = speechSynthesis.getVoices().length;
    } catch {}
    // Console serialisation reads getters only while a CDP client listens.
    w.__hits = [];
    const e = new Error("x");
    Object.defineProperty(e, "stack", {
      get: () => {
        w.__hits.push("stack");
        return "";
      },
    });
    console.debug(e);
    await new Promise((r) => setTimeout(r, 300));
    return {
      ua: navigator.userAgent,
      webdriver: navigator.webdriver,
      brands: (n.userAgentData?.brands || []).map((b: any) => b.brand),
      plugins: navigator.plugins.length,
      mimeTypes: navigator.mimeTypes.length,
      chrome: typeof w.chrome === "object" && w.chrome !== null,
      notification: typeof Notification === "undefined" ? "none" : Notification.permission,
      permission: perm,
      renderer: dbg ? String(gl!.getParameter(dbg.UNMASKED_RENDERER_WEBGL)) : "",
      screen: [screen.width, screen.height, screen.availWidth, screen.availHeight],
      window: [outerWidth, outerHeight, innerWidth, innerHeight, screenX, screenY],
      timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
      languages: navigator.languages,
      locale: Intl.DateTimeFormat().resolvedOptions().locale,
      fonts: fonts.length,
      voices,
      cdpHits: w.__hits.length,
    };
  });

type Signal = { name: string; pass: (f: any) => boolean };
const signals: Signal[] = [
  { name: "navigator.webdriver is false", pass: (f) => f.webdriver === false },
  { name: "user agent has no HeadlessChrome", pass: (f) => !/Headless/i.test(f.ua) },
  { name: "Client Hints brand is Google Chrome", pass: (f) => f.brands.includes("Google Chrome") },
  { name: "plugins and mimeTypes present", pass: (f) => f.plugins > 0 && f.mimeTypes > 0 },
  { name: "window.chrome present", pass: (f) => f.chrome },
  {
    name: "Notification matches permissions.query",
    pass: (f) => (f.notification === "default" ? "prompt" : f.notification) === f.permission,
  },
  {
    name: "WebGL renderer is not SwiftShader",
    pass: (f) => f.renderer !== "" && !/SwiftShader/i.test(f.renderer),
  },
  {
    name: "screen is a desktop screen holding the window",
    pass: (f) =>
      f.screen[0] >= 1280 &&
      f.screen[0] >= f.window[0] &&
      f.screen[3] >= f.window[1] &&
      f.screen[3] < f.screen[1] &&
      f.window[0] >= f.window[2] &&
      f.window[1] > f.window[3],
  },
  {
    name: "window inside the screen",
    pass: (f) => f.window[4] >= 0 && f.window[5] >= 0 && f.window[4] + f.window[0] <= f.screen[0],
  },
  {
    name: "languages match the locale",
    pass: (f) => f.languages[0]?.split("-")[0] === f.locale.split("-")[0],
  },
  { name: "time zone is not UTC", pass: (f) => f.timezone !== "UTC" && f.timezone !== "Etc/UTC" },
  { name: "common fonts present (4 or more)", pass: (f) => f.fonts >= 4 },
  { name: "speech voices present", pass: (f) => f.voices > 0 },
  { name: "no CDP console-getter leak", pass: (f) => f.cdpHits === 0 },
];

async function fingerprintPages(s: Session) {
  const out: Record<string, unknown> = {};
  await s.page.goto("https://example.com/", { waitUntil: "load", timeout: 45_000 });
  out.facts = await facts(s.page);
  try {
    await s.page.goto("https://bot.sannysoft.com/", { waitUntil: "load", timeout: 45_000 });
    await s.page.waitForTimeout(4000);
    out.sannysoftFailed = await s.page.evaluate(() =>
      [...document.querySelectorAll("td.failed, td.warn")].map((td) => {
        const row = td.closest("tr");
        return (row?.querySelector("td")?.textContent || "").trim().slice(0, 60);
      }),
    );
  } catch (e) {
    out.sannysoftError = String(e).slice(0, 200);
  }
  try {
    await s.page.goto("https://abrahamjuliot.github.io/creepjs/", {
      waitUntil: "load",
      timeout: 60_000,
    });
    await s.page.waitForTimeout(12_000);
    const text: string = await s.page.evaluate(() => document.body.innerText || "");
    const m = text.match(/(\d+(?:\.\d+)?)%\s*like headless/i);
    out.creepHeadless = m ? Number(m[1]) : null;
    const st = text.match(/(\d+(?:\.\d+)?)%\s*stealth/i);
    out.creepStealth = st ? Number(st[1]) : null;
  } catch (e) {
    out.creepError = String(e).slice(0, 200);
  }
  return out;
}

const blockTitle =
  /access denied|attention required|just a moment|pardon our interruption|robot or human|are you a robot|request blocked|forbidden|not available|bot detected|security check|verify you are human|one more step/i;

async function loadSite(s: Session, url: string) {
  const page = await s.page.context().newPage();
  const row: Record<string, unknown> = { url, mode: s.mode };
  try {
    const resp = await page.goto(url, { waitUntil: "domcontentloaded", timeout: 45_000 });
    row.status = resp?.status() ?? 0;
    await page.waitForLoadState("load", { timeout: wait }).catch(() => {});
    await page.waitForTimeout(wait);
    row.title = (await page.title()).slice(0, 120);
    const list = await api(`/v1/x/sessions/${s.id}/challenges`);
    const here = (list.challenges || []).filter((c: any) => {
      try {
        return new URL(c.url).host === new URL(page.url()).host;
      } catch {
        return false;
      }
    });
    row.challenges = here.map((c: any) => `${c.vendor}:${c.kind}`);
    const status = row.status as number;
    const blocked = status === 403 || status === 429 || blockTitle.test(String(row.title));
    const interstitial = here.some((c: any) => c.kind === "interstitial" || c.kind === "puzzle");
    row.outcome = interstitial
      ? "challenge"
      : blocked
        ? "blocked"
        : status >= 200 && status < 400
          ? "ok"
          : "error";
    if (row.outcome === "ok" && here.length) row.outcome = "ok+widget";
  } catch (e) {
    row.outcome = "error";
    row.error = String(e).split("\n")[0].slice(0, 200);
  } finally {
    await page.close().catch(() => {});
  }
  return row;
}

const rows: Record<string, unknown>[] = [];
const runDir = join(here, "runs");
mkdirSync(runDir, { recursive: true });
const runFile = join(runDir, `${new Date().toISOString().replace(/[:.]/g, "-")}.jsonl`);
const save = () => writeFileSync(runFile, rows.map((r) => JSON.stringify(r)).join("\n") + "\n");
const via = env.BENCH_EXIT ? "exit" : env.BENCH_PROXY ? "proxy" : "direct";

if (part === "fingerprint" || part === "all") {
  const results: Record<Mode, any> = {} as any;
  for (const mode of modes) {
    const s = await open(mode);
    try {
      results[mode] = await fingerprintPages(s);
    } finally {
      await close(s);
    }
    rows.push({ part: "fingerprint", mode, via, ...results[mode] });
    save();
  }
  console.log("| Signal | Stealth off | Stealth on |\n|---|---|---|");
  for (const sig of signals) {
    const cell = (m: Mode) =>
      results[m]?.facts ? (sig.pass(results[m].facts) ? "pass" : "fail") : "n/a";
    console.log(`| ${sig.name} | ${cell("off")} | ${cell("on")} |`);
  }
  const sanny = (m: Mode) => results[m]?.sannysoftFailed?.length ?? "n/a";
  const creep = (m: Mode) => (results[m]?.creepHeadless ?? "n/a") + "%";
  console.log(`| bot.sannysoft.com rows failed or warned | ${sanny("off")} | ${sanny("on")} |`);
  console.log(`| CreepJS "like headless" | ${creep("off")} | ${creep("on")} |`);
}

if (part === "sites" || part === "all") {
  const list = readFileSync(env.BENCH_SITES || join(here, "sites.txt"), "utf8")
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l && !l.startsWith("#"));
  for (const [i, url] of list.entries()) {
    // Alternate which mode goes first, so neither always arrives second.
    const order: Mode[] = i % 2 ? ["on", "off"] : ["off", "on"];
    for (const mode of order) {
      // A new session for each load: every site sees a first visit, with
      // no cookies from the sites before it.
      let row: Record<string, unknown>;
      try {
        const s = await open(mode);
        try {
          row = await loadSite(s, url);
        } finally {
          await close(s);
        }
      } catch (e) {
        row = { url, mode, outcome: "error", error: String(e).split("\n")[0].slice(0, 200) };
      }
      rows.push({ part: "sites", via, ...row });
      save();
      console.error(
        `${mode} ${url} ${row.outcome} ${row.status ?? ""} ${row.title ?? row.error ?? ""}`,
      );
    }
  }
  const sites = rows.filter((r) => r.part === "sites");
  const count = (m: Mode, o: string) => sites.filter((r) => r.mode === m && r.outcome === o).length;
  console.log("\n| Outcome | Stealth off | Stealth on |\n|---|---|---|");
  for (const o of ["ok", "ok+widget", "challenge", "blocked", "error"]) {
    console.log(`| ${o} | ${count("off", o)} | ${count("on", o)} |`);
  }
  console.log("\n| Site | Stealth off | Stealth on |\n|---|---|---|");
  for (const url of list) {
    const r = (m: Mode) => sites.find((x) => x.url === url && x.mode === m);
    const cell = (m: Mode) => `${r(m)?.outcome} (${r(m)?.status ?? "-"})`;
    console.log(`| ${new URL(url).host} | ${cell("off")} | ${cell("on")} |`);
  }
}
console.error(`rows: ${runFile}`);
