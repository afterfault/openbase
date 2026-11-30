// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Performance runs. Each metric appends one JSON line with its samples and a
// p50/p95/p99 summary. The machine spec and commit go in an "env" line first.
import { execFile } from "node:child_process";
import { appendFileSync, mkdirSync, readdirSync, readFileSync } from "node:fs";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { promisify } from "node:util";
import { countTokens } from "gpt-tokenizer";
import jpeg from "jpeg-js";
import { liveWsUrl } from "./cases.ts";
import { Cdp } from "./cdp.ts";
import { commandRtt, commands } from "./cmdrtt.ts";
import { gitCommit, machineSpec } from "./env.ts";
import type { Fixture } from "./fixture.ts";
import { minSamples } from "./gate.ts";
import { evaluate, navigate, type PageCdp, sleep, until } from "./harness.ts";
import type { Provider, Session, SessionOptions } from "./providers.ts";
import { redact } from "./redact.ts";
import { summarize } from "./stats.ts";

const exec = promisify(execFile);

export type PerfRow = {
  kind: "perf";
  run: string;
  provider: string;
  metric: string;
  unit: string;
  summary?: ReturnType<typeof summarize>;
  value?: number | string | boolean | null;
  samples?: number[];
  params?: Record<string, unknown>;
  errors?: number;
  note?: string;
  commit: string;
  at: string;
};

type Opts = { out: string; quick: boolean; only?: string[]; runId: string };
type Emit = (row: Omit<PerfRow, "kind" | "run" | "provider" | "commit" | "at">) => void;

/** MemAvailable on this host, in GiB. */
export function hostAvailableGiB(): number {
  try {
    const m = readFileSync("/proc/meminfo", "utf8").match(/MemAvailable:\s+(\d+)/);
    return m ? Number(m[1]) / 2 ** 20 : Number.POSITIVE_INFINITY;
  } catch {
    return Number.POSITIVE_INFINITY;
  }
}

async function connectPage(s: Session): Promise<PageCdp> {
  const cdp = await Cdp.connect(s.connectUrl);
  const { sessionId, targetId } = await cdp.attachPage();
  await cdp.send("Page.enable", {}, sessionId);
  return { cdp, sid: sessionId, targetId };
}

async function closeAll(sessions: Session[]) {
  await Promise.all(sessions.map((s) => s.release().catch(() => {})));
}

// ---- resource sampling -------------------------------------------------

type Usage = { memMiB: number; chromiumMemMiB?: number; cpuPct: number };

/**
 * Root PID of one OpenBase session's container, found by its session label.
 * Its process tree (agent, Xvfb, Chromium) is measured with the same PSS and
 * CPU-tick method as a local Chromium tree, so the two providers compare.
 */
async function containerPid(sessionId: string): Promise<number | undefined> {
  const network = process.env.BENCH_SESSION_NETWORK ?? "openbase-sessions-evals";
  const id = (
    await exec("docker", [
      "ps",
      "-q",
      "--filter",
      "label=openbase.session_id=" + sessionId,
      "--filter",
      "label=openbase.network=" + network,
    ])
  ).stdout.trim();
  if (!id || id.includes("\n")) return undefined;
  const pid = Number((await exec("docker", ["inspect", "-f", "{{.State.Pid}}", id])).stdout.trim());
  return pid > 0 ? pid : undefined;
}

function processTree(root: number): number[] {
  const children = new Map<number, number[]>();
  for (const d of readdirSync("/proc")) {
    if (!/^\d+$/.test(d)) continue;
    try {
      const stat = readFileSync("/proc/" + d + "/stat", "utf8");
      const ppid = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]);
      const list = children.get(ppid) ?? [];
      list.push(Number(d));
      children.set(ppid, list);
    } catch {
      // process exited
    }
  }
  const out: number[] = [];
  const walk = (p: number) => {
    out.push(p);
    for (const c of children.get(p) ?? []) walk(c);
  };
  walk(root);
  return out;
}

function cpuTicks(pids: number[]): number {
  let t = 0;
  for (const pid of pids) {
    try {
      const f =
        readFileSync("/proc/" + pid + "/stat", "utf8")
          .slice(0)
          .split(") ")[1]
          ?.split(" ") ?? [];
      t += Number(f[11]) + Number(f[12]);
    } catch {
      // gone
    }
  }
  return t;
}

const isChromium = (pid: number) => {
  try {
    return readFileSync("/proc/" + pid + "/comm", "utf8").startsWith("chrom");
  } catch {
    return false;
  }
};

function pssMiB(pids: number[]): number {
  let kb = 0;
  for (const pid of pids) {
    try {
      const m = readFileSync("/proc/" + pid + "/smaps_rollup", "utf8").match(/Pss:\s+(\d+)/);
      if (m) kb += Number(m[1]);
    } catch {
      // gone
    }
  }
  return kb / 1024;
}

/**
 * Per-session memory and CPU% over a window, from each session's process
 * tree: PSS (shared pages split between the processes that map them) of the
 * whole tree and of its Chromium processes alone, and CPU ticks.
 */
async function processUsage(pids: number[], windowMs = 5000): Promise<Usage[]> {
  const trees = pids.map(processTree);
  const before = trees.map(cpuTicks);
  await sleep(windowMs);
  return trees.map((t, i) => ({
    memMiB: pssMiB(t),
    chromiumMemMiB: pssMiB(t.filter(isChromium)),
    cpuPct: ((cpuTicks(t) - (before[i] as number)) / 100 / (windowMs / 1000)) * 100,
  }));
}

/** Same method for both providers; another provider has no process to measure. */
async function usage(p: Provider, sessions: Session[]): Promise<Usage[]> {
  if (p.name === "local")
    return processUsage(sessions.map((s) => s.pid).filter((x): x is number => !!x));
  if (p.name === "openbase") {
    const pids = await Promise.all(sessions.map((s) => containerPid(s.id).catch(() => undefined)));
    return processUsage(pids.filter((x): x is number => !!x));
  }
  return [];
}

// ---- metrics -----------------------------------------------------------

