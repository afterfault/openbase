// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, test } from "bun:test";
import { connect, SSEParser, type OpenBaseEvent } from "../src/index";
import { frame, Server, until } from "./fakes";

describe("SSEParser", () => {
  test("splits messages across chunks, skips comments, reads retry", () => {
    const got: { id: string; event: string; data: string; retry?: number }[] = [];
    const p = new SSEParser((m) => got.push(m));
    p.push("retry: 2000\n\n: ping\n\nid: 4\nda");
    p.push("ta: {\"a\":1}\r\n\r\nevent: end\ndata: {}\n\n");
    expect(got).toEqual([
      { id: "", event: "", data: "", retry: 2000 },
      { id: "4", event: "", data: '{"a":1}' },
      { id: "4", event: "end", data: "{}" },
    ]);
  });
});

describe("connect", () => {
  test("delivers typed events in order and ends with the session", async () => {
    const s = new Server();
    const c = connect("https://ob.test/v1/x/sessions/S1/events?token=t", undefined, { fetch: s.fetch });
    const got: string[] = [];
    const steps: string[] = [];
    c.on("*", (e: OpenBaseEvent) => got.push(e.seq + ":" + e.type));
    c.on("step.started", (e) => steps.push(e.data.tool));
    const st = await s.stream(1);
    expect(new URL(st.url).searchParams.has("after")).toBe(false);
    st.write(frame(1, "step.started", { stepId: "a", tool: "click", args: {} }));
    st.write(frame(2, "pointer", { tab: "T1", action: "click", x: 1, y: 2 }));
    st.write(frame(2, "pointer", { tab: "T1", action: "click", x: 1, y: 2 }));
    st.write(frame(3, "session.ended", { reason: "completed", status: "COMPLETED" }) + "event: end\ndata: {}\n\n");
    expect(await c.closed).toBe("ended");
    expect(got).toEqual(["1:step.started", "2:pointer", "3:session.ended"]);
    expect(steps).toEqual(["click"]);
    expect(c.state).toBe("ended");
  });

  test("reconnects after a drop and resumes after the last event", async () => {
    const s = new Server();
    const c = connect("https://ob.test/v1/x/sessions/S1/events?token=t&after=0", undefined, { fetch: s.fetch, retryMs: 5 });
    const got: number[] = [];
    const states: string[] = [];
    c.onState((x) => states.push(x));
    c.on("*", (e) => got.push(e.seq));
    const first = await s.stream(1);
    first.write(frame(1, "navigation", { tab: "T1", url: "https://a.test/", title: "A" }) + frame(2, "tab.activated", { tab: "T1", url: "https://a.test/", title: "A" }));
    await until(() => got.length === 2, "two events");
    first.close();
    const second = await s.stream(2);
    expect(new URL(second.url).searchParams.get("after")).toBe("2");
    // A server that resends an event already delivered does not repeat it.
    second.write(frame(2, "tab.activated", { tab: "T1", url: "https://a.test/", title: "A" }) + frame(3, "tab.closed", { tab: "T1" }));
    await until(() => got.length === 3, "the resumed event");
    expect(got).toEqual([1, 2, 3]);
    expect(states).toEqual(["open", "reconnecting", "open"]);
    second.write("event: revoked\ndata: {}\n\n");
    expect(await c.closed).toBe("revoked");
  });

  test("an unauthorized token stops without retrying; the token goes in a header", async () => {
    const s = new Server();
    s.eventsStatus = 401;
    const c = connect("https://ob.test/v1/x/sessions/S1/events", "tok", { fetch: s.fetch, retryMs: 5 });
    expect(await c.closed).toBe("unauthorized");
    expect(s.requests.filter((r) => r.url.includes("/events")).length).toBe(1);
  });

  test("each reconnect sends the latest renewed token, not the one in the URL", async () => {
    const s = new Server();
    let current = "t1";
    const c = connect("https://ob.test/v1/x/sessions/S1/events?token=t1", () => current, { fetch: s.fetch, retryMs: 5 });
    const first = await s.stream(1);
    expect(first.headers["X-OpenBase-Embed-Token"]).toBe("t1");
    first.write(frame(1, "navigation", { tab: "T1", url: "https://a.test/", title: "A" }));
    // The view renews its token (as /pages does), then the stream drops.
    current = "t2";
    first.close();
    const second = await s.stream(2);
    expect(second.headers["X-OpenBase-Embed-Token"]).toBe("t2");
    expect(new URL(second.url).searchParams.has("token")).toBe(false);
    expect(new URL(second.url).searchParams.get("after")).toBe("1");
    c.close();
    expect(await c.closed).toBe("closed");
  });

  test("close stops the stream", async () => {
    const s = new Server();
    const c = connect("https://ob.test/v1/x/sessions/S1/events", "tok", { fetch: s.fetch });
    const st = await s.stream(1);
    expect(st.headers["X-OpenBase-Embed-Token"]).toBe("tok");
    c.close();
    expect(await c.closed).toBe("closed");
  });
});
