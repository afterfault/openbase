// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import type { Exchange, Report } from "./report";

type Signature = { status: number; shape: string };

function exchangeGroups(exchanges: Exchange[]) {
  const groups = new Map<string, Signature[]>();
  for (const exchange of exchanges) {
    const key = `${exchange.method} ${exchange.path}`;
    const group = groups.get(key) ?? [];
    const shape = JSON.stringify(
      Object.fromEntries(
        Object.entries(exchange.shape)
          .sort(([a], [b]) => a.localeCompare(b))
          .map(([path, types]) => [path, [...types].sort()]),
      ),
    );
    const previous = group.at(-1);
    if (previous?.status !== exchange.status || previous.shape !== shape) {
      group.push({ status: exchange.status, shape });
    }
    groups.set(key, group);
  }
  return groups;
}

function unique<T>(a: Iterable<T>, b: Iterable<T>) {
  return new Set([...a, ...b]);
}

export function diffReports(a: Report, b: Report): string[] {
  const before = new Map(a.tests.map((test) => [test.name, test]));
  const after = new Map(b.tests.map((test) => [test.name, test]));
  const changes: string[] = [];
  for (const name of [...unique(before.keys(), after.keys())].sort()) {
    const old = before.get(name);
    const next = after.get(name);
    const outcome = (test: typeof old) =>
      test
        ? test.reason
          ? `${test.status} (${test.reason})`
          : test.status
        : "absent";
    if (outcome(old) !== outcome(next))
      changes.push(`${name}: outcome ${outcome(old)} → ${outcome(next)}`);
    const oldGroups = exchangeGroups(old?.exchanges ?? []);
    const nextGroups = exchangeGroups(next?.exchanges ?? []);
    for (const route of [
      ...unique(oldGroups.keys(), nextGroups.keys()),
    ].sort()) {
      const from = oldGroups.get(route) ?? [];
      const to = nextGroups.get(route) ?? [];
      const statuses = (group: Signature[]) =>
        group
          .filter((entry, index) => entry.status !== group[index - 1]?.status)
          .map((entry) => entry.status)
          .join(", ") || "absent";
      if (statuses(from) !== statuses(to)) {
        changes.push(
          `${name}: ${route} status ${statuses(from)} → ${statuses(to)}`,
        );
      }
      for (let index = 0; index < Math.max(from.length, to.length); index++) {
        const before = from[index]?.shape ?? "absent";
        const after = to[index]?.shape ?? "absent";
        if (before !== after) {
          changes.push(
            `${name}: ${route} shape #${index + 1} ${before} → ${after}`,
          );
        }
      }
    }
  }
  return changes;
}

if (
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  try {
    const args = process.argv.slice(2);
    if (args.length !== 2)
      throw new Error("Usage: bun run diff <a.json> <b.json>");
    const reports = args.map(
      (path) => JSON.parse(readFileSync(path, "utf8")) as Report,
    );
    if (
      reports.some(
        (report) => report.version !== 1 || !Array.isArray(report.tests),
      )
    ) {
      throw new Error("Expected two version 1 conformance reports");
    }
    const changes = diffReports(reports[0], reports[1]);
    console.log(changes.length ? changes.join("\n") : "No differences");
    process.exitCode = changes.length ? 1 : 0;
  } catch (error) {
    console.error(
      error instanceof Error ? error.message : "Unable to diff reports",
    );
    process.exitCode = 2;
  }
}