async function createToFirstCommand(p: Provider, fx: Fixture, emit: Emit, n: number) {
  const total: number[] = [];
  const api: number[] = [];
  const connect: number[] = [];
  const first: number[] = [];
  const firstNav: number[] = [];
  let errors = 0;
  for (let i = 0; i < n; i++) {
    let s: Session | undefined;
    try {
      const t0 = performance.now();
      s = await p.open({ trustFixture: true });
      const t1 = performance.now();
      const cdp = await Cdp.connect(s.connectUrl);
      const t2 = performance.now();
      await cdp.send("Browser.getVersion");
      const t3 = performance.now();
      const { sessionId } = await cdp.attachPage();
      await cdp.send("Page.enable", {}, sessionId);
      await navigate({ cdp, sid: sessionId, targetId: "" }, fx.httpA + "/load/simple");
      const t4 = performance.now();
      api.push(t1 - t0);
      connect.push(t2 - t1);
      first.push(t3 - t2);
      total.push(t3 - t0);
      firstNav.push(t4 - t0);
      cdp.close();
    } catch {
      errors++;
    } finally {
      await s?.release().catch(() => {});
    }
    if (p.name !== "local") await sleep(500);
  }
  emit({
    metric: "create.cold.total",
    unit: "ms",
    summary: summarize(total),
    samples: total,
    errors,
    note: "create call to first CDP reply, nothing else running",
  });
  emit({ metric: "create.cold.api", unit: "ms", summary: summarize(api), samples: api });
  emit({
    metric: "create.cold.connect",
    unit: "ms",
    summary: summarize(connect),
    samples: connect,
  });
  emit({
    metric: "create.cold.firstCommand",
    unit: "ms",
    summary: summarize(first),
    samples: first,
  });
  emit({
    metric: "create.cold.toFirstPageLoad",
    unit: "ms",
    summary: summarize(firstNav),
    samples: firstNav,
  });
}

async function warmConnect(p: Provider, emit: Emit, n: number) {
  const s = await p.open({ keepAlive: p.caps.has("lifecycle") });
  const samples: number[] = [];
  try {
    const hold = await Cdp.connect(s.connectUrl);
    for (let i = 0; i < n; i++) {
      const t0 = performance.now();
      const cdp = await Cdp.connect(s.connectUrl);
      await cdp.send("Browser.getVersion");
      samples.push(performance.now() - t0);
      cdp.close();
      await sleep(100);
    }
    hold.close();
  } finally {
    await s.release();
  }
  emit({
    metric: "create.warm.connectToFirstCommand",
    unit: "ms",
    summary: summarize(samples),
    samples,
    note: "new CDP client on a running session",
  });
}

async function warmClaim(p: Provider, emit: Emit, n: number, gapMs: number) {
  // Run against a stack started with a warm pool (BENCH_WARM_POOL_SIZE); the
  // gap between samples lets the pool refill, so each sample is a claim from
  // a full pool with nothing else running.
  const api: number[] = [];
  const total: number[] = [];
  const paths = new Map<string, number>();
  let errors = 0;
  for (let i = 0; i < n; i++) {
    await sleep(gapMs);
    let s: Session | undefined;
    try {
      const t0 = performance.now();
      s = await p.open();
      const t1 = performance.now();
      const cdp = await Cdp.connect(s.connectUrl);
      await cdp.send("Browser.getVersion");
      const t2 = performance.now();
      cdp.close();
      const path = String((await s.api?.ok("GET", "/v1/x/sessions/" + s.id))?.startPath ?? "");
      paths.set(path, (paths.get(path) ?? 0) + 1);
      if (path === "warm") {
        api.push(t1 - t0);
        total.push(t2 - t0);
      }
    } catch {
      errors++;
    } finally {
      await s?.release().catch(() => {});
    }
  }
  const note = "start paths: " + [...paths].map(([k, v]) => (k || "?") + "=" + v).join(", ");
  emit({
    metric: "create.pool.api",
    unit: "ms",
    summary: summarize(api),
    samples: api,
    errors,
    note,
  });
  emit({
    metric: "create.pool.total",
    unit: "ms",
    summary: summarize(total),
    samples: total,
    errors,
    note: "warm claim: create call to first CDP reply; " + note,
  });
}

/**
 * New tab after a warm claim: would a blank target made while the sandbox
 * waits in the pool make the first navigation in a new tab faster? Each sample
 * claims a fresh sandbox from a full pool (the gap lets it refill) and the arms
 * rotate per claim. "now" creates the target after the claim, as a client does
 * today. "pre" creates it, then idles idleMs before the clock starts, standing
 * in for a target pre-created during pool time. "now" idles the same idleMs
 * before its clock, so both browsers have rested alike. "initial" navigates the
 * page Chromium starts with (it already exists in every pooled browser), for
 * reference. Every arm then attaches, enables Page and navigates to load.
 */
async function newTab(
  p: Provider,
  fx: Fixture,
  emit: Emit,
  n: number,
  gapMs: number,
  idleMs: number,
) {
  const arms = ["now", "pre", "initial"] as const;
  const create: number[] = [];
  const total = new Map<string, number[]>(arms.map((a) => [a, []]));
  const paths = new Map<string, number>();
  let errors = 0;
  let first = "";
  for (let i = 0; i < n; i++) {
    await sleep(gapMs);
    const arm = arms[i % arms.length] ?? "now";
    let s: Session | undefined;
    let cdp: Cdp | undefined;
    try {
      s = await p.open();
      cdp = await Cdp.connect(s.connectUrl);
      const url = fx.httpA + "/load/rich?i=" + i;
      let targetId: string;
      let t0: number;
      let tc = 0;
      if (arm === "initial") {
        const { targetInfos } = await cdp.send<{
          targetInfos: { targetId: string; type: string }[];
        }>("Target.getTargets");
        const found = targetInfos.find((t) => t.type === "page")?.targetId;
        if (!found) throw new Error("no initial page target");
        targetId = found;
        await sleep(idleMs);
        t0 = performance.now();
      } else if (arm === "pre") {
        targetId = (
          await cdp.send<{ targetId: string }>("Target.createTarget", { url: "about:blank" })
        ).targetId;
        await sleep(idleMs);
        t0 = performance.now();
      } else {
        await sleep(idleMs);
        t0 = performance.now();
        targetId = (
          await cdp.send<{ targetId: string }>("Target.createTarget", { url: "about:blank" })
        ).targetId;
        tc = performance.now() - t0;
      }
      const { sessionId } = await cdp.send<{ sessionId: string }>("Target.attachToTarget", {
        targetId,
        flatten: true,
      });
      await cdp.send("Page.enable", {}, sessionId);
      await navigateTimed({ cdp, sid: sessionId, targetId }, url);
      const ms = performance.now() - t0;
      const path = String(
        (await s.api?.ok<{ startPath?: string }>("GET", "/v1/x/sessions/" + s.id))?.startPath ?? "",
      );
      paths.set(path, (paths.get(path) ?? 0) + 1);
      if (path === "warm") {
        total.get(arm)?.push(ms);
        if (arm === "now") create.push(tc);
      }
    } catch (error) {
      errors++;
      first ||= String(error).slice(0, 160);
    } finally {
      cdp?.close();
      await s?.release().catch(() => {});
    }
  }
  const note =
    "start paths: " +
    [...paths].map(([k, v]) => (k || "?") + "=" + v).join(", ") +
    (first ? "; first error: " + first : "");
  for (const arm of arms) {
    const samples = total.get(arm) ?? [];
    emit({
      metric: "newtab." + arm + ".total",
      unit: "ms",
      summary: samples.length ? summarize(samples) : undefined,
      value: samples.length ? undefined : null,
      samples,
      errors,
      params: { url: "/load/rich", idleMs, gapMs },
      note:
        (arm === "now"
          ? "after the claim: createTarget, attach, Page.enable, navigate to load"
          : arm === "pre"
            ? "target made idleMs before the clock: attach, Page.enable, navigate to load"
            : "Chromium's initial page: attach, Page.enable, navigate to load") +
        "; " +
        note,
    });
  }
  emit({
    metric: "newtab.now.createTarget",
    unit: "ms",
    summary: create.length ? summarize(create) : undefined,
    value: create.length ? undefined : null,
    samples: create,
    errors,
    note: "Target.createTarget about:blank on a just-claimed sandbox; " + note,
  });
}

