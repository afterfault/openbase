// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { readFile } from "node:fs/promises";
import { type Result, resultSchema } from "./result.js";

export function wilson(successes: number, total: number): [number, number] | null {
  if (!total) return null;
  const z = 1.959963984540054;
  const proportion = successes / total;
  const denominator = 1 + z ** 2 / total;
  const center = (proportion + z ** 2 / (2 * total)) / denominator;
  const margin =
    (z * Math.sqrt((proportion * (1 - proportion) + z ** 2 / (4 * total)) / total)) / denominator;
  return [successes === 0 ? 0 : center - margin, successes === total ? 1 : center + margin];
}

/**
 * 95% task-clustered bootstrap interval for a pass rate: resamples whole tasks
 * with replacement (pooled passes over pooled runs), so runs of the same task
 * are not treated as independent. Fixed seed, so reports are reproducible.
 */
export function taskBootstrap(
  byTask: readonly { pass: number; runs: number }[],
  resamples = 10_000,
  seed = 20261125,
): [number, number] {
  if (!byTask.length) return [0, 1];
  let s = seed >>> 0;
  const rand = () => {
    // mulberry32
    s = (s + 0x6d2b79f5) >>> 0;
    let t = s;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const rates = new Float64Array(resamples);
  for (let r = 0; r < resamples; r++) {
    let pass = 0;
    let runs = 0;
    for (let i = 0; i < byTask.length; i++) {
      const c = byTask[Math.floor(rand() * byTask.length)] as { pass: number; runs: number };
      pass += c.pass;
      runs += c.runs;
    }
    rates[r] = runs ? pass / runs : 0;
  }
  rates.sort();
  return [
    rates[Math.floor(0.025 * (resamples - 1))] as number,
    rates[Math.ceil(0.975 * (resamples - 1))] as number,
  ];
}

function percent(value: number): string {
  return `${(value * 100).toFixed(1)}%`;
}

function median(values: number[]): number {
  values.sort((a, b) => a - b);
  const middle = Math.floor(values.length / 2);
  const center = values[middle] ?? 0;
  return values.length % 2 ? center : ((values[middle - 1] ?? center) + center) / 2;
}

export function report(results: readonly Result[]): string {
  const groups = new Map<string, Result[]>();
  for (const row of results) {
    for (const task of [row.taskId, "Overall"]) {
      const group = `${task} | ${row.provider} | ${row.runner}`;
      const rows = groups.get(group) ?? [];
      rows.push(row);
      groups.set(group, rows);
    }
  }

  const lines = [
    "| Task | Provider | Runner | Passed | Success rate | 95% Wilson interval | 95% task bootstrap | Median duration | Failures |",
    "| --- | --- | --- | --- | --- | --- | --- | --- | --- |",
  ];
  for (const [group, rows] of [...groups].sort(([a], [b]) => a.localeCompare(b))) {
    const passed = rows.filter((row) => row.pass).length;
    const interval = wilson(passed, rows.length);
    if (!interval) continue;
    const counts = new Map<string, number>();
    for (const { failureCategory } of rows) {
      if (failureCategory) counts.set(failureCategory, (counts.get(failureCategory) ?? 0) + 1);
    }
    const failures = [...counts]
      .sort()
      .map(([what, times]) => `${what} (${times})`)
      .join(", ");
    const duration = median(rows.map((row) => row.durationMs));
    // Only a group spanning several tasks has clusters to resample.
    const byTask = new Map<string, { pass: number; runs: number }>();
    for (const row of rows) {
      const c = byTask.get(row.taskId) ?? { pass: 0, runs: 0 };
      c.runs++;
      if (row.pass) c.pass++;
      byTask.set(row.taskId, c);
    }
    const boot =
      byTask.size > 1
        ? taskBootstrap([...byTask.values()])
            .map(percent)
            .join("–")
        : "—";
    lines.push(
      `| ${group} | ${passed}/${rows.length} | ${percent(passed / rows.length)} | ${interval.map(percent).join("–")} | ${boot} | ${duration} ms | ${failures || "—"} |`,
    );
  }
  lines.push(
    "",
    "Wilson treats every run as independent. The task bootstrap resamples whole tasks with replacement (10,000 resamples, seed 20261125), so it is wider when the rate depends on which tasks are in the set; use it to compare providers.",
  );
  return lines.join("\n");
}

export async function readResults(paths: string[]): Promise<Result[]> {
  const results: Result[] = [];
  for (const path of paths) {
    const lines = (await readFile(path, "utf8")).split(/\r?\n/);
    for (const [index, line] of lines.entries()) {
      if (!line.trim()) continue;
      try {
        results.push(resultSchema.parse(JSON.parse(line)));
      } catch {
        throw new Error(`Invalid result at ${path}:${index + 1}`);
      }
    }
  }
  return results;
}
