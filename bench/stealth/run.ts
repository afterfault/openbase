// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Stealth bench: the same checks with browserSettings.stealth off and on.
//
//   node bench/stealth/run.ts [fingerprint|detectors|sites|all]
//
// Settings: STATE_ENV (a bench/scripts/stack.sh env file) or OPENBASE_BASE_URL
// and OPENBASE_API_KEY; BENCH_ARMS, to compare stacks instead
// ("before=/path/env,after=/path/env": each a stack.sh env file, run in
// turn, alternating which goes first); BENCH_MODES, the stealth modes to
// run (default "off,on"); BENCH_PROXY, an http, https or socks5 URL with
// optional user:password, that both modes leave through (unset: direct);
// BENCH_EXIT, the name of a home exit of the key's project that both modes
// leave through instead (docs/home-exit.md);
// BENCH_SITES, a file of URLs to use instead of sites.txt; BENCH_WAIT_MS,
// how long a site may take to settle after load (default 8000);
// BENCH_LOCALE and BENCH_TIMEZONE, the locale and IANA time zone of where
// the sessions leave from, given to each session as its profile's (the way
// `openbase login` records them), since a direct exit has no stated geo.
//
// The detectors part opens public bot-detection and fingerprint-consistency
// pages and records their verdicts. The sites part loads each public page
// once per mode, never logs in and never submits anything, and records
// whether the site served the page, a challenge or a block. Rows go to bench/stealth/runs/<time>.jsonl; the
// summary tables print as Markdown.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { type Browser, chromium, type Page } from "playwright";

const here = dirname(fileURLToPath(import.meta.url));
const env: Record<string, string> = { ...(process.env as Record<string, string>) };
const readEnv = (file: string, into: Record<string, string>) => {
  for (const line of readFileSync(file, "utf8").trim().split("\n")) {
    const i = line.indexOf("=");
    if (i > 0) into[line.slice(0, i)] ??= line.slice(i + 1);
  }
  return into;
};
if (env.STATE_ENV) readEnv(env.STATE_ENV, env);
type Arm = { name: string; base: string; key: string };
const arms: Arm[] = env.BENCH_ARMS
  ? env.BENCH_ARMS.split(",").map((spec) => {
      const [name, file] = spec.split("=");
      const e = readEnv(file, {});
      return { name, base: e.OPENBASE_BASE_URL, key: e.OPENBASE_API_KEY };
    })
  : [{ name: "", base: env.OPENBASE_BASE_URL, key: env.OPENBASE_API_KEY }];
for (const a of arms) {
  if (!a.base || !a.key)
    throw new Error("set STATE_ENV, BENCH_ARMS, or OPENBASE_BASE_URL and OPENBASE_API_KEY");
}
const wait = Number(env.BENCH_WAIT_MS || 8000);
const part = process.argv[2] || "all";
type Mode = "off" | "on";
const modes = (env.BENCH_MODES || "off,on").split(",") as Mode[];
// A column of the tables: one stack (arm) in one mode.
type Col = { arm: Arm; mode: Mode; label: string };
const cols: Col[] = arms.flatMap((arm) =>
  modes.map((mode) => ({ arm, mode, label: arm.name ? `${arm.name} ${mode}` : `stealth ${mode}` })),
);
// rotate starts the columns at a different one each round, so no column
// always arrives first.
const rotate = <T>(list: T[], i: number) => list.map((_, j) => list[(i + j) % list.length]);
const header = (first: string) =>
  `| ${first} | ${cols.map((c) => c.label).join(" | ")} |\n|---|${cols.map(() => "---").join("|")}|`;

function proxies(): unknown {
  if (!env.BENCH_PROXY) return undefined;
  const u = new URL(env.BENCH_PROXY);
  const p: Record<string, string> = { type: "external", server: `${u.protocol}//${u.host}` };
  if (u.username) p.username = decodeURIComponent(u.username);
  if (u.password) p.password = decodeURIComponent(u.password);
  return [p];
}