async function cdpRtt(p: Provider, fx: Fixture, emit: Emit, n: number) {
  const s = await p.open({ trustFixture: true });
  try {
    const pg = await connectPage(s);
    await navigate(pg, fx.httpA + "/load/simple");
    const browser: number[] = [];
    const page: number[] = [];
    for (let i = 0; i < 20; i++) await evaluate(pg, "1");
    for (let i = 0; i < n; i++) {
      let t0 = performance.now();
      await pg.cdp.send("Browser.getVersion");
      browser.push(performance.now() - t0);
      t0 = performance.now();
      await pg.cdp.send(
        "Runtime.evaluate",
        { expression: "document.title", returnByValue: true },
        pg.sid,
      );
      page.push(performance.now() - t0);
    }
    emit({
      metric: "cdp.rtt.browser",
      unit: "ms",
      summary: summarize(browser),
      samples: browser,
      note: "Browser.getVersion",
    });
    emit({
      metric: "cdp.rtt.page",
      unit: "ms",
      summary: summarize(page),
      samples: page,
      note: "Runtime.evaluate on the page target",
    });
    const big: number[] = [];
    for (let i = 0; i < Math.min(n, 50); i++) {
      const t0 = performance.now();
      await pg.cdp.send(
        "Runtime.evaluate",
        { expression: "'x'.repeat(1<<20)", returnByValue: true },
        pg.sid,
      );
      big.push(performance.now() - t0);
    }
    emit({
      metric: "cdp.rtt.page1MiB",
      unit: "ms",
      summary: summarize(big),
      samples: big,
      note: "Runtime.evaluate returning 1 MiB",
    });
    pg.cdp.close();
  } finally {
    await s.release();
  }
}

/**
 * Per-command cost the gateway adds: the same three commands timed through
 * the session's connectUrl (gateway, then the agent's proxy) and directly
 * against Chromium's DevTools port from inside the container's network
 * namespace (nsenter, so root on the Docker host). Blocks alternate so host
 * load drifts equally into both.
 */
async function gatewayOverhead(p: Provider, fx: Fixture, emit: Emit, n: number) {
  if (process.getuid?.() !== 0) {
    emit({
      metric: "gateway.skipped",
      unit: "",
      value: null,
      note: "needs root for nsenter into the session container",
    });
    return;
  }
  const s = await p.open({ trustFixture: true });
  try {
    const pg = await connectPage(s);
    await navigate(pg, fx.httpA + "/load/simple");
    const pid = await containerPid(s.id);
    if (!pid) throw new Error("session container not found");
    const via: Record<string, number[]> = {};
    const direct: Record<string, number[]> = {};
    const add = (to: Record<string, number[]>, from: Record<string, number[]>) => {
      for (const [k, v] of Object.entries(from)) to[k] = [...(to[k] ?? []), ...v];
    };
    await commandRtt(pg.cdp, pg.sid, 20);
    const blocks = 4;
    for (let b = 0; b < blocks; b++) {
      add(via, await commandRtt(pg.cdp, pg.sid, Math.ceil(n / blocks)));
      const script = join(dirname(new URL(import.meta.url).pathname), "cmdrtt-direct.ts");
      const out = await exec(
        "nsenter",
        [
          "-t",
          String(pid),
          "-n",
          process.execPath,
          "--import",
          "tsx",
          script,
          String(Math.ceil(n / blocks)),
        ],
        { cwd: join(dirname(new URL(import.meta.url).pathname), "..") },
      );
      add(
        direct,
        JSON.parse(out.stdout.trim().split("\n").pop() ?? "{}") as Record<string, number[]>,
      );
    }
    for (const c of commands) {
      const v = summarize(via[c] ?? []);
      const d = summarize(direct[c] ?? []);
      emit({
        metric: "gateway." + c + ".direct",
        unit: "ms",
        summary: d,
        samples: direct[c] ?? [],
      });
      emit({
        metric: "gateway." + c + ".viaGateway",
        unit: "ms",
        summary: v,
        samples: via[c] ?? [],
      });
      emit({
        metric: "gateway." + c + ".addedP50",
        unit: "ms",
        value: Math.round((v.p50 - d.p50) * 1000) / 1000,
        params: { addedP95: Math.round((v.p95 - d.p95) * 1000) / 1000 },
        note: "p50 via gateway minus p50 direct to Chromium",
      });
    }
    pg.cdp.close();
  } finally {
    await s.release();
  }
}

async function pageLoad(
  p: Provider,
  fx: Fixture,
  emit: Emit,
  n: number,
  opts: SessionOptions = {},
  prefix = "pageload",
) {
  const s = await p.open({ trustFixture: true, ...opts });
  try {
    const pg = await connectPage(s);
    for (const kind of ["simple", "heavy"]) {
      const wall: number[] = [];
      const inPage: number[] = [];
      await navigate(pg, fx.httpA + "/load/" + kind);
      for (let i = 0; i < n; i++) {
        wall.push(await navigate(pg, fx.httpA + "/load/" + kind + "?i=" + i));
        inPage.push(
          await evaluate<number>(
            pg,
            "(()=>{const t=performance.getEntriesByType('navigation')[0];return t.loadEventEnd-t.startTime})()",
          ),
        );
      }
      emit({
        metric: prefix + "." + kind + ".wall",
        unit: "ms",
        summary: summarize(wall),
        samples: wall,
        note: "Page.navigate to loadEventFired, seen by the client",
      });
      emit({
        metric: prefix + "." + kind + ".inPage",
        unit: "ms",
        summary: summarize(inPage),
        samples: inPage,
        note: "navigation timing inside the page",
      });
    }
    pg.cdp.close();
  } finally {
    await s.release();
  }
}

