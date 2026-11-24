// CI regression gate. A case fails the gate only if it failed every attempt
// (retries absorb one-off flakes) and is not listed as known-failing; a perf
// metric fails only past an absolute ceiling set well above measured noise.
import { readFileSync } from "node:fs";
import { loadRows } from "./report.ts";

export type Thresholds = {
  provider: string;
  /** Cases that fail today for a known, documented reason. */
  knownFailing: Record<string, string>;
  /** Cases that must have run (guards against silently skipping the suite). */
  required: string[];
  perf: Record<string, { stat: "p50" | "p95" | "p99" | "value"; max: number }>;
};

export function evaluateGate(
  rows: Record<string, unknown>[],
  t: Thresholds,
): { ok: boolean; lines: string[] } {
  const lines: string[] = [];
  let ok = true;
  const cases = rows.filter((r) => r.kind === "case" && r.provider === t.provider);
  const byId = new Map<string, string[]>();
  for (const c of cases)
    byId.set(String(c.id), [...(byId.get(String(c.id)) ?? []), String(c.status)]);
  for (const id of t.required) {
    if (!byId.has(id)) {
      ok = false;
      lines.push("MISSING  " + id + " did not run");
    }
  }
  for (const [id, statuses] of byId) {
    const passed = statuses.includes("pass");
    const skipped = statuses.every((s) => s === "skip");
    const known = t.knownFailing[id];
    if (skipped) continue;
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
  const perf = rows.filter((r) => r.kind === "perf" && r.provider === t.provider);
  for (const [metric, limit] of Object.entries(t.perf)) {
    const r = [...perf].reverse().find((p) => p.metric === metric);
    if (!r) continue;
    const v =
      limit.stat === "value"
        ? Number(r.value)
        : Number((r.summary as Record<string, number> | undefined)?.[limit.stat]);
    if (!Number.isFinite(v)) {
      ok = false;
      lines.push("REGRESS  " + metric + " produced no value");
    } else if (v > limit.max) {
      ok = false;
      lines.push("REGRESS  " + metric + " " + limit.stat + " " + v.toFixed(1) + " > " + limit.max);
    } else
      lines.push("ok       " + metric + " " + limit.stat + " " + v.toFixed(1) + " <= " + limit.max);
  }
  return { ok, lines };
}

export async function gate(resultsDir: string, thresholdsPath: string): Promise<boolean> {
  const t = JSON.parse(readFileSync(thresholdsPath, "utf8")) as Thresholds;
  const { ok, lines } = evaluateGate(loadRows([resultsDir]), t);
  for (const l of lines) console.log(l);
  console.log(ok ? "gate: pass" : "gate: FAIL");
  return ok;
}
