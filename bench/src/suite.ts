// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Runs the deterministic suite against one provider and appends one JSON line per case.
import { appendFileSync, mkdirSync } from "node:fs";
import { dirname } from "node:path";
import { type Case, cases } from "./cases.ts";
import { gitCommit, machineSpec } from "./env.ts";
import type { Fixture } from "./fixture.ts";
import { CheckFailed, Ctx, Skip } from "./harness.ts";
import type { Provider } from "./providers.ts";
import { redact } from "./redact.ts";

export type CaseResult = {
  kind: "case";
  run: string;
  provider: string;
  id: string;
  area: string;
  status: "pass" | "fail" | "error" | "skip";
  ms: number;
  error?: string;
  notes?: Record<string, unknown>;
  attempt: number;
  commit: string;
  at: string;
};

export type SuiteOptions = {
  only?: string[];
  skip?: string[];
  light?: boolean;
  repeat?: number;
  /** Re-run a failing case this many times; the gate counts a later pass as a flake. */
  retries?: number;
  out: string;
  runId: string;
};

export function selectCases(opts: Pick<SuiteOptions, "only" | "skip" | "light">): Case[] {
  return cases.filter(
    (c) =>
      (!opts.only?.length || opts.only.some((o) => c.id === o || c.id.startsWith(o + "."))) &&
      !opts.skip?.some((o) => c.id === o || c.id.startsWith(o + ".")) &&
      !(opts.light && c.heavy),
  );
}

async function runOne(
  c: Case,
  provider: Provider,
  fx: Fixture,
): Promise<Pick<CaseResult, "status" | "ms" | "error" | "notes">> {
  const missing = (c.needs ?? []).filter((n) => !provider.caps.has(n));
  if (missing.length)
    return { status: "skip", ms: 0, error: "provider lacks " + missing.join(", ") };
  const ctx = new Ctx(provider, fx);
  const t0 = performance.now();
  const limit = c.timeoutMs ?? 60_000;
  let timer: NodeJS.Timeout | undefined;
  try {
    await Promise.race([
      c.run(ctx),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new CheckFailed("case exceeded " + limit + " ms")), limit);
      }),
    ]);
    return { status: "pass", ms: performance.now() - t0, notes: ctx.notes };
  } catch (error) {
    const ms = performance.now() - t0;
    const message = redact(error instanceof Error ? error.message : String(error));
    if (error instanceof Skip) return { status: "skip", ms, error: message, notes: ctx.notes };
    return {
      status: error instanceof CheckFailed ? "fail" : "error",
      ms,
      error: message.slice(0, 600),
      notes: ctx.notes,
    };
  } finally {
    clearTimeout(timer);
    await ctx.dispose();
  }
}

export async function runSuite(
  provider: Provider,
  fx: Fixture,
  opts: SuiteOptions,
): Promise<CaseResult[]> {
  mkdirSync(dirname(opts.out), { recursive: true });
  const commit = gitCommit();
  const browser = await provider.describe().catch((e) => ({ error: String(e) }));
  appendFileSync(
    opts.out,
    JSON.stringify({
      kind: "env",
      run: opts.runId,
      provider: provider.name,
      commit,
      at: new Date().toISOString(),
      machine: machineSpec(),
      browser,
    }) + "\n",
  );
  const results: CaseResult[] = [];
  const selected = selectCases(opts);
  for (let attempt = 1; attempt <= (opts.repeat ?? 1); attempt++) {
    for (const c of selected) {
      for (let tries = 0; ; tries++) {
        const r = await runOne(c, provider, fx);
        const row: CaseResult = {
          kind: "case",
          run: opts.runId,
          provider: provider.name,
          id: c.id,
          area: c.area,
          attempt: attempt + tries * 100,
          commit,
          at: new Date().toISOString(),
          ...r,
          ms: Math.round(r.ms),
        };
        appendFileSync(opts.out, redact(JSON.stringify(row)) + "\n");
        results.push(row);
        const tag = row.status.toUpperCase().padEnd(5);
        console.log(
          tag +
            " " +
            c.id.padEnd(34) +
            String(row.ms).padStart(7) +
            " ms" +
            (row.error ? "  " + row.error.slice(0, 160) : ""),
        );
        if (row.status === "pass" || row.status === "skip" || tries >= (opts.retries ?? 0)) break;
      }
    }
  }
  return results;
}