/** Navigates and returns client-seen times to DOMContentLoaded and load. */
async function navigateTimed(pg: PageCdp, url: string, timeoutMs = 45_000) {
  const t0 = performance.now();
  const forPage = (e: { sessionId?: string }) => e.sessionId === pg.sid;
  const dcl = pg.cdp
    .waitFor("Page.domContentEventFired", forPage, timeoutMs)
    .then(() => performance.now() - t0);
  const load = pg.cdp
    .waitFor("Page.loadEventFired", forPage, timeoutMs)
    .then(() => performance.now() - t0);
  const r = await pg.cdp.send<{ errorText?: string }>("Page.navigate", { url }, pg.sid, timeoutMs);
  if (r.errorText) {
    dcl.catch(() => {});
    load.catch(() => {});
    throw new Error("navigation to " + url + " failed: " + r.errorText);
  }
  return { dcl: await dcl, load: await load };
}

export const blockAll = ["image", "font", "media", "stylesheet"];

/**
 * Time to first useful page: navigate to DOMContentLoaded and to load, on the
 * local /load/rich page and three public sites, with browserSettings.
 * blockResources off and on. The two sessions run side by side and alternate
 * navigations, so host noise hits both arms alike.
 */
async function firstPage(p: Provider, fx: Fixture, emit: Emit, local: number, remote: number) {
  const sites: [string, string, number][] = [
    ["local", fx.httpA + "/load/rich", local],
    ["wikipedia", "https://en.wikipedia.org/wiki/Web_browser", remote],
    ["mdn", "https://developer.mozilla.org/en-US/docs/Web/HTML", remote],
    ["bbc", "https://www.bbc.com/news", remote],
  ];
  const sessions: Session[] = [];
  try {
    const arms = [];
    for (const [tag, block] of [
      ["default", []],
      ["blocked", blockAll],
    ] as const) {
      const s = await p.open({ trustFixture: true, blockResources: [...block] });
      sessions.push(s);
      arms.push({ tag, block, pg: await connectPage(s) });
    }
    for (const [site, url, n] of sites) {
      if (n === 0) continue;
      const times = arms.map((arm) => ({
        arm,
        dcl: [] as number[],
        load: [] as number[],
        errors: 0,
        first: "",
      }));
      for (let i = 0; i < n; i++) {
        for (const t of times) {
          // A blank page between runs drops the previous document, while the HTTP
          // cache stays warm in both arms, as it would for an agent's second visit.
          await navigate(t.arm.pg, "about:blank").catch(() => {});
          try {
            const r = await navigateTimed(t.arm.pg, url + (site === "local" ? "?i=" + i : ""));
            t.dcl.push(r.dcl);
            t.load.push(r.load);
          } catch (error) {
            t.errors++;
            t.first ||= String(error).slice(0, 160);
          }
        }
      }
      for (const t of times) {
        for (const kind of ["dcl", "load"] as const) {
          const samples = t[kind];
          emit({
            metric: "firstpage." + site + "." + t.arm.tag + "." + kind,
            unit: "ms",
            summary: samples.length ? summarize(samples) : undefined,
            value: samples.length ? undefined : null,
            samples,
            errors: t.errors,
            params: {
              url: site === "local" ? "/load/rich" : url,
              blockResources: [...t.arm.block],
            },
            note:
              t.first ||
              (kind === "dcl"
                ? "Page.navigate to domContentEventFired"
                : "Page.navigate to loadEventFired"),
          });
        }
      }
    }
    for (const a of arms) a.pg.cdp.close();
  } finally {
    await closeAll(sessions);
  }
}

/**
 * Memory and CPU of one session at rest and under load, 4 sessions at once:
 * idle on about:blank, then busy on /load/heavy with a script that rewrites
 * rows and scrolls every animation frame. Same PSS and CPU-tick method as
 * the concurrency step.
 */
async function sessionCost(p: Provider, fx: Fixture, emit: Emit) {
  const sessions: Session[] = [];
  const pages: PageCdp[] = [];
  try {
    for (let i = 0; i < 4; i++) {
      const s = await p.open({ trustFixture: true });
      sessions.push(s);
      pages.push(await connectPage(s));
    }
    await sleep(3000);
    const report = (phase: string, use: Usage[]) => {
      const fields: [string, string, number[]][] = [
        ["memMiB", "MiB", use.map((u) => u.memMiB)],
        ["chromiumMemMiB", "MiB", use.map((u) => u.chromiumMemMiB ?? Number.NaN)],
        ["cpuPct", "% of one core", use.map((u) => u.cpuPct)],
      ];
      for (const [name, unit, values] of fields) {
        const samples = values.filter(Number.isFinite);
        emit({
          metric: "resources." + phase + "." + name,
          unit,
          summary: summarize(samples),
          samples,
          params: {
            sessions: sessions.length,
            page: phase === "idle" ? "about:blank" : "/load/heavy, DOM churn + scroll",
          },
        });
      }
    };
    report("idle", await usage(p, sessions));
    for (const pg of pages) {
      await navigate(pg, fx.httpA + "/load/heavy");
      await pg.cdp.send(
        "Runtime.evaluate",
        {
          expression:
            "(() => { let n = 0; const tick = () => { const rows = document.querySelectorAll('#rows > div');" +
            " for (let i = 0; i < 50 && rows.length; i++) rows[(n + i) % rows.length].textContent = 'row ' + (n + i);" +
            " n += 50; window.scrollTo(0, (n * 7) % Math.max(1, document.body.scrollHeight)); requestAnimationFrame(tick); };" +
            " requestAnimationFrame(tick); })()",
        },
        pg.sid,
      );
    }
    await sleep(1000);
    report("busy", await usage(p, sessions));
  } finally {
    for (const pg of pages) pg.cdp.close();
    await Promise.all(sessions.map((s) => s.release().catch(() => undefined)));
  }
}

