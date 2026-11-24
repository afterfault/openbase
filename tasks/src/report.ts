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
    "| Task | Provider | Runner | Passed | Success rate | 95% Wilson interval | Median duration | Failures |",
    "| --- | --- | --- | --- | --- | --- | --- | --- |",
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
    lines.push(
      `| ${group} | ${passed}/${rows.length} | ${percent(passed / rows.length)} | ${interval.map(percent).join("–")} | ${duration} ms | ${failures || "—"} |`,
    );
  }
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
