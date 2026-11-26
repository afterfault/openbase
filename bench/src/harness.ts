// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Shared plumbing for suite cases and perf runs: sessions that are always
// released, Playwright and raw CDP connections, and small page helpers.
import { type Browser, type BrowserContext, chromium, type Page } from "playwright";
import { Cdp } from "./cdp.ts";
import type { Fixture } from "./fixture.ts";
import type { Provider, Session, SessionOptions } from "./providers.ts";

export class Skip extends Error {}
export class CheckFailed extends Error {}

export function check(cond: unknown, message: string): asserts cond {
  if (!cond) throw new CheckFailed(message);
}

export const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

export async function until<T>(
  fn: () => Promise<T | undefined | null | false> | T | undefined | null | false,
  timeoutMs: number,
  label: string,
  everyMs = 100,
): Promise<T> {
  const end = Date.now() + timeoutMs;
  let last: unknown;
  for (;;) {
    try {
      const v = await fn();
      if (v) return v as T;
    } catch (error) {
      last = error;
    }
    if (Date.now() > end)
      throw new CheckFailed(
        "timed out after " +
          timeoutMs +
          " ms: " +
          label +
          (last ? " (last error: " + String(last) + ")" : ""),
      );
    await sleep(everyMs);
  }
}

export type PageCdp = { cdp: Cdp; sid: string; targetId: string };

/** One case's resources. Everything opened through it is closed in dispose(). */
export class Ctx {
  readonly notes: Record<string, unknown> = {};
  private cleanups: (() => Promise<unknown>)[] = [];
  constructor(
    readonly provider: Provider,
    readonly fx: Fixture,
  ) {}

  note(key: string, value: unknown) {
    this.notes[key] = value;
  }

  need(cond: boolean, why: string) {
    if (!cond) throw new Skip(why);
  }

  async session(opts: SessionOptions = {}): Promise<Session> {
    const s = await this.provider.open({ trustFixture: true, ...opts });
    this.cleanups.push(() => s.release());
    return s;
  }

  async pw(s: Session): Promise<{ browser: Browser; context: BrowserContext; page: Page }> {
    const browser = await chromium.connectOverCDP(s.connectUrl, { timeout: 30_000 });
    this.cleanups.push(() => browser.close().catch(() => {}));
    const context = browser.contexts()[0] ?? (await browser.newContext());
    const page = context.pages()[0] ?? (await context.newPage());
    return { browser, context, page };
  }

  async cdp(s: Session): Promise<Cdp> {
    const cdp = await Cdp.connect(s.connectUrl);
    this.cleanups.push(async () => cdp.close());
    return cdp;
  }

  async page(s: Session): Promise<PageCdp> {
    const cdp = await this.cdp(s);
    const { sessionId, targetId } = await cdp.attachPage();
    await cdp.send("Page.enable", {}, sessionId);
    await cdp.send("Runtime.enable", {}, sessionId);
    return { cdp, sid: sessionId, targetId };
  }

  /** Registers extra cleanup (runs before sessions are released). */
  defer(fn: () => Promise<unknown>) {
    this.cleanups.push(fn);
  }

  async dispose() {
    for (const fn of this.cleanups.reverse()) {
      try {
        await fn();
      } catch {
        // best effort: a failed cleanup must not hide the case result
      }
    }
    this.cleanups = [];
  }
}

export async function evaluate<T = unknown>(
  p: PageCdp,
  expression: string,
  timeoutMs = 30_000,
): Promise<T> {
  const r = await p.cdp.send<{
    result: { value?: unknown };
    exceptionDetails?: { text: string; exception?: { description?: string } };
  }>("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true }, p.sid, timeoutMs);
  if (r.exceptionDetails)
    throw new Error(
      "page threw: " + (r.exceptionDetails.exception?.description ?? r.exceptionDetails.text),
    );
  return r.result.value as T;
}

export function waitJs<T = unknown>(
  p: PageCdp,
  expression: string,
  timeoutMs: number,
  label = expression,
): Promise<T> {
  return until(() => evaluate<T>(p, expression, 10_000), timeoutMs, label, 150);
}

/** Navigates and waits for the load event of the new document. */
export async function navigate(p: PageCdp, url: string, timeoutMs = 30_000): Promise<number> {
  const t0 = performance.now();
  const loaded = p.cdp.waitFor("Page.loadEventFired", (e) => e.sessionId === p.sid, timeoutMs);
  const r = await p.cdp.send<{ errorText?: string }>("Page.navigate", { url }, p.sid, timeoutMs);
  if (r.errorText) {
    loaded.catch(() => {});
    throw new CheckFailed("navigation to " + url + " failed: " + r.errorText);
  }
  await loaded;
  return performance.now() - t0;
}

/** Real (trusted) mouse click at the centre of the first element matching selector. */
export async function click(p: PageCdp, selector: string) {
  const box = await waitJs<{ x: number; y: number }>(
    p,
    "(()=>{const e=document.querySelector(" +
      JSON.stringify(selector) +
      ");if(!e)return null;e.scrollIntoView({block:'center'});const r=e.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()",
    15_000,
    "element " + selector,
  );
  for (const type of ["mouseMoved", "mousePressed", "mouseReleased"]) {
    await p.cdp.send(
      "Input.dispatchMouseEvent",
      { type, x: box.x, y: box.y, button: "left", clickCount: type === "mouseMoved" ? 0 : 1 },
      p.sid,
    );
  }
}

export const dataset = (key: string) => "document.body && document.body.dataset." + key;