/** Calls one MCP tool on OpenBase's /mcp endpoint (streamable HTTP) and returns its text. */
class McpClient {
  private session = "";
  private id = 0;
  constructor(
    private base: string,
    private key: string,
  ) {}
  private async rpc(method: string, params: unknown, notify = false) {
    const res = await fetch(this.base + "/mcp", {
      method: "POST",
      headers: {
        "content-type": "application/json",
        accept: "application/json, text/event-stream",
        "X-BB-API-Key": this.key,
        ...(this.session
          ? { "mcp-session-id": this.session, "mcp-protocol-version": "2025-06-18" }
          : {}),
      },
      body: JSON.stringify({
        jsonrpc: "2.0",
        method,
        params,
        ...(notify ? {} : { id: ++this.id }),
      }),
      signal: AbortSignal.timeout(60_000),
    });
    this.session ||= res.headers.get("mcp-session-id") ?? "";
    const text = await res.text();
    if (notify) return undefined;
    // Streamable HTTP answers as JSON or as one server-sent event.
    const data = text.trimStart().startsWith("{")
      ? text
      : (text
          .split("\n")
          .filter((l) => l.startsWith("data:"))
          .map((l) => l.slice(5))
          .pop() ?? "");
    const msg = JSON.parse(data) as {
      result?: { content?: { text?: string }[]; isError?: boolean };
      error?: unknown;
    };
    if (msg.error || msg.result?.isError)
      throw new Error(method + ": " + JSON.stringify(msg.error ?? msg.result));
    return msg.result;
  }
  async open() {
    await this.rpc("initialize", {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "openbase-bench", version: "1" },
    });
    await this.rpc("notifications/initialized", {}, true);
  }
  async tool(name: string, args: Record<string, unknown>) {
    const r = await this.rpc("tools/call", { name, arguments: args });
    return (r?.content ?? []).map((c) => c.text ?? "").join("\n");
  }
}

/**
 * Compact page view: tokens in the raw accessibility tree (CDP
 * Accessibility.getFullAXTree, as JSON), the MCP snapshot tool, and the
 * snapshot tool with compact: true, on the same loaded page. Tokens are
 * counted locally with gpt-tokenizer's o200k_base encoding; other model
 * tokenizers differ by some percent, the ratios much less.
 */
async function pageView(p: Provider, fx: Fixture, emit: Emit, publicSites: boolean) {
  const base = process.env.OPENBASE_BASE_URL?.replace(/\/+$/, "");
  const key = process.env.OPENBASE_API_KEY;
  if (!base || !key) throw new Error("Set OPENBASE_BASE_URL and OPENBASE_API_KEY");
  const all: [string, string][] = [
    ["local", fx.httpA + "/load/rich"],
    ["wikipedia", "https://en.wikipedia.org/wiki/Web_browser"],
    ["mdn", "https://developer.mozilla.org/en-US/docs/Web/HTML"],
    ["bbc", "https://www.bbc.com/news"],
  ];
  const sites = all.filter(([site]) => publicSites || site === "local");
  const s = await p.open({ trustFixture: true });
  try {
    const pg = await connectPage(s);
    const mcp = new McpClient(base, key);
    await mcp.open();
    for (const [site, url] of sites) {
      try {
        await navigate(pg, url, 45_000);
        await sleep(1500);
        const raw = await pg.cdp.send<{ nodes: unknown[] }>(
          "Accessibility.getFullAXTree",
          {},
          pg.sid,
        );
        const args = { sessionId: s.id, maxChars: 4_000_000 };
        const full = await mcp.tool("snapshot", args);
        const compact = await mcp.tool("snapshot", { ...args, compact: true });
        const counts = {
          raw: countTokens(JSON.stringify(raw.nodes)),
          snapshot: countTokens(full),
          compact: countTokens(compact),
        };
        for (const [kind, n] of Object.entries(counts)) {
          emit({
            metric: "pageview." + site + "." + kind + ".tokens",
            unit: "tokens",
            value: n,
            params: {
              url: site === "local" ? "/load/rich" : url,
              tokenizer: "o200k_base",
              axNodes: raw.nodes.length,
            },
          });
        }
        emit({
          metric: "pageview." + site + ".compactVsSnapshot",
          unit: "ratio",
          value: Math.round((counts.compact / counts.snapshot) * 1000) / 1000,
          note: "compact view tokens / snapshot tokens",
        });
        emit({
          metric: "pageview." + site + ".compactVsRaw",
          unit: "ratio",
          value: Math.round((counts.compact / counts.raw) * 10000) / 10000,
          note: "compact view tokens / raw getFullAXTree JSON tokens",
        });
      } catch (error) {
        emit({
          metric: "pageview." + site + ".failed",
          unit: "",
          value: null,
          errors: 1,
          note: String(error).slice(0, 200),
        });
      }
    }
    pg.cdp.close();
  } finally {
    await s.release();
  }
}

// Past its time box, the throughput loop keeps going until throughput.cycle has
// the sample its p95 gate needs (gate.ts minSamples), for at most this long: a
// loaded host finishes fewer cycles in the box than an idle one.
const throughputTopUpMs = 120_000;

async function throughput(p: Provider, fx: Fixture, emit: Emit, seconds: number, workers: number) {
  const start = Date.now();
  const end = start + seconds * 1000;
  const hardEnd = end + throughputTopUpMs;
  const want = minSamples.p95;
  let done = 0;
  let started = 0;
  let errors = 0;
  const cycle: number[] = [];
  const firstErrors: string[] = [];
  // A worker starts another cycle while the time box runs, then only while the
  // cycles finished or under way are still short of the sample the gate needs.
  const more = () => Date.now() < end || (started < want && Date.now() < hardEnd);
  await Promise.all(
    Array.from({ length: workers }, async () => {
      while (more()) {
        started++;
        const t0 = performance.now();
        let s: Session | undefined;
        try {
          s = await p.open({ trustFixture: true });
          const pg = await connectPage(s);
          await navigate(pg, fx.httpA + "/load/simple");
          pg.cdp.close();
          done++;
          cycle.push(performance.now() - t0);
        } catch (error) {
          errors++;
          started--; // a failed cycle adds no sample, so another may take its place
          if (firstErrors.length < 3) firstErrors.push(String(error).slice(0, 200));
          await sleep(1000);
        } finally {
          await s?.release().catch(() => {});
        }
      }
    }),
  );
  // The rate is over the time the loop really ran, top-up included.
  const ranSeconds = (Date.now() - start) / 1000;
  emit({
    metric: "throughput.sessionsPerMinute",
    unit: "sessions/min",
    value: Math.round((done / ranSeconds) * 60 * 10) / 10,
    errors,
    params: { workers, seconds, ranSeconds: Math.round(ranSeconds) },
    note: firstErrors.join(" | ") || "create, connect, load a page, release; closed loop",
  });
  emit({
    metric: "throughput.cycle",
    unit: "ms",
    summary: summarize(cycle),
    samples: cycle,
    params: { workers },
    note: "one create-connect-load-release cycle under the throughput load",
  });
}

