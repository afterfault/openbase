// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Browser providers behind one interface: local Chromium launched by the
// harness, OpenBase, and Browserbase (same REST API, different base URL).
import { type ChildProcess, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { unzipSync } from "fflate";
import { chromium } from "playwright";
import { Cdp } from "./cdp.ts";
import type { Fixture } from "./fixture.ts";

export type ProviderName = "local" | "openbase" | "browserbase";
/** Optional capabilities. Cases that need one a provider lacks are skipped, not failed. */
export type Cap =
  | "lifecycle" // REST session status, keepAlive, timeouts, release
  | "uploadsApi" // POST /v1/sessions/{id}/uploads
  | "downloadsApi" // GET /v1/sessions/{id}/downloads
  | "contexts"
  | "proxyAuth" // provider-side credentials for external proxies
  | "recording"
  | "liveView"
  | "debugApi";

export type SessionOptions = {
  keepAlive?: boolean;
  timeout?: number;
  context?: { id: string; persist: boolean };
  proxy?: { server: string; username?: string; password?: string };
  recordSession?: boolean;
  /** OpenBase only: browserSettings.blockResources. */
  blockResources?: string[];
  /** Trust the private fixture CA (only matters for the local fixture). */
  trustFixture?: boolean;
};

export type Session = {
  id: string;
  connectUrl: string;
  createdMs: number;
  release(): Promise<void>;
  status(): Promise<string>;
  /** Puts a file where the browser can read it and returns the browser-side path. */
  upload(name: string, data: Uint8Array): Promise<string>;
  downloads(): Promise<Map<string, Uint8Array>>;
  api?: Api;
  raw?: Record<string, unknown>;
  /** Browser process id (local provider only). */
  pid?: number;
};

export type Provider = {
  name: ProviderName;
  caps: ReadonlySet<Cap>;
  open(opts?: SessionOptions): Promise<Session>;
  createContext(): Promise<string>;
  deleteContext(id: string): Promise<void>;
  describe(): Promise<Record<string, string>>;
  close(): Promise<void>;
};

export class Api {
  constructor(
    readonly base: string,
    private key: string,
    private projectId?: string,
  ) {}
  async call<T = Record<string, unknown>>(
    method: string,
    path: string,
    body?: unknown,
    timeoutMs = 60_000,
  ): Promise<{ status: number; body: T; ms: number; retryAfter: string | null }> {
    const t0 = performance.now();
    const res = await fetch(this.base + path, {
      method,
      headers: {
        "X-BB-API-Key": this.key,
        ...(body !== undefined &&
          !(body instanceof FormData) && { "content-type": "application/json" }),
      },
      body: body === undefined ? undefined : body instanceof FormData ? body : JSON.stringify(body),
      signal: AbortSignal.timeout(timeoutMs),
    });
    const text = await res.text();
    let parsed: unknown = text;
    try {
      parsed = text ? JSON.parse(text) : undefined;
    } catch {
      // non-JSON body (zip downloads use raw())
    }
    return {
      status: res.status,
      body: parsed as T,
      ms: performance.now() - t0,
      retryAfter: res.headers.get("retry-after"),
    };
  }
  /**
   * POSTs a create the provider may refuse for capacity: OpenBase's admission
   * caps and Browserbase's concurrency limit answer 429 with Retry-After. It
   * waits as asked and tries again, for up to budgetMs, as any client must.
   * ms is the accepted attempt's own time.
   */
  async create<T = Record<string, unknown>>(
    path: string,
    body: unknown,
    budgetMs = 120_000,
  ): Promise<{ body: T; ms: number; refused: number }> {
    const deadline = performance.now() + budgetMs;
    for (let refused = 0; ; refused++) {
      const r = await this.call<T>("POST", path, body);
      const wait = retryAfterMs(r.retryAfter);
      if (r.status === 429 && performance.now() + wait < deadline) {
        await delay(wait);
        continue;
      }
      if (r.status >= 300)
        throw new Error(
          "POST " + path + " returned " + r.status + ": " + JSON.stringify(r.body).slice(0, 300),
        );
      return { body: r.body, ms: r.ms, refused };
    }
  }
  async ok<T = Record<string, unknown>>(
    method: string,
    path: string,
    body?: unknown,
    timeoutMs?: number,
  ): Promise<T> {
    const r = await this.call<T>(method, path, body, timeoutMs);
    if (r.status >= 300)
      throw new Error(
        method + " " + path + " returned " + r.status + ": " + JSON.stringify(r.body).slice(0, 300),
      );
    return r.body;
  }
  async raw(path: string): Promise<{ status: number; bytes: Uint8Array }> {
    const res = await fetch(this.base + path, {
      headers: { "X-BB-API-Key": this.key },
      signal: AbortSignal.timeout(120_000),
    });
    return { status: res.status, bytes: new Uint8Array(await res.arrayBuffer()) };
  }
  project(): Record<string, string> {
    return this.projectId ? { projectId: this.projectId } : {};
  }
}

/**
 * The wait a Retry-After header asks for, in seconds or as an HTTP date;
 * 5 s when it is missing or unreadable, at most 30 s.
 */
export function retryAfterMs(header: string | null, now = Date.now()): number {
  const fallback = 5_000;
  if (!header) return fallback;
  const secs = Number(header.trim());
  const ms = Number.isFinite(secs) ? secs * 1000 : Date.parse(header) - now;
  if (!Number.isFinite(ms)) return fallback;
  return Math.min(Math.max(ms, 0), 30_000);
}

function unzip(bytes: Uint8Array): Map<string, Uint8Array> {
  const out = new Map<string, Uint8Array>();
  if (!bytes.length) return out;
  for (const [path, data] of Object.entries(unzipSync(bytes)))
    if (!path.endsWith("/")) out.set(basename(path), data);
  return out;
}

export function remoteProvider(name: "openbase" | "browserbase", fx: Fixture): Provider {
  const key = name === "openbase" ? process.env.OPENBASE_API_KEY : process.env.BROWSERBASE_API_KEY;
  const base =
    name === "openbase"
      ? process.env.OPENBASE_BASE_URL
      : (process.env.BROWSERBASE_BASE_URL ?? "https://api.browserbase.com");
  if (!key || !base)
    throw new Error(
      name === "openbase"
        ? "Set OPENBASE_BASE_URL and OPENBASE_API_KEY"
        : "Set BROWSERBASE_API_KEY (and BROWSERBASE_PROJECT_ID)",
    );
  const api = new Api(
    base.replace(/\/+$/, ""),
    key,
    name === "browserbase" ? process.env.BROWSERBASE_PROJECT_ID : undefined,
  );
  let certId: Promise<string> | undefined;
  const fixtureCert = () => {
    if (!fx.caPem) return undefined;
    certId ??= (async () => {
      const form = new FormData();
      form.append(
        "file",
        new Blob([fx.caPem as string], { type: "application/x-pem-file" }),
        "bench-ca.pem",
      );
      return (await api.ok<{ id: string }>("POST", "/v1/certificates", form)).id;
    })();
    return certId;
  };
  return {
    name,
    // Live view is OpenBase's /live socket; Browserbase's viewer speaks a different protocol.
    caps: new Set<Cap>([
      "lifecycle",
      "uploadsApi",
      "downloadsApi",
      "contexts",
      "proxyAuth",
      "recording",
      "debugApi",
      ...(name === "openbase" ? (["liveView"] as const) : []),
    ]),
    async open(opts = {}) {
      const browserSettings: Record<string, unknown> = { viewport: { width: 1280, height: 800 } };
      // A bench run is automation: never stealth by default.
      if (name === "openbase") browserSettings.mode = "automation";
      if (opts.context) browserSettings.context = opts.context;
      if (opts.recordSession !== undefined) browserSettings.recordSession = opts.recordSession;
      if (opts.blockResources?.length) {
        if (name !== "openbase") throw new Error("blockResources is an OpenBase setting");
        browserSettings.blockResources = opts.blockResources;
      }
      const body: Record<string, unknown> = {
        ...api.project(),
        browserSettings,
        keepAlive: opts.keepAlive ?? false,
      };
      if (opts.timeout) body.timeout = opts.timeout;
      if (opts.proxy) body.proxies = [{ type: "external", ...opts.proxy }];
      const cert = opts.trustFixture ? fixtureCert() : undefined;
      if (cert) body.proxySettings = { caCertificates: [await cert] };
      const accepted = await api.create<{ id: string; connectUrl: string }>("/v1/sessions", body);
      const created = accepted.body;
      const id = created.id;
      return {
        id,
        connectUrl: created.connectUrl,
        createdMs: accepted.ms,
        api,
        raw: created,
        async release() {
          await api.call("POST", "/v1/sessions/" + id, {
            ...api.project(),
            status: "REQUEST_RELEASE",
          });
        },
        async status() {
          return (await api.ok<{ status: string }>("GET", "/v1/sessions/" + id)).status;
        },
        async upload(fileName, data) {
          const form = new FormData();
          form.append("file", new Blob([new Uint8Array(data)]), fileName);
          await api.ok("POST", "/v1/sessions/" + id + "/uploads", form, 300_000);
          return "/tmp/.uploads/" + fileName;
        },
        async downloads() {
          const r = await api.raw("/v1/sessions/" + id + "/downloads");
          if (r.status === 404) return new Map();
          if (r.status >= 300) throw new Error("downloads returned " + r.status);
          return unzip(r.bytes);
        },
      };
    },
    async createContext() {
      return (await api.ok<{ id: string }>("POST", "/v1/contexts", { ...api.project() })).id;
    },
    async deleteContext(id) {
      await api.call("DELETE", "/v1/contexts/" + id);
    },
    async describe() {
      const s = await this.open({});
      try {
        const cdp = await Cdp.connect(s.connectUrl);
        try {
          const v = await cdp.send<{ product: string; userAgent: string }>("Browser.getVersion");
          return { provider: name, baseUrl: api.base, browser: v.product, userAgent: v.userAgent };
        } finally {
          cdp.close();
        }
      } finally {
        await s.release();
      }
    },
    async close() {},
  };
}

/** Local Chromium (Playwright's build), headless=new, one process per session. */
export function localProvider(fx: Fixture): Provider {
  const contexts = new Map<string, string>();
  let root: Promise<string> | undefined;
  const base = () =>
    (root ??= mkdtemp(join(process.env.BENCH_TMP ?? tmpdir(), "openbase-bench-local-")));
  const resolver = ["fixa.test", "fixb.test", "proxy.test"]
    .map((h) => "MAP " + h + " 127.0.0.1")
    .join(",");
  return {
    name: "local",
    caps: new Set<Cap>(["contexts"]),
    async open(opts = {}) {
      const dir = await mkdtemp(join(await base(), "s-"));
      const profile = opts.context
        ? (contexts.get(opts.context.id) ?? join(dir, "profile"))
        : join(dir, "profile");
      const downloads = join(dir, "downloads");
      const uploads = join(dir, "uploads");
      await mkdir(join(profile, "Default"), { recursive: true });
      await mkdir(downloads);
      await mkdir(uploads);
      const prefsPath = join(profile, "Default", "Preferences");
      const prefs = existsSync(prefsPath) ? JSON.parse(await readFile(prefsPath, "utf8")) : {};
      prefs.download = {
        ...(prefs.download ?? {}),
        default_directory: downloads,
        prompt_for_download: false,
      };
      prefs.savefile = { default_directory: downloads };
      // Experiments only: deep-merge extra preferences.
      if (process.env.BENCH_LOCAL_PREFS_JSON)
        Object.assign(prefs, JSON.parse(process.env.BENCH_LOCAL_PREFS_JSON));
      await writeFile(prefsPath, JSON.stringify(prefs));
      const args = [
        "--headless=new",
        "--remote-debugging-address=127.0.0.1",
        "--remote-debugging-port=0",
        "--user-data-dir=" + profile,
        "--no-first-run",
        // Without it the first cookie read waits ~25 s for a D-Bus keyring on desktop hosts.
        "--password-store=basic",
        "--no-default-browser-check",
        "--disable-sync",
        "--disable-background-networking",
        "--window-size=1280,800",
        "--host-resolver-rules=" + resolver,
        // Chromium refuses to start its sandbox as root (CI runners, the VPS).
        ...(process.getuid?.() === 0 ? ["--no-sandbox"] : []),
        // Extra flags for experiments, one per line.
        ...(process.env.BENCH_LOCAL_EXTRA_FLAGS ?? "").split("\n").filter(Boolean),
        ...(fx.leafSpki ? ["--ignore-certificate-errors-spki-list=" + fx.leafSpki] : []),
        ...(opts.proxy ? ["--proxy-server=" + opts.proxy.server] : []),
        "about:blank",
      ];
      const t0 = performance.now();
      await rm(join(profile, "DevToolsActivePort"), { force: true });
      const child: ChildProcess = spawn(chromium.executablePath(), args, { stdio: "ignore" });
      let exited = false;
      let spawnError: Error | undefined;
      child.on("error", (error) => {
        spawnError = error;
        exited = true;
      });
      child.on("exit", () => {
        exited = true;
      });
      let connectUrl = "";
      for (let i = 0; i < 300 && !connectUrl; i++) {
        if (exited)
          throw new Error(
            "local Chromium exited during start" + (spawnError ? ": " + spawnError.message : ""),
          );
        try {
          const [port, path] = (await readFile(join(profile, "DevToolsActivePort"), "utf8"))
            .trim()
            .split("\n");
          if (port && path) connectUrl = "ws://127.0.0.1:" + port + path;
        } catch {
          await delay(50);
        }
      }
      if (!connectUrl) {
        child.kill("SIGKILL");
        throw new Error("local Chromium did not expose a CDP endpoint");
      }
      const createdMs = performance.now() - t0;
      let released = false;
      return {
        id: randomUUID(),
        connectUrl,
        createdMs,
        pid: child.pid,
        async release() {
          if (released) return;
          released = true;
          if (!exited) {
            // Browser.close flushes the profile (cookies) like a normal quit.
            try {
              const cdp = await Cdp.connect(connectUrl, 5_000);
              await cdp.send("Browser.close", {}, undefined, 5_000).catch(() => {});
              cdp.close();
            } catch {
              // fall through to the signal
            }
            for (let i = 0; i < 100 && !exited; i++) await delay(50);
            if (!exited) child.kill("SIGKILL");
          }
          await rm(join(dir, "downloads"), { recursive: true, force: true });
          if (!opts.context) await rm(dir, { recursive: true, force: true });
        },
        async status() {
          return exited || released ? "COMPLETED" : "RUNNING";
        },
        async upload(name, data) {
          const path = join(uploads, name);
          await writeFile(path, data);
          return path;
        },
        async downloads() {
          const out = new Map<string, Uint8Array>();
          for (const name of await readdir(downloads)) {
            if (name.endsWith(".crdownload") || name.startsWith(".")) continue;
            out.set(name, await readFile(join(downloads, name)));
          }
          return out;
        },
      };
    },
    async createContext() {
      const id = randomUUID();
      contexts.set(id, join(await base(), "ctx-" + id));
      return id;
    },
    async deleteContext(id) {
      const dir = contexts.get(id);
      contexts.delete(id);
      if (dir) await rm(dir, { recursive: true, force: true });
    },
    async describe() {
      const s = await this.open({});
      try {
        const cdp = await Cdp.connect(s.connectUrl);
        try {
          const v = await cdp.send<{ product: string; userAgent: string }>("Browser.getVersion");
          return {
            provider: "local",
            browser: v.product,
            userAgent: v.userAgent,
            executable: chromium.executablePath(),
          };
        } finally {
          cdp.close();
        }
      } finally {
        await s.release();
      }
    },
    async close() {
      if (root) await rm(await root, { recursive: true, force: true });
    },
  };
}

export function provider(name: string, fx: Fixture): Provider {
  if (name === "local") return localProvider(fx);
  if (name === "openbase" || name === "browserbase") return remoteProvider(name, fx);
  throw new Error("unknown provider " + name + " (local, openbase, browserbase)");
}
