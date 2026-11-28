// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { cases, liveWsUrl } from "../src/cases.ts";
import { selectCases } from "../src/suite.ts";

describe("cases", () => {
  it("has 25+ unique cases", () => {
    const ids = cases.map((c) => c.id);
    expect(ids.length).toBeGreaterThanOrEqual(25);
    expect(new Set(ids).size).toBe(ids.length);
  });
  it("selects by prefix, skips and drops heavy cases in light mode", () => {
    expect(selectCases({ only: ["files"] }).every((c) => c.id.startsWith("files."))).toBe(true);
    expect(selectCases({ skip: ["files"] }).some((c) => c.id.startsWith("files."))).toBe(false);
    expect(selectCases({ light: true }).some((c) => c.heavy)).toBe(false);
  });
});

describe("liveWsUrl", () => {
  it("maps an OpenBase viewer to its socket", () => {
    expect(liveWsUrl("/live/s1?pageId=P&signingKey=k", "http://127.0.0.1:18101")).toBe(
      "ws://127.0.0.1:18101/live/s1/ws?pageId=P&signingKey=k",
    );
  });
  it("reads a Browserbase wss parameter", () => {
    expect(
      liveWsUrl(
        "https://www.browserbase.com/devtools/inspector.html?wss=connect.x/debug/p",
        "https://api.x",
      ),
    ).toBe("wss://connect.x/debug/p");
  });
  it("rejects anything else", () => {
    expect(liveWsUrl("/somewhere?pageId=P", "http://h")).toBe("");
    expect(liveWsUrl("::bad", "nope")).toBe("");
  });
});