async function concurrency(p: Provider, fx: Fixture, emit: Emit, steps: number[]) {
  const guard = Number(process.env.BENCH_MIN_FREE_GIB ?? 4);
  let maxStable = 0;
  for (const n of steps) {
    const free = hostAvailableGiB();
    const perSession = 0.6;
    if (free - n * perSession < guard) {
      emit({
        metric: "concurrency.stoppedByHostGuard",
        unit: "sessions",
        value: n,
        note: "host MemAvailable " + free.toFixed(1) + " GiB; guard keeps " + guard + " GiB free",
      });
      break;
    }
    const sessions: Session[] = [];
    let errors = 0;
    const create: number[] = [];
    const rtt: number[] = [];
    try {
      const opened = await Promise.allSettled(
        Array.from({ length: n }, async () => {
          const t0 = performance.now();
          const s = await p.open({ trustFixture: true });
          sessions.push(s);
          create.push(performance.now() - t0);
          return s;
        }),
      );
      errors += opened.filter((o) => o.status === "rejected").length;
      const pages = await Promise.allSettled(
        sessions.map(async (s) => {
          const pg = await connectPage(s);
          await navigate(pg, fx.httpA + "/load/heavy", 60_000);
          return pg;
        }),
      );
      errors += pages.filter((o) => o.status === "rejected").length;
      const live = pages.flatMap((o) => (o.status === "fulfilled" ? [o.value] : []));
      await Promise.all(
        live.map(async (pg) => {
          for (let i = 0; i < 20; i++) {
            const t0 = performance.now();
            try {
              await pg.cdp.send(
                "Runtime.evaluate",
                {
                  expression: "document.querySelectorAll('#rows > div').length",
                  returnByValue: true,
                },
                pg.sid,
                10_000,
              );
              rtt.push(performance.now() - t0);
            } catch {
              errors++;
            }
          }
        }),
      );
      const use = await usage(p, sessions).catch(() => []);
      const mem = use.map((u) => u.memMiB).filter(Number.isFinite);
      const chrome = use.map((u) => u.chromiumMemMiB ?? Number.NaN).filter(Number.isFinite);
      const cpu = use.map((u) => u.cpuPct).filter(Number.isFinite);
      const r = summarize(rtt);
      const c = summarize(create);
      const stable = errors === 0 && r.p95 < 500 && c.p95 < 30_000;
      if (stable) maxStable = n;
      emit({
        metric: "concurrency.step",
        unit: "sessions",
        value: n,
        errors,
        params: {
          stable,
          createP95: Math.round(c.p95),
          rttP95: Math.round(r.p95 * 10) / 10,
          memMiBMean: Math.round(summarize(mem).mean),
          chromiumMemMiBMean: Math.round(summarize(chrome).mean),
          measured: mem.length,
          cpuPctMean: Math.round(summarize(cpu).mean * 10) / 10,
          hostFreeGiB: Number(hostAvailableGiB().toFixed(1)),
        },
      });
      // Every step, so providers compare at the same session counts.
      {
        const method = "PSS of the session's process tree, /load/heavy idle after load";
        emit({
          metric: "resources.perSession.memMiB",
          unit: "MiB",
          summary: summarize(mem),
          samples: mem,
          params: { sessions: n, method },
        });
        emit({
          metric: "resources.perSession.chromiumMemMiB",
          unit: "MiB",
          summary: summarize(chrome),
          samples: chrome,
          params: { sessions: n, method: "PSS of the Chromium processes only" },
        });
        emit({
          metric: "resources.perSession.cpuPct",
          unit: "% of one core",
          summary: summarize(cpu),
          samples: cpu,
          params: { sessions: n, page: "/load/heavy, idle after load" },
        });
      }
      for (const pg of live) pg.cdp.close();
      if (!stable) break;
    } finally {
      await closeAll(sessions);
      if (p.name === "openbase") await waitForNoContainers(60_000);
    }
  }
  emit({
    metric: "concurrency.maxStable",
    unit: "sessions",
    value: maxStable,
    params: { steps, criteria: "no errors, CDP p95 < 500 ms, create p95 < 30 s" },
  });
}

async function waitForNoContainers(timeoutMs: number) {
  const network = process.env.BENCH_SESSION_NETWORK ?? "openbase-sessions-evals";
  await until(
    async () =>
      (
        await exec("docker", ["ps", "-q", "--filter", "label=openbase.network=" + network])
      ).stdout.trim() === "",
    timeoutMs,
    "session containers to exit",
    1000,
  ).catch(() => {});
}

async function recordingOverhead(p: Provider, fx: Fixture, emit: Emit, n: number) {
  // Both sessions run at once and take turns, swapping order each round, so host
  // load drifts hit off and on alike instead of whichever ran second.
  const sessions: Session[] = [];
  try {
    const off = await p.open({ trustFixture: true, recordSession: false });
    sessions.push(off);
    const on = await p.open({ trustFixture: true, recordSession: true });
    sessions.push(on);
    const arms = [
      { tag: "off", s: off, pg: await connectPage(off), wall: [] as number[], rtt: [] as number[] },
      { tag: "on", s: on, pg: await connectPage(on), wall: [] as number[], rtt: [] as number[] },
    ];
    for (let i = 0; i < n; i++) {
      for (const arm of i % 2 ? [...arms].reverse() : arms) {
        arm.wall.push(await navigate(arm.pg, fx.httpA + "/load/heavy?r=" + i));
        for (let j = 0; j < 10; j++) {
          const t0 = performance.now();
          await arm.pg.cdp.send(
            "Runtime.evaluate",
            { expression: "document.body.dataset.x=String(Math.random())", returnByValue: true },
            arm.pg.sid,
          );
          arm.rtt.push(performance.now() - t0);
        }
      }
    }
    for (const arm of arms) {
      const use = await usage(p, [arm.s]).catch(() => []);
      emit({
        metric: "recording." + arm.tag + ".heavyLoad",
        unit: "ms",
        summary: summarize(arm.wall),
        samples: arm.wall,
        params: { interleaved: true },
      });
      emit({
        metric: "recording." + arm.tag + ".rttWithMutations",
        unit: "ms",
        summary: summarize(arm.rtt),
        samples: arm.rtt,
        params: { interleaved: true },
      });
      if (use[0])
        emit({
          metric: "recording." + arm.tag + ".memMiB",
          unit: "MiB",
          value: Math.round(use[0].memMiB),
          params: { method: "PSS of the session's process tree" },
        });
      arm.pg.cdp.close();
    }
  } finally {
    await closeAll(sessions);
    if (p.name === "openbase") await waitForNoContainers(60_000);
  }
}

const colors: [string, [number, number, number]][] = [
  ["ff0000", [255, 0, 0]],
  ["00ff00", [0, 255, 0]],
  ["0000ff", [0, 0, 255]],
  ["ffff00", [255, 255, 0]],
];
const near = (a: number[], b: number[], tol = 60) =>
  a.every((v, i) => Math.abs(v - (b[i] as number)) <= tol);

