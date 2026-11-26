// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// The deterministic hard suite. Every case drives a real browser against the
// fixture server and checks an exact outcome; none uses a model. A case that
// needs a capability its provider lacks is skipped, never counted as a pass.
import { createHash, randomBytes } from "node:crypto";
import { fileBytes, fileDigest } from "../fixtures/content.ts";
import { Cdp } from "./cdp.ts";
import { fixtureJson } from "./fixture.ts";
import {
  type Ctx,
  check,
  click,
  dataset,
  evaluate,
  navigate,
  sleep,
  until,
  waitJs,
} from "./harness.ts";
import type { Cap, Session } from "./providers.ts";

export type Case = {
  id: string;
  area: string;
  title: string;
  needs?: Cap[];
  /** Excluded from the CI subset (slow or resource-heavy). */
  heavy?: boolean;
  timeoutMs?: number;
  run(ctx: Ctx): Promise<void>;
};

const sha = (b: Uint8Array) => createHash("sha256").update(b).digest("hex");
const rand = () => randomBytes(4).toString("hex");
const MiB = 1024 * 1024;

async function fresh(ctx: Ctx, opts = {}) {
  const s = await ctx.session(opts);
  const p = await ctx.page(s);
  return { s, p };
}

/** Polls the provider's download store until every expected file is present with the right digest. */
async function expectDownloads(ctx: Ctx, s: Session, want: Map<string, string>, timeoutMs: number) {
  let last = new Map<string, Uint8Array>();
  try {
    await until(
      async () => {
        last = await s.downloads();
        for (const [name, digest] of want) {
          const got = last.get(name);
          if (!got || sha(got) !== digest) return false;
        }
        return true;
      },
      timeoutMs,
      "downloads",
      1000,
    );
  } finally {
    const ok = [...want].filter(
      ([n, d]) => last.get(n) && sha(last.get(n) as Uint8Array) === d,
    ).length;
    ctx.note("downloadsComplete", ok + "/" + want.size);
    ctx.note("downloadsSeen", last.size);
  }
}

