// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { readFileSync } from "node:fs";
import { operationEntries, type Spec, sdkOperations } from "./schema";

export function readCoverage(): Map<string, number | null> {
  const markdown = readFileSync(
    new URL("../../spec/COVERAGE.md", import.meta.url),
    "utf8",
  );
  const rules = new Map<string, number | null>();
  for (const line of markdown.split("\n")) {
    const row = /^\| ([^|]+) \| (\d+|-) \|/.exec(line);
    const operation = row?.[1].match(
      /^`([A-Z]+ \/v1\/[^ `]+)`(?: \*SDK\*)?$/,
    )?.[1];
    if (!row || !operation) continue;
    if (rules.has(operation))
      throw new Error(`Duplicate coverage row for ${operation}`);
    rules.set(operation, row[2] === "-" ? null : Number(row[2]));
  }
  return rules;
}

export function coverageGaps(
  spec: Spec,
  matrix: Map<string, number | null>,
  covered: ReadonlySet<string>,
) {
  const operations = [
    ...operationEntries(spec).map(([name]) => name),
    ...Object.keys(sdkOperations),
  ];
  return {
    missing: operations.filter((name) => !matrix.has(name)).sort(),
    untested: operations.filter((name) => !covered.has(name)).sort(),
  };
}

export const cover = <T extends readonly string[]>(...operations: T) =>
  operations;
