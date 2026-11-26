// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from "vitest";
import { classify, RunError } from "../src/failure.js";
import { report, wilson } from "../src/report.js";
import { resultSchema, zeroUsage } from "../src/result.js";
import { missingRequirements, runTask, schedule } from "../src/run.js";
import type { Task } from "../src/task.js";

const row = {
  taskId: "nested-frames",
  provider: "local",
  runner: "oracle",
  model: null,
  pass: true,
  detail: "Four frame texts match",
  failureCategory: null,
  durationMs: 123,
  sessionId: "session-1",
  tokenUsage: zeroUsage,
  costUsd: 0,
} as const;

describe("results", () => {
  it("handles Wilson endpoints and the empty sample", () => {
    expect(wilson(0, 0)).toBeNull();
    expect(wilson(0, 3)?.[0]).toBe(0);
    expect(wilson(3, 3)?.[1]).toBe(1);
    expect(wilson(3, 3)?.[0]).toBeCloseTo(0.4385);
    expect(wilson(5, 10)?.[0]).toBeCloseTo(0.2366);
  });

  it("renders per-task and overall results for each provider and runner", () => {
    const table = report([
      row,
      { ...row, pass: false, failureCategory: "site_changed", durationMs: 323 },
      { ...row, provider: "browserbase", runner: "stagehand", model: "openai/gpt-5.4-mini" },
    ]);
    expect(table).toContain(
      "| nested-frames | local | oracle | 1/2 | 50.0% | 9.5%–90.5% | — | 223 ms | site_changed (1) |",
    );
    expect(table).toContain("| Overall | browserbase | stagehand | 1/1 | 100.0%");
    expect(table).toContain("| Overall | local | oracle | 1/2");
    // Two tasks give the overall row clusters to resample.
    const two = report([
      row,
      { ...row, taskId: "shadow-dom", pass: false, failureCategory: "site_changed" },
    ]);
    expect(two).toMatch(
      /\| Overall \| local \| oracle \| 1\/2 \| 50\.0% \| 9\.5%–90\.5% \| 0\.0%–100\.0% \|/,
    );
  });

  it("validates JSONL and rejects inconsistent or invalid rows", () => {
    expect(resultSchema.parse(JSON.parse(JSON.stringify(row)))).toEqual(row);
    expect(resultSchema.safeParse({ ...row, pass: false }).success).toBe(false);
    expect(resultSchema.safeParse({ ...row, durationMs: -1 }).success).toBe(false);
    expect(
      resultSchema.safeParse({ ...row, tokenUsage: { ...zeroUsage, inputTokens: 1.5 } }).success,
    ).toBe(false);
  });
});

describe("run controls", () => {
  it("stops scheduling at the cap while finishing runs already in flight", async () => {
    let finish!: (cost: number) => void;
    const inFlight = new Promise<number>((resolve) => {
      finish = resolve;
    });
    const execute = vi.fn((job: number) => (job === 1 ? inFlight : Promise.resolve(0.25)));
    const running = schedule([0, 1, 2, 3], 2, 0.25, execute);
    await vi.waitFor(() => expect(execute).toHaveBeenCalledTimes(2));
    finish(0.2);
    expect(await running).toBe(2);
    expect(execute).toHaveBeenCalledTimes(2);
  });

  it("skips unsupported requirements only", () => {
    expect(missingRequirements(["contexts", "keepAlive"], new Set(["keepAlive"]))).toEqual([
      "contexts",
    ]);
    expect(missingRequirements([], new Set())).toEqual([]);
  });

  it("distinguishes provider, task, agent and oracle failures", () => {
    expect(classify(new Error("ECONNRESET"), "stagehand", "infra")).toBe("infra_error");
    expect(classify(new Error("browser has disconnected"), "oracle", "execute")).toBe(
      "infra_error",
    );
    expect(classify(new Error("Timeout 10000ms exceeded"), "oracle", "execute")).toBe(
      "site_changed",
    );
    expect(classify(new Error("Timeout 10000ms exceeded"), "stagehand", "execute")).toBe("timeout");
    expect(classify(new RunError("captcha", "Site challenge"), "browser-use", "execute")).toBe(
      "captcha",
    );
    expect(classify(new RunError("blocked", "Access denied"), "stagehand", "execute")).toBe(
      "blocked",
    );
    expect(classify(new Error("wrong answer"), "oracle", "grade")).toBe("site_changed");
    expect(classify(new Error("wrong answer"), "stagehand", "grade")).toBe("grader_mismatch");
    expect(classify(new Error("agent failed"), "stagehand", "execute")).toBe("agent_error");
  });
});

it("records provider start failures and tears down an allocated attempt", async () => {
  const task: Task = {
    id: "example",
    phase: 0,
    requires: [],
    stages: [{ goal: "Read the headline", oracle: vi.fn() }],
    grade: vi.fn(),
  };
  const close = vi.fn();
  const result = await runTask(task, {
    runner: "oracle",
    model: null,
    providerName: "openbase",
    provider: {
      requirements: new Set(),
      attempt: async () => ({
        open: async () => {
          throw new Error("503 browser_start_failed");
        },
        close,
      }),
    },
  });
  expect(result.failureCategory).toBe("infra_error");
  expect(result.sessionId).toBeNull();
  expect(close).toHaveBeenCalledOnce();
  expect(task.grade).not.toHaveBeenCalled();
});

it.each(["browser_start_failed", "browser_crashed", "out_of_memory", "session_lost"])(
  "treats session lifecycle failure %s as provider infrastructure",
  (reason) => {
    expect(classify(new Error(reason), "stagehand", "infra")).toBe("infra_error");
  },
);

it("halts scheduling when a model run cannot account for its usage", async () => {
  const execute = vi.fn(async () => null);
  expect(await schedule([0, 1, 2], 1, 5, execute)).toBe(1);
  expect(execute).toHaveBeenCalledOnce();
});