export const cases: Case[] = [
  {
    id: "frames.oopif",
    area: "frames",
    title: "Cross-site iframes run out of process and accept input in every frame",
    async run(ctx) {
      const s = await ctx.session();
      const { page, browser } = await ctx.pw(s);
      await page.goto(ctx.fx.httpA + "/oopif");
      await page.locator("#msgs").filter({ hasText: "grand-ready" }).waitFor({ timeout: 15_000 });
      const child = page.frameLocator("#child");
      await child.locator("#b").click();
      await page.locator("#msgs").filter({ hasText: "child-clicked" }).waitFor({ timeout: 10_000 });
      const msgs = await page.locator("#msgs").textContent();
      check(
        msgs?.includes(new URL(ctx.fx.httpB).origin + "|child-clicked"),
        "child postMessage origin wrong: " + msgs,
      );
      await child.frameLocator("#grand").locator("#g").fill("typed-in-grandchild");
      check(
        (await child.frameLocator("#grand").locator("#g").inputValue()) === "typed-in-grandchild",
        "grandchild input lost text",
      );
      const cdp = await browser.newBrowserCDPSession();
      const { targetInfos } = (await cdp.send("Target.getTargets")) as {
        targetInfos: { type: string; url: string }[];
      };
      const oopifs = targetInfos.filter((t) => t.type === "iframe");
      ctx.note("iframeTargets", oopifs.length);
      check(oopifs.length >= 2, "expected 2 out-of-process frames, found " + oopifs.length);
    },
  },
  {
    id: "dom.shadow",
    area: "dom",
    title: "Nested open shadow roots are clickable; closed roots are visible to CDP",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/shadow");
      await click(p, "x-outer");
      // Locate the deep button through three shadow roots and click it with a trusted event.
      const box = await waitJs<{ x: number; y: number }>(
        p,
        "(()=>{const b=document.querySelector('x-outer')?.shadowRoot?.querySelector('x-mid')?.shadowRoot?.querySelector('x-inner')?.shadowRoot?.querySelector('#deep');if(!b)return null;const r=b.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()",
        10_000,
      );
      for (const type of ["mousePressed", "mouseReleased"])
        await p.cdp.send(
          "Input.dispatchMouseEvent",
          { type, x: box.x, y: box.y, button: "left", clickCount: 1 },
          p.sid,
        );
      await waitJs(p, dataset("deep") + "==='1'", 5_000, "deep click counted");
      const { root } = await p.cdp.send<{ root: unknown }>(
        "DOM.getDocument",
        { depth: -1, pierce: true },
        p.sid,
      );
      const tree = JSON.stringify(root);
      check(
        tree.includes("closed-secret"),
        "closed shadow root content missing from DOM.getDocument(pierce)",
      );
      check(tree.includes('"shadowRootType":"closed"'), "closed shadow root not reported");
      const s2 = await ctx.session();
      const { page } = await ctx.pw(s2);
      await page.goto(ctx.fx.httpA + "/shadow");
      await page.locator("#deepinput").fill("pierced");
      await page.locator("#deep").click();
      check(
        (await page.locator("#deepinput").inputValue()) === "pierced",
        "Playwright could not fill through shadow roots",
      );
    },
  },
  {
    id: "spa.routing",
    area: "spa",
    title: "Client-routed SPA: lazy chunk, infinite list to item 300, detail fetch, history back",
    async run(ctx) {
      const s = await ctx.session();
      const { page } = await ctx.pw(s);
      await page.goto(ctx.fx.httpA + "/spa/");
      const boot = await page.evaluate(() => (window as unknown as { __boot: number }).__boot);
      await page.locator("#items").click();
      await page.locator("#item-49").waitFor({ timeout: 10_000 });
      for (let i = 0; i < 40; i++) {
        if (await page.locator("#item-300").count()) break;
        await page.locator("#sentinel").scrollIntoViewIfNeeded();
        await page.waitForTimeout(150);
      }
      await page.locator("#item-300").click();
      await page.locator("#sum").waitFor({ timeout: 10_000 });
      const want = createHash("sha256").update("item-300").digest("hex").slice(0, 16);
      check((await page.locator("#sum").textContent()) === want, "detail checksum mismatch");
      check(page.url().endsWith("/spa/items/300"), "URL did not route: " + page.url());
      await page.goBack();
      await page.locator("#view").filter({ hasText: "items" }).waitFor({ timeout: 10_000 });
      check(
        (await page.evaluate(() => (window as unknown as { __boot: number }).__boot)) === boot,
        "SPA did a full page load",
      );
    },
  },
  {
    id: "net.websocket",
    area: "network",
    title: "WebSocket over TLS: 50 ordered echoes plus a binary frame",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpsA + "/ws-page");
      const raw = await waitJs<string>(p, dataset("result"), 15_000, "websocket result");
      const r = JSON.parse(raw);
      check(r.ok === true && r.count === 50 && r.bin === 4096, "websocket result " + raw);
    },
  },
  {
    id: "net.sse",
    area: "network",
    title: "Server-sent events survive a dropped stream and resume from Last-Event-ID",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/sse-page");
      const got = await waitJs<string>(p, dataset("result"), 15_000, "sse result");
      const want = Array.from({ length: 10 }, (_, i) => i + 1 + ":e" + (i + 1)).join(",");
      check(got === want, "sse got " + got);
    },
  },
  {
    id: "net.service-worker",
    area: "network",
    title: "Service worker registers, takes control after reload and answers a fetch",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpsA + "/sw/page.html");
      await waitJs(p, dataset("registered") + "||" + dataset("error"), 15_000, "sw registration");
      const err = await evaluate<string | undefined>(p, dataset("error"));
      check(!err, "sw registration failed: " + err);
      await navigate(p, ctx.fx.httpsA + "/sw/page.html");
      const r = await waitJs<string>(p, dataset("result"), 15_000, "sw response");
      check(r === "from-sw:" + ctx.fx.httpsA + "/sw/", "sw answered " + r);
    },
  },
  {
    id: "files.upload-large",
    area: "files",
    title: "100 MiB file upload through a file input arrives byte-identical",
    heavy: true,
    timeoutMs: 300_000,
    async run(ctx) {
      // 100 MiB is OpenBase's default OPENBASE_UPLOAD_MAX_BYTES; larger files need that raised.
      const size = Number(process.env.BENCH_UPLOAD_MIB ?? 100) * MiB;
      const name = "big-" + rand() + ".bin";
      const data = fileBytes(name, size);
      const { s, p } = await fresh(ctx);
      const t0 = performance.now();
      const path = await s.upload(name, data);
      ctx.note("stageMs", Math.round(performance.now() - t0));
      await navigate(p, ctx.fx.httpA + "/upload-page");
      const { root } = await p.cdp.send<{ root: { nodeId: number } }>("DOM.getDocument", {}, p.sid);
      const { nodeId } = await p.cdp.send<{ nodeId: number }>(
        "DOM.querySelector",
        { nodeId: root.nodeId, selector: "#f" },
        p.sid,
      );
      await p.cdp.send("DOM.setFileInputFiles", { nodeId, files: [path] }, p.sid);
      await click(p, "#go");
      const raw = await waitJs<string>(p, dataset("result"), 240_000, "upload result");
      check(raw.startsWith("{"), "upload failed: " + raw);
      const r = JSON.parse(raw);
      ctx.note("browserToServerMs", r.ms);
      check(r.bytes === size, "server got " + r.bytes + " bytes, want " + size);
      check(r.sha256 === sha(data), "uploaded bytes differ");
    },
  },
  {
    id: "files.download-large",
    area: "files",
    title: "200 MiB HTTPS download lands in the provider's download store intact",
    heavy: true,
    timeoutMs: 300_000,
    async run(ctx) {
      const size = 200 * MiB;
      const name = "dl-" + rand() + ".bin";
      const { s, p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpsA + "/download-page?name=" + name + "&size=" + size);
      await click(p, "#dl");
      await expectDownloads(ctx, s, new Map([[name, fileDigest(name, size)]]), 240_000);
    },
  },
  {
    id: "files.download-http",
    area: "files",
    title: "A download from a plain-HTTP page completes (no silent insecure-download hold)",
    timeoutMs: 60_000,
    async run(ctx) {
      const size = MiB;
      const name = "h-" + rand() + ".bin";
      const { s, p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/download-page?name=" + name + "&size=" + size);
      await click(p, "#dl");
      await expectDownloads(ctx, s, new Map([[name, fileDigest(name, size)]]), 40_000);
    },
  },
  {
    id: "files.download-many",
    area: "files",
    title: "Twenty simultaneous downloads from one click all complete intact",
    timeoutMs: 120_000,
    async run(ctx) {
      const prefix = "m" + rand();
      const size = MiB;
      const { s, p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpsA + "/many-downloads?n=20&size=" + size + "&prefix=" + prefix);
      await click(p, "#go");
      const want = new Map<string, string>();
      for (let i = 0; i < 20; i++)
        want.set(prefix + "-" + i + ".bin", fileDigest(prefix + "-" + i + ".bin", size));
      await expectDownloads(ctx, s, want, 90_000);
    },
  },
  {
    id: "tabs.popups",
    area: "tabs",
    title: "window.open popups and target=_blank tabs are reachable and talk to their opener",
    async run(ctx) {
      const s = await ctx.session();
      const { page, context } = await ctx.pw(s);
      await page.goto(ctx.fx.httpA + "/popup");
      const [popup] = await Promise.all([
        context.waitForEvent("page", { timeout: 10_000 }),
        page.locator("#open").click(),
      ]);
      await popup.locator("#child").waitFor({ timeout: 10_000 });
      const [tab] = await Promise.all([
        context.waitForEvent("page", { timeout: 10_000 }),
        page.locator("#tab").click(),
      ]);
      await tab.locator("#child").waitFor({ timeout: 10_000 });
      await page.locator("#msgs").filter({ hasText: "child-2" }).waitFor({ timeout: 10_000 });
      check(
        (await page.locator("#msgs").textContent()) === "child-1;child-2;",
        "opener messages wrong",
      );
      check(context.pages().length >= 3, "expected 3 pages, have " + context.pages().length);
      await page.bringToFront();
      await page.locator("#late").click();
      const late = await page.waitForFunction(() => document.body.dataset.late, undefined, {
        timeout: 12_000,
      });
      ctx.note("popupWithoutGesture", await late.jsonValue());
    },
  },
  {
    id: "dialogs.alert-confirm-prompt",
    area: "dialogs",
    title: "alert, confirm and prompt are reported and can be answered",
    async run(ctx) {
      const s = await ctx.session();
      const { page } = await ctx.pw(s);
      const seen: string[] = [];
      page.on("dialog", (d) => {
        seen.push(d.type() + ":" + d.message());
        if (d.type() === "confirm") void d.dismiss();
        else if (d.type() === "prompt") void d.accept("evals");
        else void d.accept();
      });
      await page.goto(ctx.fx.httpA + "/dialogs");
      await page.locator("#a").click();
      await page.locator("#c").click();
      await page.locator("#p").click();
      await page.waitForFunction(() => document.body.dataset.prompt, undefined, { timeout: 5_000 });
      const d = await page.evaluate(() => ({ ...document.body.dataset }));
      check(
        d.alert === "done" && d.confirm === "false" && d.prompt === "evals",
        "dialog results " + JSON.stringify(d),
      );
      check(
        seen.join("|") === "alert:hello-alert|confirm:sure?|prompt:name?",
        "dialogs seen " + seen.join("|"),
      );
    },
  },
  {
    id: "dialogs.beforeunload",
    area: "dialogs",
    title: "beforeunload prompt blocks navigation until it is accepted",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/beforeunload");
      await click(p, "#t");
      await p.cdp.send("Input.insertText", { text: "unsaved" }, p.sid);
      const opening = p.cdp.waitFor(
        "Page.javascriptDialogOpening",
        (e) => e.sessionId === p.sid,
        10_000,
      );
      void p.cdp.send("Page.navigate", { url: ctx.fx.httpA + "/" }, p.sid).catch(() => {});
      const ev = await opening;
      check(ev.params.type === "beforeunload", "dialog type " + String(ev.params.type));
      await p.cdp.send("Page.handleJavaScriptDialog", { accept: false }, p.sid);
      await sleep(500);
      check(
        (await evaluate<string>(p, "location.pathname")) === "/beforeunload",
        "navigation happened despite dismiss",
      );
      const again = p.cdp.waitFor(
        "Page.javascriptDialogOpening",
        (e) => e.sessionId === p.sid,
        10_000,
      );
      const loaded = p.cdp.waitFor("Page.loadEventFired", (e) => e.sessionId === p.sid, 15_000);
      void p.cdp.send("Page.navigate", { url: ctx.fx.httpA + "/" }, p.sid).catch(() => {});
      await again;
      await p.cdp.send("Page.handleJavaScriptDialog", { accept: true }, p.sid);
      await loaded;
      check(
        (await evaluate<string>(p, "location.pathname")) === "/",
        "navigation blocked after accept",
      );
    },
  },
  {
    id: "perm.geolocation",
    area: "permissions",
    title: "Granted geolocation permission and an overridden position reach the page",
    async run(ctx) {
      const s = await ctx.session();
      const { page, context } = await ctx.pw(s);
      await context.grantPermissions(["geolocation"], { origin: ctx.fx.httpsA });
      await context.setGeolocation({ latitude: 12.9716, longitude: 77.5946 });
      await page.goto(ctx.fx.httpsA + "/geo");
      await page.locator("#go").click();
      const r = await page.waitForFunction(() => document.body.dataset.result, undefined, {
        timeout: 10_000,
      });
      check((await r.jsonValue()) === "12.9716,77.5946", "geolocation " + (await r.jsonValue()));
      check(
        (await page.evaluate(() => document.body.dataset.perm)) === "granted",
        "permission state not granted",
      );
    },
  },
  {
    id: "perm.clipboard",
    area: "permissions",
    title: "Clipboard write then read round-trips in a focused page",
    async run(ctx) {
      const s = await ctx.session();
      const { page, context } = await ctx.pw(s);
      await context.grantPermissions(["clipboard-read", "clipboard-write"], {
        origin: ctx.fx.httpsA,
      });
      await page.goto(ctx.fx.httpsA + "/clipboard");
      await page.bringToFront();
      await page.locator("#go").click();
      const r = String(
        await (
          await page.waitForFunction(() => document.body.dataset.result, undefined, {
            timeout: 10_000,
          })
        ).jsonValue(),
      );
      check(r.startsWith("ok:"), "clipboard " + r);
    },
  },
  {
    id: "input.drag-drop",
    area: "input",
    title: "HTML5 drag and drop carries its dataTransfer payload",
    async run(ctx) {
      const s = await ctx.session();
      const { page } = await ctx.pw(s);
      await page.goto(ctx.fx.httpA + "/dnd");
      await page.dragAndDrop("#src", "#dst");
      const r = await page.evaluate(() => document.body.dataset.dropped);
      check(r === "payload-42", "dropped " + r);
    },
  },
  {
    id: "render.canvas-webgl",
    area: "render",
    title: "2D canvas pixels exact; WebGL and WebGL2 contexts exist and render",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/canvas");
      const raw = await waitJs<string>(p, dataset("result"), 10_000);
      const r = JSON.parse(raw);
      ctx.note("webglRenderer", r.webgl?.renderer ?? null);
      check(
        JSON.stringify(r.left) === "[0,255,0]" && JSON.stringify(r.right) === "[0,0,255]",
        "2D pixels " + raw,
      );
      check(r.webgl, "no WebGL context");
      check(r.webgl2, "no WebGL2 context");
      const near = (px: number[], want: number[]) =>
        px.every((v, i) => Math.abs(v - (want[i] as number)) <= 2);
      check(near(r.webgl.pixel, [51, 102, 153]), "WebGL pixel " + JSON.stringify(r.webgl.pixel));
    },
  },
  {
    id: "media.video-autoplay",
    area: "media",
    title: "Muted video autoplays and advances",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/video");
      const raw = await waitJs<string>(p, dataset("result"), 10_000);
      const r = JSON.parse(raw);
      ctx.note("unmutedAutoplayBlocked", r.unmutedPaused);
      check(!(await evaluate(p, dataset("error"))), "video error");
      check(r.paused === false && r.time > 0.5 && r.w === 320, "video " + raw);
    },
  },
  {
    id: "security.csp-strict",
    area: "security",
    title:
      "Strict CSP + Trusted Types page works under automation (and recording) with zero violations",
    async run(ctx) {
      const record = ctx.provider.caps.has("recording");
      const { p } = await fresh(ctx, record ? { recordSession: true } : {});
      ctx.note("recording", record);
      await navigate(p, ctx.fx.httpA + "/csp");
      await waitJs(p, "window.__cspReady===true", 5_000);
      await click(p, "#name");
      await p.cdp.send("Input.insertText", { text: "csp" }, p.sid);
      await click(p, "#b");
      await waitJs(
        p,
        "document.getElementById('out').textContent==='hi csp'",
        5_000,
        "page script ran",
      );
      await sleep(1000);
      const v = await evaluate<string | undefined>(p, dataset("violations"));
      check(!v, v + " CSP violations reported by the page");
    },
  },
  {
    id: "security.http-auth",
    area: "security",
    title: "HTTP Basic auth challenge answered through Fetch.authRequired",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await p.cdp.send(
        "Fetch.enable",
        { handleAuthRequests: true, patterns: [{ urlPattern: "*" }] },
        p.sid,
      );
      let challenges = 0;
      p.cdp.on((e) => {
        if (e.sessionId !== p.sid) return;
        if (e.method === "Fetch.requestPaused")
          void p.cdp
            .send("Fetch.continueRequest", { requestId: e.params.requestId }, p.sid)
            .catch(() => {});
        if (e.method === "Fetch.authRequired") {
          challenges++;
          void p.cdp
            .send(
              "Fetch.continueWithAuth",
              {
                requestId: e.params.requestId,
                authChallengeResponse: {
                  response: "ProvideCredentials",
                  username: "evals",
                  password: "s3cret",
                },
              },
              p.sid,
            )
            .catch(() => {});
        }
      });
      await navigate(p, ctx.fx.httpA + "/auth/secret");
      check(
        (await evaluate(p, "document.getElementById('r').textContent")) === "secret ok",
        "not authenticated",
      );
      check(challenges === 1, "auth challenges " + challenges);
      await p.cdp.send("Fetch.disable", {}, p.sid);
    },
  },
  {
    id: "state.context-persist",
    area: "state",
    title: "Cookies and localStorage persist across sessions through a context, and nowhere else",
    needs: ["contexts"],
    timeoutMs: 180_000,
    async run(ctx) {
      const id = await ctx.provider.createContext();
      ctx.defer(() => ctx.provider.deleteContext(id));
      const v = "v" + rand();
      const a = await ctx.session({ context: { id, persist: true } });
      const pa = await ctx.page(a);
      await navigate(pa, ctx.fx.httpsA + "/cookie-set?v=" + v);
      await waitJs(pa, dataset("done"), 5_000);
      pa.cdp.close();
      await a.release();
      if (ctx.provider.caps.has("lifecycle"))
        await until(async () => (await a.status()) !== "RUNNING", 60_000, "first session to end");
      const t0 = Date.now();
      const b = await until(
        async () => {
          try {
            return await ctx.session({ context: { id, persist: true } });
          } catch (error) {
            if (String(error).includes("409") || String(error).toLowerCase().includes("in use"))
              return undefined;
            throw error;
          }
        },
        60_000,
        "context to be free",
        1000,
      );
      ctx.note("contextReuseWaitMs", Date.now() - t0);
      const pb = await ctx.page(b);
      await navigate(pb, ctx.fx.httpsA + "/cookie-get");
      const r = JSON.parse(await waitJs<string>(pb, dataset("result"), 5_000));
      ctx.note("sessionCookiePersisted", String(r.cookie).includes("evals_session=" + v));
      check(String(r.cookie).includes("evals_persist=" + v), "persistent cookie lost: " + r.cookie);
      check(r.ls === v, "localStorage lost: " + r.ls);
      const c = await ctx.session();
      const pc = await ctx.page(c);
      await navigate(pc, ctx.fx.httpsA + "/cookie-get");
      const rc = JSON.parse(await waitJs<string>(pc, dataset("result"), 5_000));
      check(
        !String(rc.cookie).includes(v) && rc.ls !== v,
        "context state leaked into a session without it",
      );
    },
  },
  {
    id: "net.proxy-auth",
    area: "network",
    title: "External authenticated proxy carries HTTP and CONNECT traffic",
    needs: ["proxyAuth"],
    async run(ctx) {
      const user = "evals-" + rand();
      const { p } = await fresh(ctx, {
        proxy: { server: ctx.fx.proxy, username: user, password: "proxypass" },
      });
      await navigate(p, ctx.fx.httpA + "/whoami");
      const w = JSON.parse(await evaluate<string>(p, "document.body.innerText"));
      await navigate(p, ctx.fx.httpsA + "/whoami");
      const log = await fixtureJson<{ user: string; method: string; target: string }[]>(
        ctx.fx,
        "/proxy-log",
      );
      const mine = log.filter((l) => l.user === user);
      // A proxy may see plain HTTP either as a forwarded GET or inside a CONNECT
      // tunnel; record which, since some proxies only allow CONNECT to port 443.
      const httpHost = new URL(ctx.fx.httpA).host;
      const httpHops = mine.filter((l) => l.target.includes(httpHost));
      ctx.note("plainHttpVia", w.via === user ? "forwarded GET" : httpHops.map((l) => l.method));
      check(w.via === user || httpHops.length > 0, "plain HTTP did not go through the proxy");
      check(
        mine.some((l) => l.method === "CONNECT" && l.target.includes(new URL(ctx.fx.httpsA).host)),
        "no CONNECT tunnel through the proxy for HTTPS",
      );
    },
  },
  {
    id: "resilience.renderer-crash",
    area: "resilience",
    title: "A crashed renderer is reported and the same tab recovers on navigation",
    async run(ctx) {
      const { s, p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/crash-page");
      await p.cdp.send("Inspector.enable", {}, p.sid);
      const crashed = p.cdp.waitFor(
        "Inspector.targetCrashed",
        (e) => e.sessionId === p.sid,
        10_000,
      );
      void p.cdp.send("Page.crash", {}, p.sid).catch(() => {});
      await crashed;
      await navigate(p, ctx.fx.httpA + "/crash-page");
      check(
        (await evaluate(p, "document.getElementById('r').textContent")) === "alive",
        "tab did not recover",
      );
      if (ctx.provider.caps.has("lifecycle"))
        check((await s.status()) === "RUNNING", "session ended after a renderer crash");
      const other = await Cdp.connect(s.connectUrl);
      try {
        const v = await other.send<{ product: string }>("Browser.getVersion");
        check(v.product, "browser unresponsive after crash");
      } finally {
        other.close();
      }
    },
  },
  {
    id: "lifecycle.reconnect-keepalive",
    area: "lifecycle",
    title: "keepAlive session survives a client disconnect; page state intact on reconnect",
    needs: ["lifecycle"],
    timeoutMs: 120_000,
    async run(ctx) {
      const s = await ctx.session({ keepAlive: true });
      const p = await ctx.page(s);
      await navigate(p, ctx.fx.httpA + "/spa/");
      const marker = rand();
      await evaluate(p, "window.__marker=" + JSON.stringify(marker));
      p.cdp.close();
      await sleep(Number(process.env.BENCH_GRACE_WAIT_MS ?? 8000));
      check((await s.status()) === "RUNNING", "keepAlive session ended after disconnect");
      const q = await ctx.page(s);
      check((await evaluate(q, "window.__marker")) === marker, "page state lost across reconnect");
      q.cdp.close();
      const t0 = Date.now();
      await s.release();
      const final = await until(
        async () => {
          const st = await s.status();
          return st !== "RUNNING" ? st : undefined;
        },
        30_000,
        "release",
      );
      ctx.note("releaseMs", Date.now() - t0);
      check(final === "COMPLETED", "released session ended " + final);
    },
  },
  {
    id: "lifecycle.disconnect-ends",
    area: "lifecycle",
    title: "Without keepAlive the session ends shortly after the last client leaves",
    needs: ["lifecycle"],
    timeoutMs: 90_000,
    async run(ctx) {
      const s = await ctx.session();
      const cdp = await ctx.cdp(s);
      await cdp.send("Browser.getVersion");
      const t0 = Date.now();
      cdp.close();
      const st = await until(
        async () => {
          const v = await s.status();
          return v !== "RUNNING" ? v : undefined;
        },
        60_000,
        "session to end after disconnect",
        250,
      );
      ctx.note("endAfterDisconnectMs", Date.now() - t0);
      check(st === "COMPLETED", "ended as " + st);
    },
  },
  {
    id: "lifecycle.timeout",
    area: "lifecycle",
    title: "A 60 s session timeout is enforced while a client is still connected",
    needs: ["lifecycle"],
    heavy: true,
    timeoutMs: 150_000,
    async run(ctx) {
      const s = await ctx.session({ timeout: 60, keepAlive: false });
      const cdp = await ctx.cdp(s);
      await cdp.send("Browser.getVersion");
      const t0 = Date.now() - s.createdMs;
      const keep = setInterval(() => void cdp.send("Browser.getVersion").catch(() => {}), 2000);
      try {
        const st = await until(
          async () => {
            const v = await s.status();
            return v !== "RUNNING" ? v : undefined;
          },
          110_000,
          "timeout to fire",
          500,
        );
        const ended = Date.now() - t0;
        ctx.note("endedAfterMs", ended);
        check(st === "TIMED_OUT", "status " + st);
        check(ended < 75_000, "timeout overshot by " + (ended - 60_000) + " ms");
        const closed = await Promise.race([
          cdp.closed.then(() => true),
          sleep(15_000).then(() => false),
        ]);
        check(closed, "CDP connection still open after timeout");
      } finally {
        clearInterval(keep);
      }
    },
  },
  {
    id: "isolation.concurrent",
    area: "isolation",
    title: "Six concurrent sessions keep cookies and storage to themselves",
    timeoutMs: 120_000,
    async run(ctx) {
      const n = 6;
      const sessions = await Promise.all(Array.from({ length: n }, () => ctx.session()));
      const values = sessions.map(() => "iso" + rand());
      const pages = await Promise.all(sessions.map((s) => ctx.page(s)));
      await Promise.all(
        pages.map((p, i) => navigate(p, ctx.fx.httpsA + "/cookie-set?v=" + values[i])),
      );
      await Promise.all(pages.map((p) => navigate(p, ctx.fx.httpsA + "/cookie-get")));
      const results = await Promise.all(
        pages.map((p) => waitJs<string>(p, dataset("result"), 5_000)),
      );
      results.forEach((raw, i) => {
        const r = JSON.parse(raw);
        const others = values.filter((_, j) => j !== i);
        check(
          String(r.cookie).includes("evals_persist=" + values[i]) && r.ls === values[i],
          "session " + i + " lost its own state: " + raw,
        );
        check(
          !others.some((o) => String(r.cookie).includes(o as string) || r.ls === o),
          "session " + i + " sees another session's state: " + raw,
        );
      });
      if (ctx.provider.caps.has("debugApi")) {
        const ids = new Set(sessions.map((s) => s.id));
        check(ids.size === n, "duplicate session ids");
      }
    },
  },
  {
    id: "cdp.network-fetch",
    area: "cdp",
    title: "Network events are complete and Fetch can rewrite requests and fulfil responses",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await p.cdp.send("Network.enable", {}, p.sid);
      const sent = new Map<string, string>();
      const finished = new Set<string>();
      p.cdp.on((e) => {
        if (e.sessionId !== p.sid) return;
        if (e.method === "Network.requestWillBeSent")
          sent.set(String(e.params.requestId), String((e.params.request as { url: string }).url));
        if (e.method === "Network.loadingFinished") finished.add(String(e.params.requestId));
      });
      await navigate(p, ctx.fx.httpA + "/load/heavy");
      await sleep(500);
      const heavy = [...sent.values()].filter((u) => u.includes("/load/"));
      ctx.note("requestsSeen", heavy.length);
      check(heavy.length === 49, "expected 49 requests for /load/heavy, saw " + heavy.length);
      check(
        [...sent.keys()].every((id) => finished.has(id)),
        "some requests never finished",
      );
      const docId = [...sent].find(([, u]) => u.endsWith("/load/heavy"))?.[0];
      const body = await p.cdp.send<{ body: string }>(
        "Network.getResponseBody",
        { requestId: docId },
        p.sid,
      );
      check(body.body.includes("<h1>heavy</h1>"), "getResponseBody wrong");
      await p.cdp.send(
        "Fetch.enable",
        {
          patterns: [
            { urlPattern: "*/api/echo-headers*", requestStage: "Request" },
            { urlPattern: "*/load/simple*", requestStage: "Response" },
          ],
        },
        p.sid,
      );
      p.cdp.on((e) => {
        if (e.sessionId !== p.sid || e.method !== "Fetch.requestPaused") return;
        const url = String((e.params.request as { url: string }).url);
        if (url.includes("/api/echo-headers")) {
          const headers = Object.entries(e.params.request as { headers: Record<string, string> })
            .length
            ? (e.params.request as { headers: Record<string, string> }).headers
            : {};
          void p.cdp.send(
            "Fetch.continueRequest",
            {
              requestId: e.params.requestId,
              headers: [
                ...Object.entries(headers).map(([name, value]) => ({ name, value })),
                { name: "x-evals", value: "rewritten" },
              ],
            },
            p.sid,
          );
        } else {
          const html = "<!doctype html><title>f</title><h1 id=f>fulfilled</h1>";
          void p.cdp.send(
            "Fetch.fulfillRequest",
            {
              requestId: e.params.requestId,
              responseCode: 200,
              responseHeaders: [{ name: "content-type", value: "text/html" }],
              body: Buffer.from(html).toString("base64"),
            },
            p.sid,
          );
        }
      });
      await navigate(p, ctx.fx.httpA + "/api/echo-headers");
      const echoed = JSON.parse(await evaluate<string>(p, "document.body.innerText"));
      check(echoed["x-evals"] === "rewritten", "request header not rewritten");
      await navigate(p, ctx.fx.httpA + "/load/simple");
      check(
        (await evaluate(p, "document.getElementById('f')?.textContent")) === "fulfilled",
        "response not fulfilled",
      );
      await p.cdp.send("Fetch.disable", {}, p.sid);
    },
  },
  {
    id: "cdp.emulation",
    area: "cdp",
    title: "Device metrics, UA, timezone, locale, colour scheme and touch overrides all apply",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await p.cdp.send(
        "Emulation.setDeviceMetricsOverride",
        { width: 375, height: 812, deviceScaleFactor: 3, mobile: true },
        p.sid,
      );
      await p.cdp.send(
        "Emulation.setUserAgentOverride",
        { userAgent: "EvalsBot/1.0 (Mobile)" },
        p.sid,
      );
      await p.cdp.send("Emulation.setTimezoneOverride", { timezoneId: "Asia/Tokyo" }, p.sid);
      await p.cdp.send("Emulation.setLocaleOverride", { locale: "fr-FR" }, p.sid);
      await p.cdp.send(
        "Emulation.setEmulatedMedia",
        { features: [{ name: "prefers-color-scheme", value: "dark" }] },
        p.sid,
      );
      await p.cdp.send(
        "Emulation.setTouchEmulationEnabled",
        { enabled: true, maxTouchPoints: 5 },
        p.sid,
      );
      await navigate(p, ctx.fx.httpA + "/emulation");
      const r = JSON.parse(await evaluate<string>(p, "snap()"));
      const want = {
        w: 375,
        h: 812,
        dpr: 3,
        ua: "EvalsBot/1.0 (Mobile)",
        tz: "Asia/Tokyo",
        lang: "fr-FR",
        dark: true,
        touch: 5,
      };
      for (const [k, v] of Object.entries(want))
        check(r[k] === v, k + " = " + JSON.stringify(r[k]) + ", want " + JSON.stringify(v));
      const echoed = await (await fetch(ctx.fx.api + "/proxy-log")).ok;
      check(echoed, "fixture unreachable");
    },
  },
  {
    id: "cdp.input",
    area: "cdp",
    title: "Input domain: trusted clicks at exact coordinates, typing with Enter, wheel scrolling",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/input");
      for (const type of ["mouseMoved", "mousePressed", "mouseReleased"])
        await p.cdp.send(
          "Input.dispatchMouseEvent",
          { type, x: 360, y: 220, button: "left", clickCount: type === "mouseMoved" ? 0 : 1 },
          p.sid,
        );
      await click(p, "#t");
      for (const ch of "hello") {
        await p.cdp.send(
          "Input.dispatchKeyEvent",
          { type: "keyDown", key: ch, text: ch, code: "Key" + ch.toUpperCase() },
          p.sid,
        );
        await p.cdp.send(
          "Input.dispatchKeyEvent",
          { type: "keyUp", key: ch, code: "Key" + ch.toUpperCase() },
          p.sid,
        );
      }
      await p.cdp.send(
        "Input.dispatchKeyEvent",
        { type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, text: "\r" },
        p.sid,
      );
      await p.cdp.send(
        "Input.dispatchKeyEvent",
        { type: "keyUp", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 },
        p.sid,
      );
      await p.cdp.send(
        "Input.dispatchMouseEvent",
        { type: "mouseWheel", x: 200, y: 400, deltaX: 0, deltaY: 600 },
        p.sid,
      );
      const scrolled = await waitJs<string>(p, dataset("scroll"), 5_000, "scroll event");
      const log = await evaluate<string[]>(p, "window.inputLog");
      check(log[0] === "click:true:360,220", "click log " + JSON.stringify(log));
      check(log.includes("submit:hello"), "typing log " + JSON.stringify(log));
      check(Number(scrolled) >= 500, "scrolled to " + scrolled);
    },
  },
  {
    id: "stealth.fingerprint",
    area: "stealth",
    title:
      "No automation tells: webdriver false, no Headless brand, plugins, window.chrome, consistent permissions",
    async run(ctx) {
      const { p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/fingerprint");
      const r = JSON.parse(await waitJs<string>(p, dataset("result"), 5_000));
      ctx.note("fingerprint", {
        webdriver: r.webdriver,
        plugins: r.plugins,
        renderer: r.renderer,
        ua: r.ua,
        brands: r.brands,
        notif: r.notif,
        notifPerm: r.notifPerm,
        outer: r.outer,
        screen: r.screen,
        hc: r.hc,
      });
      const tells: string[] = [];
      if (r.webdriver !== false) tells.push("navigator.webdriver=" + r.webdriver);
      if (/headless/i.test(r.ua)) tells.push("HeadlessChrome in UA");
      if ((r.brands ?? []).some((b: string) => /headless/i.test(b))) tells.push("Headless brand");
      if (!(r.plugins > 0)) tells.push("no plugins");
      if (r.chrome !== "object") tells.push("window.chrome missing");
      if (r.notif === "denied" && r.notifPerm === "prompt")
        tells.push("Notification.permission denied but query says prompt");
      // Inline scripts in a page that commits to a fresh renderer can read
      // outerWidth/outerHeight 0: Chromium sends the window's screen rects to
      // a new renderer in a separate IPC after the widget is created (seen
      // in plain Chromium with no OpenBase in front, docs/benchmarks.md,
      // "Speed"). The parse-time value is noted; the tell is a window that
      // still has no size once the page has loaded.
      const outer = await evaluate<number[]>(p, "[outerWidth, outerHeight]");
      if (!(r.outer[0] > 0 && r.outer[1] > 0)) ctx.note("outerZeroAtParse", r.outer);
      if (!((outer[0] ?? 0) > 0 && (outer[1] ?? 0) > 0)) tells.push("outer window size 0");
      if (/swiftshader|llvmpipe/i.test(String(r.renderer)))
        ctx.note("softwareRenderer", r.renderer);
      check(tells.length === 0, tells.join("; "));
    },
  },
  {
    id: "liveview.screencast",
    area: "liveview",
    title: "Live view streams frames of the current page and refuses non-allowlisted CDP",
    needs: ["liveView", "debugApi"],
    async run(ctx) {
      const { s, p } = await fresh(ctx);
      await navigate(p, ctx.fx.httpA + "/color?c=00ff00");
      const debug = await s.api!.ok<{ pages: { id: string; debuggerFullscreenUrl: string }[] }>(
        "GET",
        "/v1/sessions/" + s.id + "/debug",
      );
      const viewer = debug.pages[0]?.debuggerFullscreenUrl ?? "";
      const live = liveWsUrl(viewer, s.api!.base);
      check(live, "no live view websocket for " + viewer);
      const lv = await Cdp.connect(live);
      ctx.defer(async () => lv.close());
      const frame = lv.waitFor("Page.screencastFrame", () => true, 15_000);
      await lv.send("Page.startScreencast", { format: "jpeg", quality: 60, everyNthFrame: 1 });
      const f = await frame;
      check(String(f.params.data).length > 100, "empty frame");
      let refused = false;
      try {
        await lv.send("Runtime.evaluate", { expression: "1+1" }, undefined, 5_000);
      } catch {
        refused = true;
      }
      check(refused, "live view allowed Runtime.evaluate");
    },
  },
  {
    id: "recording.replay",
    area: "recording",
    title: "A recorded session produces a playable replay after release",
    needs: ["recording"],
    heavy: true,
    timeoutMs: 240_000,
    async run(ctx) {
      const { s, p } = await fresh(ctx, { recordSession: true });
      for (const c of ["ff0000", "00ff00", "0000ff"]) {
        await navigate(p, ctx.fx.httpA + "/color?c=" + c);
        await sleep(1500);
      }
      p.cdp.close();
      await s.release();
      const t0 = Date.now();
      const replays = await until(
        async () => {
          const r = await s.api!.call<unknown>("GET", "/v1/sessions/" + s.id + "/replays");
          return r.status === 200 &&
            Array.isArray((r.body as { pages?: unknown[] })?.pages) &&
            (r.body as { pages: unknown[] }).pages.length > 0
            ? r.body
            : undefined;
        },
        180_000,
        "replay to be ready",
        2000,
      );
      ctx.note("replayReadyMs", Date.now() - t0);
      ctx.note("replay", JSON.stringify(replays).slice(0, 300));
    },
  },
  {
    id: "tabs.many",
    area: "tabs",
    title: "Twenty tabs load a heavy page at once",
    timeoutMs: 120_000,
    async run(ctx) {
      const s = await ctx.session();
      const { context } = await ctx.pw(s);
      const t0 = performance.now();
      const pages = await Promise.all(Array.from({ length: 20 }, () => context.newPage()));
      await Promise.all(
        pages.map((pg) =>
          pg.goto(ctx.fx.httpA + "/load/heavy", { waitUntil: "load", timeout: 60_000 }),
        ),
      );
      const rows = await Promise.all(pages.map((pg) => pg.locator("#rows > div").count()));
      ctx.note("allLoadedMs", Math.round(performance.now() - t0));
      check(
        rows.every((n) => n === 3000),
        "rows " + rows.join(","),
      );
      await Promise.all(pages.map((pg) => pg.close()));
    },
  },
];

/**
 * The live-view page WebSocket for a page's debuggerFullscreenUrl. OpenBase
 * serves /live/{id}?pageId=..&signingKey=.. with its socket at /live/{id}/ws;
 * Browserbase's viewer carries the socket in a wss= query parameter.
 */
export function liveWsUrl(viewer: string, apiBase: string): string {
  try {
    const u = new URL(viewer, apiBase);
    const ws = u.searchParams.get("wss") ?? u.searchParams.get("ws");
    if (ws) return (u.searchParams.has("wss") ? "wss://" : "ws://") + ws;
    if (!/^\/live\/[^/]+$/.test(u.pathname) || !u.searchParams.get("pageId")) return "";
    u.protocol = u.protocol === "https:" ? "wss:" : "ws:";
    u.pathname += "/ws";
    return u.toString();
  } catch {
    return "";
  }
}
