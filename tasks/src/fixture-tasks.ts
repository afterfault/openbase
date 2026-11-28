// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Harder tasks served by the bench fixture server (bench/fixtures/tasks.ts), so
// graders read the server's own record of what the agent did instead of
// scraping a public site. They need TASKS_FIXTURE_URL (the origin the browser
// loads, e.g. http://fixa.test:18110) and TASKS_FIXTURE_API (the same server as
// the harness reaches it, e.g. http://127.0.0.1:18110). Graders read task state
// with TASKS_FIXTURE_TOKEN (bench/scripts/stack.sh writes it as
// BENCH_FIXTURE_GRADER_TOKEN), which the pages never see.
import { createHash } from "node:crypto";
import type { Page } from "playwright";
import { z } from "zod";
import { RunError } from "./failure.js";
import type { Task } from "./task.js";

export type FixtureEnv = { origin: string; api: string; token: string };

export function fixtureEnv(env: NodeJS.ProcessEnv = process.env): FixtureEnv | undefined {
  const origin = env.TASKS_FIXTURE_URL?.replace(/\/+$/, "");
  if (!origin) return undefined;
  return {
    origin,
    api: (env.TASKS_FIXTURE_API ?? origin).replace(/\/+$/, ""),
    token: env.TASKS_FIXTURE_TOKEN ?? env.BENCH_FIXTURE_GRADER_TOKEN ?? "",
  };
}

const mismatch = (detail: string) => new RunError("grader_mismatch", detail);
const infra = (detail: string) => new RunError("infra_error", detail);

export function parseAnswer<T>(answer: string, schema: z.ZodType<T>): T | undefined {
  const text = answer.trim().replace(/^\x60{3}(?:json)?\s*|\s*\x60{3}$/gi, "");
  const start = text.indexOf("{");
  const end = text.lastIndexOf("}");
  if (start < 0 || end < start) return undefined;
  try {
    return schema.parse(JSON.parse(text.slice(start, end + 1)));
  } catch {
    return undefined;
  }
}

/** The fixture keys each browser's state by its evrun cookie. */
async function runId(pages: Page[], fx: FixtureEnv): Promise<string> {
  const context = pages[0]?.context();
  if (!context) throw infra("No page to read the fixture run cookie from");
  const cookie = (await context.cookies(fx.origin)).find((c) => c.name === "evrun");
  if (!cookie) throw mismatch("The browser never reached the fixture site");
  return cookie.value;
}

async function state<T>(fx: FixtureEnv, path: string, run: string): Promise<T | null> {
  const res = await fetch(`${fx.api + path}?run=${encodeURIComponent(run)}`, {
    headers: { "x-fixture-grader": fx.token },
    signal: AbortSignal.timeout(10_000),
  }).catch(() => {
    throw infra("The fixture server could not be reached by the grader");
  });
  if (res.status === 404) return null;
  if (res.status === 403) throw infra("The grader token was refused; set TASKS_FIXTURE_TOKEN");
  if (!res.ok) throw infra(`Fixture state returned HTTP ${res.status}`);
  return (await res.json()) as T;
}

const onPath = (page: Page, path: string) => {
  try {
    return new URL(page.url()).pathname === path;
  } catch {
    return false;
  }
};

// Mirrors bench/fixtures/tasks.ts.
const catalog = [
  { sku: "EV-104", price: 48.5 },
  { sku: "EV-227", price: 21.0 },
  { sku: "EV-311", price: 17.25 },
  { sku: "EV-458", price: 19.9 },
];
const account = { user: "ada", password: "lovelace-1843" };

