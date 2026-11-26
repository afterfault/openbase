// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// CI regression gate. A case fails the gate only if it failed every attempt
// (retries absorb one-off flakes) and is not listed as known-failing; a perf
// metric fails past an absolute ceiling set well above measured noise, and
// also when it is missing, its phase crashed, or it recorded errors.
import { readFileSync } from "node:fs";
import { loadRows } from "./report.ts";

type Stat = "p50" | "p95" | "p99" | "value";
export type Thresholds = {
  provider: string;
  /** Cases that fail today for a known, documented reason. */
  knownFailing: Record<string, string>;
  /** Cases that must have run (guards against silently skipping the suite). */
  required: string[];
  perf: Record<string, { stat: Stat; max: number }>;
};

/**
 * Smallest sample a percentile is gated on. Nearest-rank p95 of fewer than 20
 * samples is the maximum, so one outlier would decide the gate.
 */
export const minSamples: Record<Stat, number> = { value: 1, p50: 1, p95: 20, p99: 100 };

type Verdict = { ok: boolean; lines: string[] };

/** The case half of the gate: per case, a pass on any attempt counts. */
export function evaluateCases(
  rows: Record<string, unknown>[],
  provider: string,
  knownFailing: Record<string, string>,
  required: readonly string[] = [],
): Verdict {
  const lines: string[] = [];
  let ok = true;
  const byId = new Map<string, string[]>();
  for (const c of rows)
    if (c.kind === "case" && c.provider === provider)
      byId.set(String(c.id), [...(byId.get(String(c.id)) ?? []), String(c.status)]);
  for (const id of required) {
    const statuses = byId.get(id);
    if (!statuses) {
      ok = false;
      lines.push("MISSING  " + id + " did not run");
    } else if (statuses.every((s) => s === "skip")) {
      ok = false;
      lines.push("MISSING  " + id + " is required but skipped on every attempt");
    }
  }
  for (const [id, statuses] of byId) {
    const passed = statuses.includes("pass");
    const known = knownFailing[id];
    if (statuses.every((s) => s === "skip")) continue;
    if (!passed && !known) {
      ok = false;
      lines.push("REGRESS  " + id + " failed " + statuses.length + " attempt(s)");
    } else if (passed && statuses[0] !== "pass")
      lines.push("FLAKE    " + id + " passed on retry (" + statuses.join(",") + ")");
    else if (passed && known)
      lines.push(
        "FIXED?   " +
          id +
          " passes but is listed as known-failing (" +
          known +
          "); remove it from thresholds.json",
      );
    else if (!passed && known) lines.push("KNOWN    " + id + ": " + known);
  }
  return { ok, lines };
}

/** The perf half of the gate. */
export function evaluatePerf(rows: Record<string, unknown>[], t: Thresholds): Verdict {
  const lines: string[] = [];
  let ok = true;
  const perf = rows.filter((r) => r.kind === "perf" && r.provider === t.provider);
  if (!Object.keys(t.perf).length) return { ok, lines };
  for (const r of perf)
    if (String(r.metric).endsWith(".failed")) {
      ok = false;
      lines.push("REGRESS  " + String(r.metric) + ": " + String(r.note ?? "phase threw"));
    }
  for (const [metric, limit] of Object.entries(t.perf)) {
    const r = [...perf].reverse().find((p) => p.metric === metric);
    if (!r) {
      ok = false;
      lines.push("MISSING  " + metric + " produced no row");
      continue;
    }
    const summary = r.summary as Record<string, number> | undefined;
    const v = limit.stat === "value" ? Number(r.value) : Number(summary?.[limit.stat]);
    const n = limit.stat === "value" ? 1 : Number(summary?.n ?? 0);
    const errors = Number(r.errors ?? 0);
    if (!Number.isFinite(v)) {
      ok = false;
      lines.push("REGRESS  " + metric + " produced no value");
    } else if (errors > 0) {
      ok = false;
      lines.push("REGRESS  " + metric + " recorded " + errors + " error(s)");
    } else if (n < minSamples[limit.stat]) {
      ok = false;
      lines.push(
        "CONFIG   " +
          metric +
          " gates on " +
          limit.stat +
          " with n=" +
          n +
          "; it needs n >= " +
          minSamples[limit.stat] +
          " (gate on p50 or take more samples)",
      );
    } else if (v > limit.max) {
      ok = false;
      lines.push("REGRESS  " + metric + " " + limit.stat + " " + v.toFixed(1) + " > " + limit.max);
    } else
      lines.push("ok       " + metric + " " + limit.stat + " " + v.toFixed(1) + " <= " + limit.max);
  }
  return { ok, lines };
}

export function evaluateGate(rows: Record<string, unknown>[], t: Thresholds): Verdict {
  const cases = evaluateCases(rows, t.provider, t.knownFailing, t.required);
  const perf = evaluatePerf(rows, t);
  return { ok: cases.ok && perf.ok, lines: [...cases.lines, ...perf.lines] };
}

export function readThresholds(path: string): Thresholds {
  return JSON.parse(readFileSync(path, "utf8")) as Thresholds;
}

export async function gate(resultsDir: string, thresholdsPath: string): Promise<boolean> {
  const { ok, lines } = evaluateGate(loadRows([resultsDir]), readThresholds(thresholdsPath));
  for (const l of lines) console.log(l);
  console.log(ok ? "gate: pass" : "gate: FAIL");
  return ok;
}
