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
import { browserTimeout, example, withPlaywright } from "./browser";

// browserSettings.blockResources is an OpenBase extension. An image the page
// asks for must fail in the browser (never reach the network), in the default
// context and in one a client makes with Target.createBrowserContext
// (Playwright's browser.newContext()). A fetch() of the same URL is not an
// image request and still goes out, so the block is by type, not by URL.

const image = "https://example.com/openbase-block-resources.png";

// outcome resolves with the net error of the first request for url, or
// "loaded" when it finished (any HTTP status), or "none" when nothing was
// requested within the timeout.
async function outcome(page: Page, url: string, start: () => Promise<unknown>) {
  const result = new Promise<string>((resolve) => {
    const timer = setTimeout(() => resolve("none"), browserTimeout);
    page.on("requestfailed", (r) => {
      if (r.url() === url) {
        clearTimeout(timer);
        resolve(r.failure()?.errorText ?? "failed");
      }
    });
    page.on("requestfinished", (r) => {
      if (r.url() === url) {
        clearTimeout(timer);
        resolve("loaded");
      }
    });
  });
  await start().catch(() => undefined);
  return await result;
}

async function imageBlocked(page: Page, where: string) {
  await page.goto(example, {
    waitUntil: "domcontentloaded",
    timeout: browserTimeout,
  });
  const img = await outcome(page, `${image}?${where}`, () =>
    page.evaluate((u) => {
      const el = document.createElement("img");
      el.src = u;
      document.body.append(el);
    }, `${image}?${where}`),
  );
  check(
    img.includes("ERR_BLOCKED_BY_CLIENT"),
    `${where}: the image request was not blocked (${img})`,
  );
  const fetched = await outcome(page, `${image}?${where}-fetch`, () =>
    page.evaluate(
      (u) => fetch(u, { mode: "no-cors" }).catch(() => undefined),
      `${image}?${where}-fetch`,
    ),
  );
  check(
    fetched === "loaded",
    `${where}: a fetch() of the same URL did not go out (${fetched})`,
  );
}

function run(f: Fixture) {
  return async () => {
    const session = await f.api.sessions.create({
      api_timeout: 120,
      browserSettings: { blockResources: ["image"] } as Record<string, unknown>,
    });
    try {
      await withPlaywright(f, session.connectUrl, async (page, browser) => {
        try {
          await imageBlocked(page, "default-context");
          const context = await browser.newContext();
          try {
            const fresh = await context.newPage();
            fresh.setDefaultTimeout(browserTimeout);
            await imageBlocked(fresh, "new-context");
          } finally {
            await context.close();
          }
        } catch (error) {
          if (error instanceof TestFailure) throw error;
          const e = error instanceof Error ? error : new Error(String(error));
          throw new TestFailure(
            `Browser step failed: ${(e.message.split("\n")[0] ?? "").replace(/wss?:\/\/[^\s"']+/g, "[ws url]")}`,
          );
        }
      });
    } finally {
      await f.release(session.id);
    }
  };
}

export const resources: ConformanceCase[] = [
  {
    name: "blockResources blocks images in every browser context (OpenBase only)",
    phase: 1,
    openbaseOnly: true,
    timeoutMs: 120_000,
    operations: cover(sessionCreate, sessionRelease),
    run: (f) => run(f)(),
  },
];
