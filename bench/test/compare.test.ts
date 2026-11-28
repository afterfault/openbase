// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { expect, test } from "vitest";
import { renderComparison } from "../src/compare.ts";

const env = (run: string, commit: string) => ({ kind: "env", run, commit });
const perf = (run: string, metric: string, p50: number) => ({
  kind: "perf",
  run,
  metric,
  unit: "ms",
  summary: { p50, p95: p50 * 2, n: 50 },
});

test("lists runs in order with their commits and only shared metrics", () => {
  const md = renderComparison([
    ["main", [env("r1", "aaa"), perf("r1", "create.cold.api", 1100), perf("r1", "only.main", 1)]],
    [
      "branch",
      [
        env("r2", "bbb"),
        perf("r2", "create.cold.api", 1000),
        {
          kind: "perf",
          run: "r2",
          metric: "gateway.evaluate.addedP50",
          unit: "ms",
          value: 0.36,
          params: { addedP95: 1.1 },
        },
      ],
    ],
  ]);
  expect(md).toContain("| 1 | main | aaa | r1 |");
  expect(md).toContain("| 2 | branch | bbb | r2 |");
  expect(md).toContain("| create.cold.api | ms | 1100 / 2200 (n 50) | 1000 / 2000 (n 50) |");
  expect(md).not.toContain("only.main");
  expect(md).not.toContain("addedP50");
});
