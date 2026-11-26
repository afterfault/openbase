// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { percentile, summarize, taskBootstrap, wilson } from "../src/stats.ts";

describe("percentile", () => {
  it("uses nearest rank on unsorted samples", () => {
    const xs = [5, 1, 4, 2, 3, 10, 9, 8, 7, 6];
    expect(percentile(xs, 50)).toBe(5);
    expect(percentile(xs, 95)).toBe(10);
    expect(percentile(xs, 0)).toBe(1);
    expect(percentile([], 50)).toBeNaN();
  });
  it("summarizes", () => {
    const s = summarize([1, 2, 3, 4]);
    expect(s).toMatchObject({ n: 4, mean: 2.5, p50: 2, p99: 4, min: 1, max: 4 });
  });
});

describe("wilson", () => {
  it("matches the textbook interval", () => {
    const [lo, hi] = wilson(8, 10);
    expect(lo).toBeCloseTo(0.49, 2);
    expect(hi).toBeCloseTo(0.943, 2);
  });
  it("stays inside [0, 1] at the edges", () => {
    expect(wilson(0, 5)[0]).toBe(0);
    expect(wilson(5, 5)[1]).toBe(1);
    expect(wilson(0, 0)).toEqual([0, 1]);
  });
});

describe("taskBootstrap", () => {
  it("is reproducible and wider than Wilson when tasks differ", () => {
    const tasks = [
      { pass: 5, runs: 5 },
      { pass: 5, runs: 5 },
      { pass: 0, runs: 5 },
      { pass: 4, runs: 5 },
    ];
    const a = taskBootstrap(tasks);
    expect(taskBootstrap(tasks)).toEqual(a);
    const [wlo, whi] = wilson(14, 20);
    expect(a[0]).toBeLessThan(wlo);
    expect(a[1]).toBeGreaterThanOrEqual(whi - 0.05);
    expect(taskBootstrap([{ pass: 3, runs: 3 }])).toEqual([1, 1]);
  });
});
