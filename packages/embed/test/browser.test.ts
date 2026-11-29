// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { type OpenBaseBrowser, OpenBaseConnect, parseViewerURL } from "../src/index";
import { FakeSocket, frame, Server, tick, until } from "./fakes";

let server: Server;
const VIEWER = "https://ob.test/live/S1?live=tok";

beforeEach(() => {
  server = new Server();
  FakeSocket.all = [];
  Object.assign(globalThis, { fetch: server.fetch, WebSocket: FakeSocket });
  document.body.replaceChildren();
});
afterEach(() => document.body.replaceChildren());

async function mount(attrs: Record<string, string> = {}): Promise<OpenBaseBrowser> {
  const el = document.createElement("openbase-browser");
  for (const [k, v] of Object.entries({ "viewer-url": VIEWER, ...attrs })) el.setAttribute(k, v);
  // The stage is 1000 x 500; the page is 1280 x 800, drawn at 0.625 and
  // centred: 800 x 500 from x = 100.
  el.stage.getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 500, right: 1000, bottom: 500, x: 0, y: 0, toJSON: () => ({}) });
  document.body.append(el);
  await until(() => FakeSocket.all.length === 1 && FakeSocket.all[0]?.readyState === 1, "the screencast socket");
  (FakeSocket.all[0] as FakeSocket).frame(1280, 800);
  return el;
}

describe("<openbase-browser>", () => {
  test("parses viewer links", () => {
    expect(parseViewerURL("https://ob.test/base/live/S1?live=a%2Bb")).toEqual({ base: "https://ob.test/base", sessionId: "S1", token: "a+b" });
    expect(() => parseViewerURL("https://ob.test/live/S1")).toThrow();
  });

  test("starts the screencast of the active tab with a renewed token", async () => {
    const el = await mount();
    const ws = FakeSocket.all[0] as FakeSocket;
    // The token stays out of URLs: a subprotocol for the socket, a header
    // for requests.
    expect(ws.url).toBe("wss://ob.test/live/S1/ws?pageId=T1");
    expect(ws.protocols).toEqual(["openbase.live", "openbase.token.renewed"]);
    const pages = server.requests.filter((r) => r.url.includes("/pages"));
    expect(pages[0]?.token).toBe("tok");
    expect(server.requests.every((r) => !new URL(r.url).searchParams.has("live"))).toBe(true);
    expect(ws.sent[0]?.method).toBe("Page.startScreencast");
    expect(ws.sent.some((m) => m.method === "Page.screencastFrameAck")).toBe(true);
    expect(el.session?.token).toBe("renewed");
    expect(el.shadowRoot?.querySelector(".url")?.textContent).toBe("https://site.test/");
  });

  test("follows tabs by the live view's page id, not the MCP tab id", async () => {
    const el = await mount();
    const st = await server.stream(1);
    st.write(frame(1, "tab.activated", { tab: "t1", pageId: "T1", url: "https://site.test/a", title: "A" }));
    st.write(frame(2, "pointer", { tab: "t1", pageId: "T1", action: "move", x: 640, y: 400 }));
    await until(() => !el.cursor.hidden, "the cursor");
    expect(el.activeTab).toBe("T1");
    expect(FakeSocket.all.length).toBe(1);
    expect([...el.tabs.keys()]).toEqual(["T1"]);
  });

  test("draws the agent cursor where the page was clicked, with a ripple", async () => {
    const el = await mount();
    const st = await server.stream(1);
    st.write(frame(1, "pointer", { tab: "T1", action: "move", x: 640, y: 400 }));
    await until(() => !el.cursor.hidden, "the cursor");
    expect([el.cursor.style.left, el.cursor.style.top]).toEqual(["500px", "250px"]);
    st.write(frame(2, "pointer", { tab: "T1", action: "down", x: 0, y: 800 }));
    await until(() => el.cursor.classList.contains("down"), "the pressed cursor");
    expect([el.cursor.style.left, el.cursor.style.top]).toEqual(["100px", "500px"]);
    st.write(frame(3, "pointer", { tab: "T1", action: "up", x: 0, y: 800 }) + frame(4, "pointer", { tab: "T1", action: "click", x: 0, y: 800 }));
    await until(() => !!el.shadowRoot?.querySelector(".ripple"), "the ripple");
    const r = el.shadowRoot?.querySelector(".ripple") as HTMLElement;
    expect([r.style.left, r.style.top]).toEqual(["100px", "500px"]);
    expect(el.cursor.classList.contains("down")).toBe(false);
    // Pointer events of another tab are not drawn over this one.
    st.write(frame(5, "pointer", { tab: "T2", action: "move", x: 1280, y: 0 }));
    await until(() => el.connection?.lastSeq === 5, "event 5");
    expect(el.cursor.style.left).toBe("100px");
    await tick(700);
    expect(el.shadowRoot?.querySelector(".ripple")).toBeNull();
  });

  test("keeps drawing after the event stream reconnects, from where it stopped", async () => {
    const el = await mount();
    const first = await server.stream(1);
    first.write(frame(1, "pointer", { tab: "T1", action: "move", x: 0, y: 0 }));
    await until(() => el.connection?.lastSeq === 1, "event 1");
    first.close();
    const second = await server.stream(2);
    expect(new URL(second.url).searchParams.get("after")).toBe("1");
    expect(new URL(second.url).searchParams.has("token")).toBe(false);
    expect(second.headers["X-OpenBase-Embed-Token"]).toBe("renewed");
    second.write(frame(2, "pointer", { tab: "T1", action: "move", x: 1280, y: 800 }));
    await until(() => el.cursor.style.left === "900px", "the cursor after the reconnect");
  });

  test("shows banners for held actions, dialogs and the session ending", async () => {
    const el = await mount();
    const st = await server.stream(1);
    st.write(frame(1, "hold.pending", { actionId: "A1", status: "pending", method: "POST", host: "shop.test", summary: "POST shop.test/checkout" }));
    st.write(frame(2, "dialog.opened", { tab: "T1", kind: "confirm", message: "Leave?" }));
    await until(() => el.bannerTexts.length === 2, "two banners");
    expect(el.bannerTexts).toEqual(["Held for approval: POST shop.test/checkout", "The page opened a confirm: Leave?"]);
    st.write(frame(3, "hold.resolved", { actionId: "A1", status: "approved", method: "POST", host: "shop.test", summary: "x" }) + frame(4, "dialog.closed", { tab: "T1", accepted: true }));
    st.write(frame(5, "session.expiring", { expiresInMs: 30000, expiresAt: "2026-01-01T00:00:30Z" }));
    await until(() => el.bannerTexts.length === 1, "one banner");
    expect(el.bannerTexts[0]).toBe("Session ending in 30 s");
    st.write(frame(6, "session.ended", { reason: "completed", status: "COMPLETED" }) + "event: end\ndata: {}\n\n");
    await until(() => el.bannerTexts[0] === "The session has ended", "the end");
    expect(el.cursor.hidden).toBe(true);
  });

  test("take control sends the person's input; give back stops it", async () => {
    const el = await mount({ control: "", person: "Ana" });
    const button = el.shadowRoot?.querySelector("button.act") as HTMLButtonElement;
    expect(button.hidden).toBe(false);
    const ws = FakeSocket.all[0] as FakeSocket;
    const input = () => ws.sent.filter((m) => m.method.startsWith("Input."));
    el.stage.dispatchEvent(new MouseEvent("mousedown", { clientX: 500, clientY: 250, button: 0 }));
    expect(input()).toEqual([]);
    button.click();
    await until(() => el.holder === "human", "control");
    expect(server.requests.find((r) => r.method === "POST")?.body).toBe('{"holder":"human","by":"Ana"}');
    expect(button.textContent).toBe("Give back");
    el.stage.dispatchEvent(new MouseEvent("mousedown", { clientX: 500, clientY: 250, button: 0 }));
    el.stage.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
    expect(input()).toEqual([
      { method: "Input.dispatchMouseEvent", params: { type: "mousePressed", x: 640, y: 400, modifiers: 0, button: "left", clickCount: 1 } },
      { method: "Input.dispatchKeyEvent", params: { type: "keyDown", text: "a", modifiers: 0, key: "a", code: "", windowsVirtualKeyCode: 0, nativeVirtualKeyCode: 0 } },
    ]);
    // Someone else gives control back (control.changed): input stops.
    const st = await server.stream(1);
    st.write(frame(1, "control.changed", { holder: "agent", previous: "human", by: "api" }));
    await until(() => el.holder === "agent", "give back");
    el.stage.dispatchEvent(new MouseEvent("mousedown", { clientX: 500, clientY: 250, button: 0 }));
    expect(input().length).toBe(2);
  });

  test("a view token shows no control button", async () => {
    const el = await mount();
    expect(el.shadowRoot?.querySelector<HTMLButtonElement>("button.act")?.hidden).toBe(true);
    expect(await el.setControl("human")).toBe(false);
  });
});

