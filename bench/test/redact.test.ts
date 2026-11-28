// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { redact } from "../src/redact.ts";

describe("redact", () => {
  it("strips session signing keys and tokens, keeping JSON valid", () => {
    const url = "wss://h/live/s1/ws?pageId=p&signingKey=abc.DEF-123_x&other=1";
    expect(redact(url)).toBe("wss://h/live/s1/ws?pageId=p&signingKey=[redacted]&other=1");
    const row = JSON.stringify({
      error: "connect failed: " + url + " Bearer ob_bench_0123456789abcdef0123",
    });
    const out = redact(row);
    expect(out).not.toMatch(/abc\.DEF|0123456789abcdef/);
    expect(() => JSON.parse(out)).not.toThrow();
  });
});