function centerPixel(b64: string): [number, number, number] {
  const img = jpeg.decode(Buffer.from(b64, "base64"), { useTArray: true });
  const o = (Math.floor(img.height / 2) * img.width + Math.floor(img.width / 2)) * 4;
  return [img.data[o] ?? 0, img.data[o + 1] ?? 0, img.data[o + 2] ?? 0];
}

async function liveViewLatency(p: Provider, fx: Fixture, emit: Emit, n: number) {
  const s = await p.open({ trustFixture: true });
  try {
    const pg = await connectPage(s);
    await navigate(pg, fx.httpA + "/color?c=000000");
    const debug = await s.api!.ok<{ pages: { debuggerFullscreenUrl: string }[] }>(
      "GET",
      "/v1/sessions/" + s.id + "/debug",
    );
    const url = liveWsUrl(debug.pages[0]?.debuggerFullscreenUrl ?? "", s.api!.base);
    const lv = await Cdp.connect(url);
    let latest: [number, number, number] = [0, 0, 0];
    let frameAt = 0;
    let frames = 0;
    lv.on((e) => {
      if (e.method !== "Page.screencastFrame") return;
      frames++;
      latest = centerPixel(String(e.params.data));
      frameAt = performance.now();
      void lv.send("Page.screencastFrameAck", { sessionId: e.params.sessionId }).catch(() => {});
    });
    await lv.send("Page.startScreencast", { format: "jpeg", quality: 60, everyNthFrame: 1 });
    await sleep(1000);
    const lat: number[] = [];
    let misses = 0;
    for (let i = 0; i < n; i++) {
      const [hex, rgb] = colors[i % colors.length] as [string, [number, number, number]];
      const t0 = performance.now();
      await evaluate(pg, "document.body.style.background='#" + hex + "'");
      try {
        await until(() => frameAt > t0 && near(latest, rgb), 5000, "frame with #" + hex, 5);
        lat.push(frameAt - t0);
      } catch {
        misses++;
      }
      await sleep(200);
    }
    emit({
      metric: "liveview.frameLatency",
      unit: "ms",
      summary: summarize(lat),
      samples: lat,
      errors: misses,
      params: { frames },
      note: "page change to first live-view frame showing it",
    });
    lv.close();
    pg.cdp.close();
  } finally {
    await s.release();
  }
}

