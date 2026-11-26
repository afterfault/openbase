// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, test } from "vitest";
import { diffReports } from "../src/diff";
import { type Report, shape, writeReport } from "../src/report";

const a: Report = {
  version: 1,
  target: "browserbase",
  phase: 0,
  timestamp: "2026-11-20T00:00:00.000Z",
  browserMinutes: 0.1,
  tests: [
    {
      name: "Retrieve session",
      phase: 0,
      status: "passed",
      durationMs: 98,
      operations: ["GET /v1/sessions/{id}"],
      exchanges: [
        {
          method: "GET",
          path: "/v1/sessions/{id}",
          status: 200,
          shape: { $: ["object"], "$/id": ["string"] },
        },
      ],
    },
  ],
};
const b: Report = {
  ...a,
  target: "openbase",
  browserMinutes: 0.2,
  tests: [
    {
      ...a.tests[0],
      status: "failed",
      durationMs: 101,
      exchanges: [
        {
          method: "GET",
          path: "/v1/sessions/{id}",
          status: 404,
          shape: { $: ["object"], "$/message": ["string"] },
        },
      ],
    },
  ],
};

test("records stable JSON paths and unique types without values or array counts", () => {
  expect(shape([{ id: "secret" }, { id: 2, "a/b": null }, { id: 4 }])).toEqual({
    $: ["array"],
    "$/*": ["object"],
    "$/*/a~1b": ["null"],
    "$/*/id": ["number", "string"],
  });
});

test("writes parseable target/timestamp reports and diffs meaningful changes", () => {
  const dir = mkdtempSync(join(tmpdir(), "openbase-report-"));
  try {
    const first = writeReport(dir, a);
    const second = writeReport(dir, b);
    expect(first).toMatch(/browserbase-2026-11-20T00-00-00.000Z\.json$/);
    expect(JSON.parse(readFileSync(first, "utf8"))).toEqual(a);
    expect(
      diffReports(a, {
        ...a,
        target: "openbase",
        tests: [{ ...a.tests[0], durationMs: 2 }],
      }),
    ).toEqual([]);
    expect(diffReports(a, b).join("\n")).toMatch(
      /outcome.*\n.*status.*\n.*shape/s,
    );
    expect(
      execFileSync("bun", ["run", "diff", first, first], { encoding: "utf8" }),
    ).toContain("No differences");
    const result = spawnSync("bun", ["run", "diff", first, second], {
      encoding: "utf8",
    });
    expect(result.status).toBe(1);
    expect(result.stdout).toContain("200 → 404");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("captures reordered status transitions while ignoring identical repeated polls", () => {
  const ok = a.tests[0].exchanges[0];
  const missing = b.tests[0].exchanges[0];
  const report = (...exchanges: (typeof a.tests)[0]["exchanges"]): Report => ({
    ...a,
    tests: [{ ...a.tests[0], exchanges }],
  });
  expect(
    diffReports(report(ok, ok, missing), report(ok, missing, missing)),
  ).toEqual([]);
  expect(diffReports(report(ok, missing), report(missing, ok))[0]).toContain(
    "200, 404 → 404, 200",
  );
});
