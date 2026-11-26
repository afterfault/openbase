// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Summary statistics used by the perf harness, the report and the CI gate.

/** Nearest-rank percentile of an unsorted sample (p in 0..100). */
export function percentile(values: readonly number[], p: number): number {
  if (!values.length) return Number.NaN;
  const sorted = [...values].sort((a, b) => a - b);
  const rank = Math.ceil((p / 100) * sorted.length);
  return sorted[Math.min(sorted.length - 1, Math.max(0, rank - 1))] as number;
}

export type Summary = {
  n: number;
  mean: number;
  p50: number;
  p95: number;
  p99: number;
  min: number;
  max: number;
};
export function summarize(values: readonly number[]): Summary {
  const n = values.length;
  const mean = n ? values.reduce((a, b) => a + b, 0) / n : Number.NaN;
  return {
    n,
    mean,
    p50: percentile(values, 50),
    p95: percentile(values, 95),
    p99: percentile(values, 99),
    min: n ? Math.min(...values) : Number.NaN,
    max: n ? Math.max(...values) : Number.NaN,
  };
}

/** 95% Wilson score interval for k successes out of n. */
export function wilson(k: number, n: number, z = 1.96): [number, number] {
  if (n === 0) return [0, 1];
  const p = k / n;
  const denom = 1 + (z * z) / n;
  const center = (p + (z * z) / (2 * n)) / denom;
  const half = (z * Math.sqrt((p * (1 - p)) / n + (z * z) / (4 * n * n))) / denom;
  return [Math.max(0, center - half), Math.min(1, center + half)];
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

export const round = (v: number, digits = 1) =>
  Number.isFinite(v) ? Number(v.toFixed(digits)) : v;
