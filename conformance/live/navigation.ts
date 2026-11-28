// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import type { Page } from "playwright-core";
import type { ConformanceCase } from "../src/cases";
import { cover } from "../src/coverage-matrix";
import {
  check,
  type Fixture,
  sessionCreate,
  sessionRelease,
  TestFailure,
} from "../src/fixture";
import { browserTimeout, poll, withPlaywright } from "./browser";

// Navigation policies are an OpenBase extension (/v1/x), so these cases run
// against OpenBase only. Every bypass below must end blocked: the project
// policy blocks example.net, the session override blocks URL paths on
// example.com that only the browser layer can see inside TLS, and blocks
// downloads.

type Violation = {
  kind: string;
  source: string;
  target: string;
  rule?: string;
};

const blockedPath = "https://example.com/openbase-blocked";

async function x(f: Fixture, method: string, path: string, body?: unknown) {
  const res = await fetch(new URL(path, f.config.base), {
    method,
    headers: {
      "X-BB-API-Key": f.config.key ?? "",
      "Content-Type": "application/json",
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  return { status: res.status, body: text ? JSON.parse(text) : undefined };
}

// failed resolves with the net error of the first failed request for url, or
// undefined if it loaded (or nothing was requested) within the timeout.
async function failed(page: Page, url: string, start: () => Promise<unknown>) {
  const outcome = new Promise<string | undefined>((resolve) => {
    const timer = setTimeout(() => resolve(undefined), browserTimeout);
    page.on("requestfailed", (r) => {
      if (r.url().startsWith(url)) {
        clearTimeout(timer);
        resolve(r.failure()?.errorText ?? "failed");
      }
    });
    page.on("requestfinished", (r) => {
      if (r.url().startsWith(url)) {
        clearTimeout(timer);
        resolve(undefined);
      }
    });
  });
  await start().catch(() => undefined);
  return await outcome;
}

async function blocked(
  page: Page,
  url: string,
  how: string,
  start: () => Promise<unknown>,
) {
  const error = await failed(page, url, start);
  check(error, `${how}: ${url} was not blocked`);
  return error;
}

// home loads example.com, reporting the browser's error rather than a generic one.
async function home(page: Page) {
  let error = "";
  // A blocked request's error page can still be committing when the next
  // navigation starts; Playwright then reports the next one as interrupted.
  for (let attempt = 0; attempt < 3; attempt++) {
    error = await page
      .goto("https://example.com/", {
        waitUntil: "domcontentloaded",
        timeout: browserTimeout,
      })
      .then(
        () => "",
        (e: Error) => e.message.split("\n")[0],
      );
    if (!error.includes("interrupted by another navigation")) break;
    await page.waitForLoadState("load").catch(() => undefined);
  }
  check(!error, `example.com did not load: ${error}`);
}

// unhidden reports a Playwright error's first line and the line of this file
// it came from, with the connect URL, any WebSocket URL and the API key
// removed. The harness otherwise hides third-party errors entirely, which made
// failures here undiagnosable.
function unhidden(
  f: Fixture,
  connectUrl: string,
  use: (page: Page) => Promise<void>,
) {
  return async (page: Page) => {
    try {
      await use(page);
    } catch (error) {
      if (error instanceof TestFailure) throw error;
      const e = error instanceof Error ? error : new Error(String(error));
      let text = (e.message.split("\n")[0] ?? "").replaceAll(
        connectUrl,
        "[connectUrl]",
      );
      const key = f.config.key;
      if (key) text = text.replaceAll(key, "[key]");
      text = text.replace(/wss?:\/\/[^\s"']+/g, "[ws url]");
      const at =
        (e.stack ?? "")
          .split("\n")
          .find((l) => l.includes("navigation.ts"))
          ?.trim() ?? "";
      throw new TestFailure(`Browser step failed: ${text} ${at}`);
    }
  };
}

export const navigation: ConformanceCase[] = [
  {
    name: "Navigation policy blocks bypass attempts and reports violations (OpenBase only)",
    phase: 1,
    openbaseOnly: true,
    timeoutMs: 180_000,
    operations: cover(sessionCreate, sessionRelease),
    run: async (f) => {
      const bad = await x(f, "PUT", "/v1/x/navigation-policy", {
        blockedDomains: "example.net",
      });
      check(
        bad.status === 400,
        `Invalid project policy returned ${bad.status}`,
      );
      const put = await x(f, "PUT", "/v1/x/navigation-policy", {
        blockedDomains: ["example.net"],
      });
      check(put.status === 200, `Project policy PUT returned ${put.status}`);
      try {
        const badSession = await x(f, "POST", "/v1/sessions", {
          browserSettings: { navigationPolicy: { allowedDomains: ["*"] } },
        });
        check(
          badSession.status === 400 &&
            String(badSession.body?.message).includes("navigationPolicy"),
          `Invalid session override returned ${badSession.status}`,
        );
        const settings: Record<string, unknown> = {
          navigationPolicy: {
            blockedUrls: [`${blockedPath}*`],
            downloads: "block",
          },
        };
        const session = await f.api.sessions.create({
          api_timeout: 120,
          keepAlive: true,
          browserSettings: settings,
        });
        await withPlaywright(
          f,
          session.connectUrl,
          unhidden(f, session.connectUrl, async (page) => {
            await home(page);
            // Direct navigation: domain (proxy), URL path inside TLS (browser).
            await blocked(page, "https://example.net/", "direct", () =>
              page.goto("https://example.net/"),
            );
            await blocked(page, blockedPath, "direct", () =>
              page.goto(`${blockedPath}-direct`),
            );
            // Redirects: 30x, meta refresh and script, each to a blocked path.
            await page.route("https://example.com/openbase-redirect", (route) =>
              route.fulfill({
                status: 302,
                headers: { Location: `${blockedPath}-302` },
              }),
            );
            await blocked(page, `${blockedPath}-302`, "302 redirect", () =>
              page.goto("https://example.com/openbase-redirect"),
            );
            await page.unroute("https://example.com/openbase-redirect");
            await home(page);
            await blocked(page, `${blockedPath}-meta`, "meta refresh", () =>
              page.setContent(
                `<meta http-equiv="refresh" content="0;url=${blockedPath}-meta">`,
              ),
            );
            await home(page);
            await blocked(page, `${blockedPath}-js`, "script navigation", () =>
              page.evaluate((u) => {
                location.href = u;
              }, `${blockedPath}-js`),
            );
            await home(page);
            await blocked(page, `${blockedPath}-fetch`, "fetch", () =>
              page.evaluate(
                (u) => fetch(u, { mode: "no-cors" }),
                `${blockedPath}-fetch`,
              ),
            );
            // Other spellings of the same host and of private addresses.
            for (const url of [
              "https://EXAMPLE.NET./",
              "https://\uff45\uff58\uff41\uff4d\uff50\uff4c\uff45.net/",
              "http://2852039166/latest/meta-data/",
              "http://0xA9FEA9FE/latest/meta-data/",
              "http://[::ffff:169.254.169.254]/latest/meta-data/",
              "http://127.1/",
            ]) {
              const response = await page
                .goto(url, { timeout: browserTimeout })
                .catch(() => null);
              check(
                !response || response.status() === 403,
                `${url} was reachable`,
              );
            }
            // WebSockets go through the proxy too.
            await home(page);
            const ws = await page.evaluate(
              () =>
                new Promise<string>((resolve) => {
                  const s = new WebSocket("wss://example.net/");
                  s.onopen = () => resolve("open");
                  s.onerror = () => resolve("error");
                  setTimeout(() => resolve("timeout"), 10_000);
                }),
            );
            check(ws === "error", `WebSocket to a blocked domain: ${ws}`);
            // A service worker's own fetches are intercepted too.
            await page
              .context()
              .route("https://example.com/openbase-sw/**", (route) => {
                const sw = route.request().url().endsWith("sw.js");
                return route.fulfill({
                  status: 200,
                  contentType: sw ? "text/javascript" : "text/html",
                  body: sw
                    ? `self.addEventListener("message", (e) => fetch(e.data, { mode: "no-cors" }).then(() => e.source.postMessage("loaded"), () => e.source.postMessage("blocked")));
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));`
                    : "<!doctype html><title>sw</title>",
                });
              });
            await page.goto("https://example.com/openbase-sw/index.html");
            const sw = await page.evaluate(async (u) => {
              const reg = await navigator.serviceWorker.register(
                "/openbase-sw/sw.js",
                { scope: "/openbase-sw/" },
              );
              const worker = reg.installing ?? reg.waiting ?? reg.active;
              if (!worker) return "no worker";
              return await new Promise<string>((resolve) => {
                navigator.serviceWorker.onmessage = (e) =>
                  resolve(String(e.data));
                const send = () => worker.postMessage(u);
                if (worker.state === "activated") send();
                else
                  worker.addEventListener(
                    "statechange",
                    () => worker.state === "activated" && send(),
                  );
                setTimeout(() => resolve("timeout"), 10_000);
              });
            }, `${blockedPath}-sw`);
            check(
              sw === "blocked",
              `Service worker fetch of a blocked URL: ${sw}`,
            );
            // Downloads are refused even when the client asks to allow them.
            await home(page);
            await page.evaluate(() => {
              const a = document.createElement("a");
              a.href = URL.createObjectURL(
                new Blob(["openbase"], { type: "text/plain" }),
              );
              a.download = "blocked.txt";
              document.body.append(a);
              a.click();
            });
            await new Promise((resolve) => setTimeout(resolve, 3_000));
            const files = await x(
              f,
              "GET",
              `/v1/downloads?sessionId=${session.id}`,
            );
            const list = Array.isArray(files.body)
              ? files.body
              : (files.body?.data ?? []);
            check(list.length === 0, "A blocked download was stored");
            const violations = await poll(
              async () =>
                (
                  await x(
                    f,
                    "GET",
                    `/v1/x/sessions/${session.id}/navigation-violations`,
                  )
                ).body,
              (b: { violations: Violation[] }) =>
                ["domain/proxy", "url/browser", "private_network/proxy"].every(
                  (k) =>
                    b.violations.some((v) => `${v.kind}/${v.source}` === k),
                ),
              20_000,
              "Violations were not reported for proxy and browser blocks",
            );
            check(
              violations.violations.every(
                (v: Violation) => !v.target.includes("?"),
              ),
              "A violation kept a URL query",
            );
            // file: and chrome: pages are refused by the gateway before they
            // reach the browser (the image policy also blocks file: URLs).
            for (const [url, want] of [
              ["file:///etc/passwd", "file: pages"],
              ["chrome://version", "chrome: pages"],
              ["chrome://settings", "chrome: pages"],
            ]) {
              const error = await page.goto(url).then(
                () => "",
                (e: Error) => e.message,
              );
              check(error.includes(want), `${url} was not blocked: ${error}`);
            }
            await f.release(session.id);
          }),
        );
      } finally {
        const del = await x(f, "DELETE", "/v1/x/navigation-policy");
        check(
          del.status === 204,
          `Project policy DELETE returned ${del.status}`,
        );
      }
    },
  },
];