async function replayRender(p: Provider, fx: Fixture, emit: Emit) {
  const s = await p.open({ trustFixture: true, recordSession: true });
  const api = s.api!;
  const shown: string[] = [];
  try {
    const pg = await connectPage(s);
    await navigate(pg, fx.httpA + "/color?c=ffffff");
    for (const [hex] of colors) {
      await evaluate(pg, "document.body.style.background='#" + hex + "'");
      shown.push(hex);
      await sleep(2000);
    }
    pg.cdp.close();
  } finally {
    await s.release();
  }
  const t0 = Date.now();
  type Pages = { pages: { pageId: string; startTimeMs: number; endTimeMs: number }[] };
  const replay = await until(
    async () => {
      const r = await api.call<Pages>("GET", "/v1/sessions/" + s.id + "/replays");
      return r.status === 200 && r.body?.pages?.length ? r.body : undefined;
    },
    300_000,
    "replay",
    1000,
  ).catch(() => undefined);
  if (!replay) {
    emit({
      metric: "replay.renderMs",
      unit: "ms",
      value: null,
      errors: 1,
      note: "no replay within 300 s",
    });
    return;
  }
  const playlist = await until(
    async () => {
      const r = await api.raw("/v1/sessions/" + s.id + "/replays/" + replay.pages[0]?.pageId);
      return r.status === 200 && r.bytes.length ? Buffer.from(r.bytes).toString("utf8") : undefined;
    },
    300_000,
    "playlist",
    1000,
  ).catch(() => undefined);
  const renderMs = Date.now() - t0;
  emit({
    metric: "replay.renderMs",
    unit: "ms",
    value: renderMs,
    note: "release to playable HLS playlist",
  });
  if (!playlist) return;
  const dir = await mkdtemp(join(process.env.BENCH_TMP ?? tmpdir(), "replay-"));
  try {
    await writeFile(join(dir, "p.m3u8"), playlist);
    const { stdout } = await exec(
      "ffmpeg",
      [
        "-hide_banner",
        "-loglevel",
        "error",
        "-protocol_whitelist",
        "file,http,https,tcp,tls",
        "-i",
        join(dir, "p.m3u8"),
        "-vf",
        "fps=4,scale=16:16",
        "-f",
        "rawvideo",
        "-pix_fmt",
        "rgb24",
        "-",
      ],
      { encoding: "buffer", maxBuffer: 64 * 2 ** 20, timeout: 120_000 },
    );
    const frame = 16 * 16 * 3;
    const seq: string[] = [];
    for (let off = 0; off + frame <= stdout.length; off += frame) {
      const c = (8 * 16 + 8) * 3 + off;
      const px = [stdout[c] ?? 0, stdout[c + 1] ?? 0, stdout[c + 2] ?? 0];
      const hit = colors.find(([, rgb]) => near(px, rgb))?.[0];
      if (hit && seq[seq.length - 1] !== hit) seq.push(hit);
    }
    let k = 0;
    for (const c of seq) if (c === shown[k]) k++;
    const durationS = stdout.length / frame / 4;
    emit({
      metric: "replay.fidelity",
      unit: "fraction",
      value: k / shown.length,
      params: { shown, seen: seq, videoSeconds: durationS, recordedSeconds: shown.length * 2 },
      note: "share of the shown colour changes visible, in order, in the rendered replay",
    });
  } catch (error) {
    emit({
      metric: "replay.fidelity",
      unit: "fraction",
      value: null,
      errors: 1,
      note: "decode failed: " + String(error).slice(0, 200),
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

async function apiUnderLoad(p: Provider, emit: Emit, seconds: number) {
  const api = (await p.open({})).api;
  if (!api) return;
  const background: Session[] = [];
  const probe = async (label: string) => {
    const ctx = await api.ok<{ id: string }>("POST", "/v1/contexts", api.project());
    const lat: Record<string, number[]> = {
      "GET /v1/sessions/{id}": [],
      "GET /v1/sessions?status=RUNNING": [],
      "POST /v1/contexts": [],
      "GET /v1/contexts/{id}": [],
    };
    let errors = 0;
    const end = Date.now() + seconds * 1000;
    const target = background[0]?.id ?? "missing";
    await Promise.all(
      Array.from({ length: 16 }, async (_, w) => {
        while (Date.now() < end) {
          const k = w % 4;
          const r =
            k === 0
              ? await api.call("GET", "/v1/sessions/" + target)
              : k === 1
                ? await api.call("GET", "/v1/sessions?status=RUNNING")
                : k === 2
                  ? await api.call("POST", "/v1/contexts", api.project())
                  : await api.call("GET", "/v1/contexts/" + ctx.id);
          if (r.status >= 300) errors++;
          (Object.values(lat)[k] as number[]).push(r.ms);
        }
      }),
    );
    for (const [ep, v] of Object.entries(lat))
      emit({
        metric: "api." + label + "." + ep,
        unit: "ms",
        summary: summarize(v),
        errors,
        params: { clients: 16, seconds, sessionsRunning: background.length },
      });
  };
  try {
    background.push(await p.open({}));
    await probe("idle");
    const more = await Promise.allSettled(Array.from({ length: 9 }, () => p.open({})));
    for (const m of more) if (m.status === "fulfilled") background.push(m.value);
    await probe("load10");
  } finally {
    await closeAll(background);
  }
}

/**
 * How often an inline script reads outerWidth/outerHeight 0 while the first
 * page of a fresh session parses (a known upstream Chromium race: the window's
 * screen rects reach a new renderer in a separate IPC after the widget is
 * created; docs/benchmarks.md). Reported as a rate, not gated: the
 * stealth.fingerprint case only fails when the size is still 0 after load.
 */
async function parseTimeWindow(p: Provider, fx: Fixture, emit: Emit, n: number) {
  let zero = 0;
  let measured = 0;
  let errors = 0;
  let first = "";
  for (let i = 0; i < n; i++) {
    let s: Session | undefined;
    try {
      s = await p.open({ trustFixture: true });
      const pg = await connectPage(s);
      await navigate(pg, fx.httpA + "/fingerprint");
      const raw = await until(
        () => evaluate<string | undefined>(pg, "document.body && document.body.dataset.result"),
        5_000,
        "fingerprint result",
      );
      const outer = (JSON.parse(raw) as { outer: number[] }).outer;
      measured++;
      if (!((outer[0] ?? 0) > 0 && (outer[1] ?? 0) > 0)) zero++;
      pg.cdp.close();
    } catch (error) {
      errors++;
      first ||= String(error).slice(0, 160);
    } finally {
      await s?.release().catch(() => {});
    }
  }
  emit({
    metric: "fingerprint.outerZeroAtParse.rate",
    unit: "ratio",
    value: measured ? zero / measured : null,
    errors,
    params: { sessions: measured, zero },
    note:
      first ||
      zero +
        " of " +
        measured +
        " fresh sessions read outer size 0 at parse time (upstream Chromium race; not gated)",
  });
}

export async function runPerf(p: Provider, fx: Fixture, opts: Opts) {
  mkdirSync(dirname(opts.out), { recursive: true });
  const commit = gitCommit();
  appendFileSync(
    opts.out,
    JSON.stringify({
      kind: "env",
      run: opts.runId,
      provider: p.name,
      commit,
      at: new Date().toISOString(),
      machine: machineSpec(),
      browser: await p.describe().catch((e) => ({ error: String(e) })),
    }) + "\n",
  );
  const emit: Emit = (row) => {
    const full: PerfRow = {
      kind: "perf",
      run: opts.runId,
      provider: p.name,
      commit,
      at: new Date().toISOString(),
      ...row,
    };
    appendFileSync(opts.out, redact(JSON.stringify(full)) + "\n");
    const s = row.summary;
    console.log(
      row.metric.padEnd(46) +
        (s
          ? "p50 " +
            s.p50.toFixed(1) +
            "  p95 " +
            s.p95.toFixed(1) +
            "  p99 " +
            s.p99.toFixed(1) +
            " " +
            row.unit
          : String(row.value) + " " + row.unit) +
        (row.errors ? "  errors " + row.errors : ""),
    );
  };
  const q = opts.quick;
  const want = (m: string) => !opts.only?.length || opts.only.includes(m);
  const steps = (process.env.BENCH_CONCURRENCY_STEPS ?? "1,5,10,15,20,25,30")
    .split(",")
    .map(Number);
  const plan: [string, () => Promise<void>, boolean][] = [
    // Quick runs still take 20 samples of every gated metric: the gate reads p95,
    // and nearest-rank p95 of fewer than 20 samples is just the maximum.
    ["create", () => createToFirstCommand(p, fx, emit, q ? 20 : 50), true],
    ["warm", () => warmConnect(p, emit, q ? 20 : 50), true],
    // Only with a warm pool: BENCH_WARM_POOL_SIZE when the stack starts.
    [
      "pool",
      () => warmClaim(p, emit, q ? 20 : 50, 3000),
      p.name === "openbase" && !!process.env.BENCH_WARM_POOL_SIZE,
    ],
    // Only with a warm pool, like "pool".
    [
      "newtab",
      () => newTab(p, fx, emit, q ? 30 : 90, 3000, 2000),
      p.name === "openbase" && !!process.env.BENCH_WARM_POOL_SIZE,
    ],
    ["cdp-rtt", () => cdpRtt(p, fx, emit, q ? 100 : 500), true],
    ["gateway", () => gatewayOverhead(p, fx, emit, q ? 200 : 1000), p.name === "openbase"],
    ["pageload", () => pageLoad(p, fx, emit, q ? 20 : 40), true],
    ["firstpage", () => firstPage(p, fx, emit, q ? 20 : 40, q ? 0 : 10), p.name === "openbase"],
    ["cost", () => sessionCost(p, fx, emit), p.name === "openbase" || p.name === "local"],
    ["parsezero", () => parseTimeWindow(p, fx, emit, q ? 20 : 30), true],
    ["pageview", () => pageView(p, fx, emit, !q), p.name === "openbase"],
    ["throughput", () => throughput(p, fx, emit, q ? 20 : 60, 8), true],
    ["concurrency", () => concurrency(p, fx, emit, q ? steps.slice(0, 3) : steps), true],
    ["recording", () => recordingOverhead(p, fx, emit, q ? 4 : 20), p.caps.has("recording")],
    ["liveview", () => liveViewLatency(p, fx, emit, q ? 20 : 40), p.caps.has("liveView")],
    ["replay", () => replayRender(p, fx, emit), p.caps.has("recording")],
    ["api", () => apiUnderLoad(p, emit, q ? 5 : 20), p.caps.has("lifecycle")],
  ];
  for (const [name, fn, supported] of plan) {
    if (!want(name) || !supported) continue;
    try {
      await fn();
    } catch (error) {
      emit({
        metric: name + ".failed",
        unit: "",
        value: null,
        errors: 1,
        note: String(error).slice(0, 300),
      });
    }
  }
}