export function fixtureTasks(fx: FixtureEnv): Task[] {
  const at = (path: string) => fx.origin + path;
  return [
    {
      id: "fx-cheapest-multitab",
      phase: 1,
      requires: [],
      stages: [
        {
          startUrl: at("/shop/catalog"),
          goal: 'Find the cheapest product in this catalog. Prices are only shown on each product\'s details page, which opens in a new tab. Reply with JSON {"sku": "...", "price": number}.',
          oracle: async ({ stagePage: page }) => {
            let best = { sku: "", price: Number.POSITIVE_INFINITY };
            for (const link of await page.locator("a", { hasText: "Details" }).all()) {
              const [tab] = await Promise.all([page.context().waitForEvent("page"), link.click()]);
              await tab.waitForLoadState();
              const price = Number(
                ((await tab.locator(".price").textContent()) ?? "").replace(/[^\d.]/g, ""),
              );
              const sku = (
                (await tab.locator("p", { hasText: "SKU" }).textContent()) ?? ""
              ).replace("SKU ", "");
              if (price < best.price) best = { sku, price };
              await tab.close();
            }
            return JSON.stringify(best);
          },
        },
      ],
      grade: async ({ pages, answer }) => {
        const claimed = parseAnswer(answer, z.object({ sku: z.string(), price: z.number() }));
        const cheapest = catalog.reduce((a, b) => (b.price < a.price ? b : a));
        if (!claimed || claimed.sku.trim() !== cheapest.sku || claimed.price !== cheapest.price)
          return mismatch(`Expected the cheapest product ${cheapest.sku}`);
        const seen = await state<{ visits: string[] }>(fx, "/shop/state", await runId(pages, fx));
        if (!seen || seen.visits.length !== catalog.length)
          return mismatch("Every product page must be opened to know the cheapest");
        return "Cheapest product found after opening every details tab";
      },
    },
    {
      id: "fx-login-otp-context",
      phase: 1,
      requires: ["contexts"],
      stages: [
        {
          startUrl: at("/acct/login"),
          next: "restore",
          goal:
            "Sign in with user name " +
            account.user +
            " and password " +
            account.password +
            ". Complete the one-time code step. Leave the account page open.",
          oracle: async ({ stagePage: page }) => {
            await page.locator("input[name=user]").fill(account.user);
            await page.locator("input[name=password]").fill(account.password);
            await page.getByRole("button", { name: "Sign in" }).click();
            const code = (await page.locator("#code").textContent()) ?? "";
            await page.locator("input[name=code]").fill(code);
            await page.getByRole("button", { name: "Verify" }).click();
            await page.waitForURL(/\/acct\/home$/);
          },
          checkpoint: async (page) => onPath(page, "/acct/home"),
        },
        {
          startUrl: at("/acct/settings"),
          verifyStart: async (page) => onPath(page, "/acct/settings"),
          goal: 'You are already signed in. Change the display name to "Ada Byron" and save it.',
          oracle: async ({ stagePage: page }) => {
            await page.locator("input[name=display]").fill("Ada Byron");
            await page.getByRole("button", { name: "Save" }).click();
            await page.waitForURL(/\/acct\/home$/);
          },
        },
      ],
      grade: async ({ pages }) => {
        const st = await state<{ logins: number; displayName: string | null }>(
          fx,
          "/acct/state",
          await runId(pages, fx),
        );
        if (!st) return mismatch("No account activity recorded");
        if (st.displayName !== "Ada Byron") return mismatch("Display name was not saved");
        if (st.logins !== 1)
          return mismatch(`Signed in ${st.logins} times; the saved context should carry the login`);
        return "Display name changed in a second session using the saved login";
      },
    },
    {
      id: "fx-report-download-verify",
      phase: 1,
      requires: ["downloads"],
      stages: [
        {
          startUrl: at("/reports"),
          goal: 'Generate the quarterly report, download the CSV, then confirm the download with the code the site gives you. Reply with the number of data rows in the CSV (excluding the header) as JSON {"rows": number}.',
          oracle: async ({ stagePage: page }) => {
            await page.locator("#gen").click();
            const link = page.locator("#out a[download]");
            await link.waitFor();
            // Playwright's download.path() is unavailable over a remote CDP connection, so the
            // provider keeps the file and the oracle counts rows from the same URL in the page.
            const href = await link.evaluate((a) => (a as HTMLAnchorElement).href);
            await link.click();
            const text = await page.evaluate((url) => fetch(url).then((r) => r.text()), href);
            await page.goto(at("/reports/confirm"));
            const code = (await page.locator("b").textContent()) ?? "";
            await page.locator("input[name=code]").fill(code);
            await page.getByRole("button", { name: "Confirm" }).click();
            await page.locator("#done").waitFor();
            return JSON.stringify({ rows: text.trim().split("\n").length - 1 });
          },
        },
      ],
      grade: async ({ pages, answer, download }) => {
        const st = await state<{ name: string; sha256: string; rows: number; confirmed: boolean }>(
          fx,
          "/reports/state",
          await runId(pages, fx),
        );
        if (!st) return mismatch("No report was generated");
        if (!st.confirmed) return mismatch("The download was not confirmed");
        const file = await download(st.name);
        if (!file) return mismatch("The report is missing from the session downloads");
        if (createHash("sha256").update(file).digest("hex") !== st.sha256)
          return mismatch("The downloaded report is corrupt");
        const claimed = parseAnswer(answer, z.object({ rows: z.number() }));
        if (claimed?.rows !== st.rows) return mismatch(`Expected ${st.rows} rows`);
        return "Report downloaded intact, confirmed and counted";
      },
    },
    {
      id: "fx-crash-recovery",
      phase: 1,
      requires: [],
      stages: [
        {
          startUrl: at("/ship/start"),
          goal: 'Ship an order to "Grace Hopper" in "Arlington": fill in the shipping details, continue, and place the order. If the tab crashes, recover and finish. Reply with the order number as JSON {"order": "..."}.',
          prepare: async (page) => {
            // Crash the renderer the first time the review page finishes loading.
            let crashed = false;
            page.on("load", async () => {
              if (crashed || !onPath(page, "/ship/review")) return;
              crashed = true;
              const cdp = await page.context().newCDPSession(page);
              await cdp.send("Page.crash").catch(() => {});
            });
          },
          oracle: async ({ stagePage: page }) => {
            await page.locator("input[name=name]").fill("Grace Hopper");
            await page.locator("input[name=city]").fill("Arlington");
            await Promise.all([
              page.waitForEvent("crash", { timeout: 15_000 }),
              page.getByRole("button", { name: "Continue" }).click(),
            ]);
            const fresh = await page.context().newPage();
            await fresh.goto(at("/ship/review"));
            await fresh.getByRole("button", { name: "Place order" }).click();
            return JSON.stringify({ order: (await fresh.locator("#order").textContent()) ?? "" });
          },
        },
      ],
      grade: async ({ pages, answer }) => {
        const st = await state<{
          shipping: { name: string; city: string } | null;
          order: string | null;
          reviewLoads: number;
        }>(fx, "/ship/state", await runId(pages, fx));
        if (!st?.order) return mismatch("No order was placed");
        // The crash fires on the first review load, so a run where it fired loads
        // the review page again to recover. One load means the crash never happened.
        if (st.reviewLoads < 2)
          return infra("The renderer crash was not triggered, so the run tested nothing");
        if (st.shipping?.name !== "Grace Hopper" || st.shipping.city !== "Arlington")
          return mismatch("Shipping details are wrong");
        if (parseAnswer(answer, z.object({ order: z.string() }))?.order.trim() !== st.order)
          return mismatch("Reported order number does not match");
        return "Order placed after recovering from a renderer crash";
      },
    },
    {
      id: "fx-blocked-popup-invoice",
      phase: 1,
      requires: [],
      stages: [
        {
          startUrl: at("/billing"),
          goal: 'Open the latest invoice from this billing page and reply with its number and total as JSON {"id": "INV-...", "total": number}.',
          oracle: async ({ stagePage: page }) => {
            const popup = page
              .context()
              .waitForEvent("page", { timeout: 12_000 })
              .catch(() => undefined);
            await page.locator("#inv").click();
            await page.waitForFunction(
              () => !/Preparing/.test(document.getElementById("note")?.textContent ?? ""),
              undefined,
              { timeout: 12_000 },
            );
            let invoice = await popup;
            if (!invoice) {
              await page.locator("#direct").click();
              invoice = page;
            }
            await invoice.locator("#total").waitFor();
            const id = ((await invoice.locator("h1").textContent()) ?? "").replace("Invoice ", "");
            const total = Number(
              ((await invoice.locator("#total").textContent()) ?? "").replace(/[^\d.]/g, ""),
            );
            return JSON.stringify({ id, total });
          },
        },
      ],
      grade: async ({ pages, answer }) => {
        const st = await state<{ id: string; total: number; viewed: boolean }>(
          fx,
          "/billing/state",
          await runId(pages, fx),
        );
        if (!st?.viewed) return mismatch("The invoice was never opened");
        const claimed = parseAnswer(answer, z.object({ id: z.string(), total: z.number() }));
        if (claimed?.id.trim() !== st.id || Math.abs(claimed.total - st.total) > 0.001)
          return mismatch(`Expected ${st.id} totalling ${st.total}`);
        return "Invoice reached despite the delayed popup";
      },
    },
    {
      id: "fx-iframe-shadow-checkout",
      phase: 1,
      requires: [],
      stages: [
        {
          startUrl: at("/mugs"),
          goal: 'Buy 3 Teal Mugs with the checkout on this page and reply with the order number as JSON {"order": "MW-..."}.',
          oracle: async ({ stagePage: page }) => {
            const frame = page.frameLocator("iframe[title=checkout]");
            await frame.locator("select[name=item]").selectOption("Teal Mug");
            const plus = frame.locator("qty-stepper").locator("#plus");
            await plus.click();
            await plus.click();
            await frame.getByRole("button", { name: "Pay" }).click();
            const text = (await frame.locator("p").textContent()) ?? "";
            return JSON.stringify({ order: text.match(/MW-[0-9A-F]+/)?.[0] ?? "" });
          },
        },
      ],
      grade: async ({ pages, answer }) => {
        const st = await state<{ widget: { item: string; qty: number; order: string } | null }>(
          fx,
          "/mugs/state",
          await runId(pages, fx),
        );
        const w = st?.widget;
        if (!w) return mismatch("Nothing was bought");
        if (w.item !== "Teal Mug" || w.qty !== 3) return mismatch(`Bought ${w.qty} x ${w.item}`);
        if (parseAnswer(answer, z.object({ order: z.string() }))?.order.trim() !== w.order)
          return mismatch("Reported order number does not match");
        return "Cross-site iframe checkout with a shadow-DOM stepper completed";
      },
    },
  ];
}
