// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { escapePath, type Target } from "./schema";

export type Shape = Record<string, string[]>;
export type Exchange = {
  method: string;
  path: string;
  status: number;
  shape: Shape;
  extras?: string[];
};
export type TestReport = {
  name: string;
  phase: number;
  status: "passed" | "failed" | "skipped";
  reason?: string;
  durationMs: number;
  operations: readonly string[];
  exchanges: Exchange[];
  observations?: Record<string, number>;
};
export type Report = {
  version: 1;
  target: Target;
  phase: number;
  timestamp: string;
  browserMinutes: number;
  tests: TestReport[];
};

export function shape(body: unknown, redact = (key: string) => key): Shape {
  const paths = new Map<string, Set<string>>();
  function visit(value: unknown, path: string) {
    const type =
      value === undefined
        ? "empty"
        : value === null
          ? "null"
          : value instanceof Uint8Array
            ? "binary"
            : Array.isArray(value)
              ? "array"
              : typeof value;
    const types = paths.get(path) ?? new Set<string>();
    types.add(type);
    paths.set(path, types);
    if (Array.isArray(value)) {
      for (const item of value) visit(item, `${path}/*`);
    } else if (
      typeof value === "object" &&
      value !== null &&
      !(value instanceof Uint8Array)
    ) {
      for (const [key, child] of Object.entries(value))
        visit(child, `${path}/${escapePath(redact(key))}`);
    }
  }
  visit(body, "$");
  return Object.fromEntries(
    [...paths.keys()]
      .sort()
      .map((path) => [path, [...(paths.get(path) ?? [])].sort()]),
  );
}

export function writeReport(dir: string, report: Report): string {
  mkdirSync(dir, { recursive: true, mode: 0o700 });
  const file = join(
    dir,
    `${report.target}-${report.timestamp.replaceAll(":", "-")}.json`,
  );
  writeFileSync(file, `${JSON.stringify(report, null, 2)}\n`, {
    mode: 0o600,
    flag: "wx",
  });
  return file;
}