describe("<openbase-connect>", () => {
  test("takes control, presses Done and reports the connected account", async () => {
    const el = document.createElement("openbase-connect");
    expect(el).toBeInstanceOf(OpenBaseConnect);
    el.setAttribute("viewer-url", VIEWER);
    el.setAttribute("events-url", "https://ob.test/v1/x/sessions/S1/events?token=tok");
    el.setAttribute("done-url", "https://ob.test/v1/x/accounts/connect/C1/done?token=tok");
    el.setAttribute("site", "site.test");
    const got: unknown[] = [];
    el.addEventListener("openbase-connected", (e) => got.push((e as CustomEvent).detail));
    document.body.append(el);
    await until(() => server.control.holder === "human", "the person taking control");
    expect(el.shadowRoot?.querySelector("strong")?.textContent).toBe("Sign in to site.test");
    await el.step("done");
    expect(server.requests.some((r) => r.method === "POST" && r.url === "https://ob.test/v1/x/accounts/connect/C1/done?token=tok")).toBe(true);
    expect(el.status).toBe("saving");
    const st = await server.stream(1);
    st.write(frame(1, "account.connected", { connectId: "C1", contextId: "X1", domains: ["site.test"] }));
    await until(() => got.length === 1, "connected");
    expect(got[0]).toEqual({ connectId: "C1", contextId: "X1", domains: ["site.test"] });
    expect(el.status).toBe("connected");
  });

  test("cancel posts to the cancel link", async () => {
    const el = document.createElement("openbase-connect");
    el.setAttribute("viewer-url", VIEWER);
    el.setAttribute("events-url", "https://ob.test/v1/x/sessions/S1/events?token=tok");
    el.setAttribute("done-url", "https://ob.test/v1/x/accounts/connect/C1/done?token=tok");
    document.body.append(el);
    await el.step("cancel");
    expect(server.requests.some((r) => r.url === "https://ob.test/v1/x/accounts/connect/C1/cancel?token=tok")).toBe(true);
    expect(el.status).toBe("cancelled");
  });
});