const api = async (arm: Arm, path: string, init: RequestInit = {}) => {
  const r = await fetch(arm.base + path, {
    ...init,
    headers: {
      "X-BB-API-Key": arm.key,
      "content-type": "application/json",
      ...(init.headers || {}),
    },
  });
  const text = await r.text();
  if (!r.ok) throw new Error(`${path}: HTTP ${r.status} ${text.slice(0, 300)}`);
  return text ? JSON.parse(text) : {};
};

type Session = { id: string; browser: Browser; page: Page; mode: Mode; col: Col };

async function open(col: Col): Promise<Session> {
  const { arm, mode } = col;
  const browserSettings: Record<string, unknown> = { stealth: mode === "on" };
  if (env.BENCH_LOCALE || env.BENCH_TIMEZONE) {
    // One context per session: a context has one writer at a time.
    const c = await api(arm, "/v1/contexts", {
      method: "POST",
      body: JSON.stringify({ locale: env.BENCH_LOCALE, timezone: env.BENCH_TIMEZONE }),
    });
    browserSettings.context = { id: c.id };
  }
  // A busy host can fail a sandbox start; try three times before giving up.
  let s: any;
  for (let attempt = 1; ; attempt++) {
    try {
      s = await api(arm, "/v1/sessions", {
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
  return { id: s.id, browser, page, mode, col };
}

async function close(s: Session) {
  await s.browser.close().catch(() => {});
  await api(s.col.arm, `/v1/sessions/${s.id}`, {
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
    const gpu = (gl: any) => {
      const d = gl?.getExtension("WEBGL_debug_renderer_info");
      if (d) return String(gl.getParameter(d.UNMASKED_RENDERER_WEBGL));
      return !gl ? "no WebGL" : gl.isContextLost() ? "context lost" : "no renderer info";
    };
    const gl = document.createElement("canvas").getContext("webgl");
    // Read as a detection script does, at once.
    const renderer = gpu(gl);
    let perm = "";
    try {
      perm = (await navigator.permissions.query({ name: "notifications" as PermissionName })).state;
    } catch {
      perm = "error";
    }
    // A font is installed when text set in it measures differently from
    // the generic family it falls back to.
    const span = document.createElement("span");
    span.textContent = "mmmmmmmmmmlli1WQ@#";
    span.style.cssText = "position:absolute;font-size:48px;visibility:hidden";
    document.body.appendChild(span);
    const installed = (f: string) =>
      ["monospace", "sans-serif", "serif"].some((fb) => {
        span.style.fontFamily = fb;
        const plain = `${span.offsetWidth}x${span.offsetHeight}`;
        span.style.fontFamily = `"${f}", ${fb}`;
        return `${span.offsetWidth}x${span.offsetHeight}` !== plain;
      });
    const windowsFonts = ["Arial", "Times New Roman", "Courier New", "Calibri", "Cambria"].filter(
      installed,
    );
    const linuxFonts = [
      "Liberation Sans",
      "Liberation Serif",
      "Liberation Mono",
      "DejaVu Sans",
      "Noto Color Emoji",
      "Noto Sans CJK SC",
      "Arimo",
      "Cousine",
      "Carlito",
      "Ubuntu",
    ].filter(installed);
    span.remove();
    let voices = 0;
    try {
      voices = speechSynthesis.getVoices().length;
    } catch {}
    // Console serialisation runs page code only while a CDP client
    // listens: Chromium formats a logged error's stack
    // (Error.prepareStackTrace) and reads its name.
    let reads = 0;
    const prev = (Error as any).prepareStackTrace;
    (Error as any).prepareStackTrace = () => {
      reads++;
      return "";
    };
    const e = new Error("x");
    Object.defineProperty(e, "name", {
      get: () => {
        reads++;
        return "Error";
      },
    });
    console.debug(e);
    await new Promise((r) => setTimeout(r, 300));
    (Error as any).prepareStackTrace = prev;
    // What a worker and a frame read, to compare with the page.
    const probe =
      "const c = new OffscreenCanvas(1, 1).getContext('webgl');" +
      "const d = c && c.getExtension('WEBGL_debug_renderer_info');" +
      "postMessage({ platform: navigator.platform, ua: navigator.userAgent, cores: navigator.hardwareConcurrency," +
      " renderer: d ? String(c.getParameter(d.UNMASKED_RENDERER_WEBGL)) : '' });";
    const worker: any = await new Promise((res) => {
      try {
        const wk = new Worker(URL.createObjectURL(new Blob([probe], { type: "text/javascript" })));
        wk.onmessage = (m) => res(m.data);
        wk.onerror = () => res(null);
        setTimeout(() => res(null), 5000);
      } catch {
        res(null);
      }
    });
    const f = document.createElement("iframe");
    f.srcdoc = "<p>frame</p>";
    document.body.appendChild(f);
    await new Promise((r) => {
      f.onload = r;
      setTimeout(r, 3000);
    });
    const fw = f.contentWindow as any;
    const frame = fw
      ? {
          platform: fw.navigator.platform,
          ua: fw.navigator.userAgent,
          cores: fw.navigator.hardwareConcurrency,
          renderer: gpu(fw.document.createElement("canvas").getContext("webgl")),
        }
      : null;
    f.remove();
    return {
      ua: navigator.userAgent,
      platform: navigator.platform,
      webdriver: navigator.webdriver,
      brands: (n.userAgentData?.brands || []).map((b: any) => b.brand),
      plugins: navigator.plugins.length,
      mimeTypes: navigator.mimeTypes.length,
      chrome: typeof w.chrome === "object" && w.chrome !== null,
      notification: typeof Notification === "undefined" ? "none" : Notification.permission,
      permission: perm,
      renderer,
      cores: navigator.hardwareConcurrency,
      memory: n.deviceMemory,
      screen: [screen.width, screen.height, screen.availWidth, screen.availHeight],
      window: [outerWidth, outerHeight, innerWidth, innerHeight, screenX, screenY],
      dpr: devicePixelRatio,
      timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
      languages: navigator.languages,
      locale: Intl.DateTimeFormat().resolvedOptions().locale,
      windowsFonts,
      linuxFonts,
      voices,
      cdpReads: reads,
      worker,
      frame,
    };
  });

const same = (f: any, o: any) =>
  !!o &&
  o.platform === f.platform &&
  o.ua === f.ua &&
  o.cores === f.cores &&
  o.renderer === f.renderer;

type Signal = { name: string; pass: (f: any) => boolean };
const signals: Signal[] = [
  { name: "navigator.webdriver is false", pass: (f) => f.webdriver === false },
  { name: "user agent has no HeadlessChrome", pass: (f) => !/Headless/i.test(f.ua) },
  { name: "Client Hints brand is Google Chrome", pass: (f) => f.brands.includes("Google Chrome") },
  {
    name: "navigator.platform matches the user agent's OS",
    pass: (f) =>
      /Windows/.test(f.ua)
        ? f.platform === "Win32"
        : /Linux/.test(f.ua)
          ? /Linux/.test(f.platform)
          : true,
  },
  { name: "plugins and mimeTypes present", pass: (f) => f.plugins > 0 && f.mimeTypes > 0 },
  { name: "window.chrome present", pass: (f) => f.chrome },
  {
    name: "Notification matches permissions.query",
    pass: (f) => (f.notification === "default" ? "prompt" : f.notification) === f.permission,
  },
  {
    name: "WebGL renderer is not SwiftShader",
    pass: (f) => /^ANGLE \(/.test(f.renderer) && !/SwiftShader/i.test(f.renderer),
  },
  { name: "worker matches the page (platform, UA, cores, GPU)", pass: (f) => same(f, f.worker) },
  { name: "iframe matches the page (platform, UA, cores, GPU)", pass: (f) => same(f, f.frame) },
  {
    name: "cores and memory plausible for a desktop",
    pass: (f) => f.cores >= 2 && f.cores <= 16 && [2, 4, 8, 16, 32].includes(f.memory),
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
  {
    name: "Windows core fonts present (Arial, Times New Roman, Courier New)",
    pass: (f) =>
      ["Arial", "Times New Roman", "Courier New"].every((x) => f.windowsFonts.includes(x)),
  },
  { name: "no Linux-only fonts by name", pass: (f) => f.linuxFonts.length === 0 },
  { name: "speech voices present", pass: (f) => f.voices > 0 },
  { name: "no CDP console serialisation (Runtime.enable)", pass: (f) => f.cdpReads === 0 },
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
    // The worker section: the GPU and user agent CreepJS read in a worker.
    const worker = text.slice(text.search(/WorkerGlobalScope/));
    out.creepWorkerGPU = worker.match(/gpu:\s*\n[^\n]*\n([^\n]*)/)?.[1] ?? null;
    out.creepWorkerUA = worker.match(/Mozilla\/5\.0 \(([^)]*)\)/)?.[1] ?? null;
  } catch (e) {
    out.creepError = String(e).slice(0, 200);
  }
  return out;
}

// lineAfter and lineBefore read a labelled value from a page's text: the
// first non-empty line after (or before) the line that is the label.
const lines = (t: string) =>
  t
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);
const lineAfter = (t: string, label: string) => {
  const l = lines(t);
  const i = l.indexOf(label);
  return i >= 0 ? (l[i + 1] ?? "") : "";
};
const lineBefore = (t: string, label: string) => {
  const l = lines(t);
  const i = l.indexOf(label);
  return i > 0 ? l[i - 1] : "";
};

// Public detection pages and how to read their verdict: "pass" when the
// page finds nothing, else what it flags; undefined while the page is still
// working it out.
// final is set on the last read, when a page that never finished should
// still report what it has.
type Detector = {
  name: string;
  url: string;
  read: (text: string, final?: boolean) => string | undefined;
};
const detectors: Detector[] = [
  {
    name: "rebrowser-bot-detector",
    url: "https://bot-detector.rebrowser.net/",
    read: (t) => {
      if (!/\bheadless\t/.test(t)) return undefined;
      // A test's row: its colour, its name, then a tab.
      const flagged = [...t.matchAll(/^(\u{1F534}|\u{1F7E1})\s*(\w+)\t/gmu)].map((m) => m[2]);
      return flagged.length ? flagged.join(", ") : "pass";
    },
  },
  {
    name: "deviceandbrowserinfo.com are_you_a_bot",
    url: "https://deviceandbrowserinfo.com/are_you_a_bot",
    read: (t) => {
      if (!/"isBot":\s*(true|false)/.test(t)) return undefined;
      const flagged = [...t.matchAll(/"(\w+)":\s*true/g)]
        .map((m) => m[1])
        .filter((k) => k !== "isBot");
      return /"isBot":\s*true/.test(t) ? `bot: ${flagged.join(", ")}` : "pass";
    },
  },
  {
    name: "BrowserScan bot detection",
    url: "https://www.browserscan.net/bot-detection",
    read: (t) => {
      // The verdict follows the label once the tests have run; before that
      // the label is followed by the list of tests.
      const verdict = lineAfter(t, "Test Results:");
      if (!verdict || verdict === "Webdriver") return undefined;
      return verdict === "Normal" ? "pass" : verdict;
    },
  },
  {
    name: "Pixelscan fingerprint check",
    url: "https://pixelscan.net/fingerprint-check",
    read: (t, final) => {
      const fp = lineBefore(t, "Fingerprint");
      const bot = lineBefore(t, "Bot check");
      if (!fp || !bot || (!final && /collecting|scanning/i.test(fp + bot))) return undefined;
      const ok =
        /consisten|authentic|no masking/i.test(fp) &&
        !/inconsisten|masking detected/i.test(fp) &&
        /no automated/i.test(bot);
      return ok ? "pass" : `fingerprint: ${fp}; bot: ${bot}`;
    },
  },
  {
    name: "Fingerprint bot demo",
    url: "https://demo.fingerprint.com/playground",
    read: (t) => {
      if (!lineAfter(t, "Bot") || !lineAfter(t, "Virtual Machine")) return undefined;
      const flagged = ["Bot", "Browser Tampering", "Developer Tools", "Virtual Machine"].filter(
        (label) => !/^Not detected/i.test(lineAfter(t, label)),
      );
      return flagged.length ? flagged.join(", ") : "pass";
    },
  },
];

// runDetectors opens each detector in the session's page, as a person
// would in their one tab, and waits up to a minute for its verdict. Each page's text is kept next to the rows
// file, to check a verdict by hand.
async function runDetectors(s: Session, round: number) {
  const out: Record<string, string> = {};
  const dir = runFile.replace(/\.jsonl$/, "");
  mkdirSync(dir, { recursive: true });
  for (const [i, d] of detectors.entries()) {
    const page = s.page;
    let text = "";
    try {
      await page.goto(d.url, { waitUntil: "load", timeout: 60_000 });
      let verdict: string | undefined;
      for (let waited = 0; verdict === undefined && waited < 60_000; waited += 2000) {
        await page.waitForTimeout(2000);
        text = await page.evaluate(() => document.body.innerText || "");
        verdict = d.read(text);
      }
      out[d.name] = verdict ?? d.read(text, true) ?? "no verdict in 60 s";
    } catch (e) {
      out[d.name] = `error: ${String(e).split("\n")[0].slice(0, 80)}`;
    } finally {
      writeFileSync(join(dir, `${s.col.label.replace(/\W+/g, "-")}-r${round}-${i}.txt`), text);
    }
  }
  return out;
}

const blockTitle =
  /access denied|attention required|just a moment|pardon our interruption|robot or human|are you a robot|request blocked|forbidden|not available|bot detected|security check|verify you are human|one more step/i;

async function loadSite(s: Session, url: string) {
  const page = await s.page.context().newPage();
  const row: Record<string, unknown> = { url, mode: s.mode, col: s.col.label };
  try {
    const resp = await page.goto(url, { waitUntil: "domcontentloaded", timeout: 45_000 });
    row.status = resp?.status() ?? 0;
    await page.waitForLoadState("load", { timeout: wait }).catch(() => {});
    await page.waitForTimeout(wait);
    row.title = (await page.title()).slice(0, 120);
    const list = await api(s.col.arm, `/v1/x/sessions/${s.id}/challenges`);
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

const rounds = Number(env.BENCH_ROUNDS || 1);

// tally is a table cell: pass or fail for one round, passes/rounds for more.
const tally = (results: boolean[]) =>
  results.length === 0
    ? "n/a"
    : rounds === 1
      ? results[0]
        ? "pass"
        : "fail"
      : `${results.filter(Boolean).length}/${results.length}`;

if (part === "fingerprint" || part === "all") {
  const results: Record<string, any[]> = Object.fromEntries(cols.map((c) => [c.label, []]));
  for (let r = 0; r < rounds; r++) {
    for (const col of rotate(cols, r)) {
      let res: any;
      try {
        const s = await open(col);
        try {
          res = await fingerprintPages(s);
        } finally {
          await close(s);
        }
      } catch (e) {
        res = { error: String(e).split("\n")[0].slice(0, 200) };
      }
      results[col.label].push(res);
      rows.push({ part: "fingerprint", col: col.label, mode: col.mode, round: r, via, ...res });
      save();
      console.error(`fingerprint ${col.label} round ${r}`);
    }
  }
  console.log(header("Signal"));
  for (const sig of signals) {
    const cell = (c: Col) =>
      tally(results[c.label].filter((x) => x?.facts).map((x) => sig.pass(x.facts)));
    console.log(`| ${sig.name} | ${cols.map(cell).join(" | ")} |`);
  }
  const each = (c: Col, f: (x: any) => unknown) =>
    results[c.label].map((x) => f(x) ?? "n/a").join(", ");
  console.log(
    `| bot.sannysoft.com rows failed or warned | ${cols.map((c) => each(c, (x) => x.sannysoftFailed?.length)).join(" | ")} |`,
  );
  console.log(
    `| CreepJS "like headless" | ${cols.map((c) => each(c, (x) => (x.creepHeadless ?? "n/a") + "%")).join(" | ")} |`,
  );
  console.log(
    `| CreepJS worker GPU | ${cols.map((c) => each(c, (x) => x.creepWorkerGPU)).join(" | ")} |`,
  );
  console.log(
    `| CreepJS worker user agent | ${cols.map((c) => each(c, (x) => x.creepWorkerUA)).join(" | ")} |`,
  );
}

if (part === "detectors" || part === "all") {
  const results: Record<string, Record<string, string>[]> = Object.fromEntries(
    cols.map((c) => [c.label, []]),
  );
  for (let r = 0; r < rounds; r++) {
    for (const col of rotate(cols, r)) {
      let res: Record<string, string>;
      try {
        const s = await open(col);
        try {
          res = await runDetectors(s, r);
        } finally {
          await close(s);
        }
      } catch (e) {
        res = { error: String(e).split("\n")[0].slice(0, 200) };
      }
      results[col.label].push(res);
      rows.push({ part: "detectors", col: col.label, mode: col.mode, round: r, via, ...res });
      save();
      console.error(`detectors ${col.label} round ${r}: ${JSON.stringify(res)}`);
    }
  }
  console.log("\n" + header("Detector"));
  for (const d of detectors) {
    const cell = (c: Col) => results[c.label].map((x) => x[d.name] ?? x.error ?? "n/a").join("; ");
    console.log(`| ${d.name} | ${cols.map(cell).join(" | ")} |`);
  }
}

if (part === "sites" || part === "all") {
  const list = readFileSync(env.BENCH_SITES || join(here, "sites.txt"), "utf8")
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l && !l.startsWith("#"));
  for (let r = 0; r < rounds; r++) {
    for (const [i, url] of list.entries()) {
      // Rotate which column goes first, so none always arrives first.
      for (const col of rotate(cols, i + r)) {
        // A new session for each load: every site sees a first visit, with
        // no cookies from the sites before it.
        let row: Record<string, unknown>;
        try {
          const s = await open(col);
          try {
            row = await loadSite(s, url);
          } finally {
            await close(s);
          }
        } catch (e) {
          row = {
            url,
            mode: col.mode,
            col: col.label,
            outcome: "error",
            error: String(e).split("\n")[0].slice(0, 200),
          };
        }
        rows.push({ part: "sites", via, round: r, ...row });
        save();
        console.error(
          `${col.label} ${url} ${row.outcome} ${row.status ?? ""} ${row.title ?? row.error ?? ""}`,
        );
      }
    }
  }
  const sites = rows.filter((r) => r.part === "sites");
  const count = (c: Col, o: string) =>
    sites.filter((r) => r.col === c.label && r.outcome === o).length;
  console.log("\n" + header("Outcome"));
  for (const o of ["ok", "ok+widget", "challenge", "blocked", "error"]) {
    console.log(`| ${o} | ${cols.map((c) => count(c, o)).join(" | ")} |`);
  }
  console.log("\n" + header("Site"));
  for (const url of list) {
    const cell = (c: Col) =>
      sites
        .filter((x) => x.url === url && x.col === c.label)
        .map((x) => `${x.outcome} (${x.status ?? "-"})`)
        .join(", ");
    console.log(
      `| ${new URL(url).host}${new URL(url).pathname === "/" ? "" : new URL(url).pathname} | ${cols.map(cell).join(" | ")} |`,
    );
  }
}
console.error(`rows: ${runFile}`);
