import { describe, expect, it } from "vitest";
import { z } from "zod";
import { fixtureEnv, fixtureTasks, parseAnswer } from "../src/fixture-tasks.js";
import { costUsd } from "../src/pricing.js";

const usage = (u: Partial<Parameters<typeof costUsd>[1]>) => ({
  inputTokens: 0,
  cachedInputTokens: 0,
  cacheWriteTokens: 0,
  outputTokens: 0,
  reasoningTokens: 0,
  ...u,
});

describe("claude-haiku-5-5 pricing", () => {
  const m = "anthropic/claude-haiku-5-5" as const;
  it("charges $0.10 in / $0.50 out per Mtok", () => {
    expect(costUsd(m, usage({ inputTokens: 1_000_000, outputTokens: 1_000_000 }))).toBeCloseTo(
      0.6,
      9,
    );
  });
  it("charges 5x for tokens of calls over 100K input", () => {
    const long = usage({
      inputTokens: 1_000_000,
      outputTokens: 1_000_000,
      longContextInputTokens: 1_000_000,
      longContextOutputTokens: 1_000_000,
    });
    expect(costUsd(m, long)).toBeCloseTo(3.0, 9);
  });
});

describe("fixture tasks", () => {
  it("only exist when a fixture URL is set", () => {
    expect(fixtureEnv({})).toBeUndefined();
    expect(fixtureEnv({ TASKS_FIXTURE_URL: "http://fixa.test:18110/" })).toEqual({
      origin: "http://fixa.test:18110",
      api: "http://fixa.test:18110",
    });
    const tasks = fixtureTasks({ origin: "http://a", api: "http://b" });
    expect(tasks.length).toBeGreaterThanOrEqual(5);
    expect(new Set(tasks.map((t) => t.id)).size).toBe(tasks.length);
  });
  it("reads a JSON answer out of prose or a code fence", () => {
    const s = z.object({ rows: z.number() });
    expect(parseAnswer('Done. {"rows": 12}', s)).toEqual({ rows: 12 });
    expect(parseAnswer('\u0060\u0060\u0060json\n{"rows":3}\n\u0060\u0060\u0060', s)).toEqual({
      rows: 3,
    });
    expect(parseAnswer("no json here", s)).toBeUndefined();
    expect(parseAnswer('{"rows":"x"}', s)).toBeUndefined();
  });
});
