// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { expect, test } from "vitest";
import { cases } from "../live/catalog";
import { coverageGaps, readCoverage } from "../src/coverage-matrix";
import { operationEntries, readSpec, sdkOperations } from "../src/schema";

test("the real coverage matrix lists each spec and SDK operation and reports untested operations", () => {
  const spec = readSpec();
  const matrix = readCoverage();
  const covered = new Set(cases.flatMap((item) => [...item.operations]));
  const { missing, untested } = coverageGaps(spec, matrix, covered);
  if (untested.length)
    console.log(
      `Operations with no conformance test (${untested.length}):\n${untested.join("\n")}`,
    );
  expect(missing).toEqual([]);
  expect(untested.filter((operation) => matrix.get(operation) === 0)).toEqual(
    [],
  );
  const operations = new Set([
    ...operationEntries(spec).map(([operation]) => operation),
    ...Object.keys(sdkOperations),
  ]);
  expect(
    [...matrix.keys()].filter((operation) => !operations.has(operation)),
  ).toEqual([]);
  expect(cases.map(({ name }) => name)).toEqual([
    ...new Set(cases.map(({ name }) => name)),
  ]);
  for (const item of cases) {
    expect(item.operations.length, item.name).toBeGreaterThan(0);
    for (const operation of item.operations) {
      const phase = matrix.get(operation);
      expect(typeof phase, operation).toBe("number");
      expect(item.phase, item.name).toBeGreaterThanOrEqual(phase as number);
    }
  }
});
