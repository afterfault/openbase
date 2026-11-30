// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { describe, expect, it } from "vitest";
import { Api, retryAfterMs } from "../src/providers.ts";

describe("retryAfterMs", () => {
  it("reads seconds and HTTP dates, with a default and a cap", () => {
    expect(retryAfterMs("2")).toBe(2000);
    expect(retryAfterMs(null)).toBe(5000);
    expect(retryAfterMs("soon")).toBe(5000);
    expect(retryAfterMs("3600")).toBe(30_000);
    const now = Date.parse("2026-11-30T00:00:00Z");
    expect(retryAfterMs("Mon, 30 Nov 2026 00:00:04 GMT", now)).toBe(4000);
    expect(retryAfterMs("Mon, 30 Nov 2026 00:00:00 GMT", now + 9000)).toBe(0);
  });
});

describe("Api.create", () => {
  it("waits out 429s as Retry-After asks, then returns the created body", async () => {
    let calls = 0;
    const server = createServer((_req, res) => {
      calls++;
      if (calls <= 2) {
        res.writeHead(429, { "content-type": "application/json", "retry-after": "0" });
        res.end(JSON.stringify({ message: "capacity: 4 starting, retry in 0 s" }));
        return;
      }
      res.writeHead(201, { "content-type": "application/json" });
      res.end(JSON.stringify({ id: "s1" }));
    });
    await new Promise<void>((ok) => server.listen(0, "127.0.0.1", ok));
    try {
      const { port } = server.address() as AddressInfo;
      const api = new Api("http://127.0.0.1:" + port, "key");
      const r = await api.create<{ id: string }>("/v1/sessions", {});
      expect(r.body.id).toBe("s1");
      expect(r.refused).toBe(2);
      expect(calls).toBe(3);
    } finally {
      server.close();
    }
  });

  it("gives up with the refusal once the budget is spent", async () => {
    const server = createServer((_req, res) => {
      res.writeHead(429, { "retry-after": "1" });
      res.end("{}");
    });
    await new Promise<void>((ok) => server.listen(0, "127.0.0.1", ok));
    try {
      const { port } = server.address() as AddressInfo;
      const api = new Api("http://127.0.0.1:" + port, "key");
      await expect(api.create("/v1/sessions", {}, 500)).rejects.toThrow("returned 429");
    } finally {
      server.close();
    }
  });
});
