// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// openbase-bench: deterministic suite, performance runs, report and CI gate.
//   tsx src/cli.ts suite --provider openbase [--only frames,net.sse] [--light] [--repeat 3]
//   tsx src/cli.ts perf  --provider openbase [--quick] [--only create,cdp-rtt]
//   tsx src/cli.ts report [--results .results] [--out RESULTS.md]
//   tsx src/cli.ts gate  --results <dir> [--thresholds thresholds.json]
//   tsx src/cli.ts compare --arms main=<dir>,branch=<dir> --out COMPARISON.md
import { existsSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { fixtureFromEnv } from "./fixture.ts";
import { evaluateCases, readThresholds } from "./gate.ts";
import { provider as makeProvider } from "./providers.ts";
import { runSuite } from "./suite.ts";

const list = (v: unknown) =>
  typeof v === "string" && v
    ? v
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean)
    : undefined;
const today = () => new Date().toISOString().slice(0, 10);
const runId = () => new Date().toISOString().replace(/[:.]/g, "-");

async function main() {
  const [command, ...rest] = process.argv.slice(2);
  const { values } = parseArgs({
    args: rest,
    options: {
      provider: { type: "string", default: "openbase" },
      only: { type: "string" },
      skip: { type: "string" },
      light: { type: "boolean", default: false },
      quick: { type: "boolean", default: false },
      repeat: { type: "string", default: "1" },
      retries: { type: "string", default: "0" },
      results: { type: "string", default: ".results" },
      out: { type: "string" },
      thresholds: { type: "string", default: "thresholds.json" },
      arms: { type: "string" },
    },
  });
  const results = String(values.results);
  if (command === "suite") {
    const fx = fixtureFromEnv();
    const p = makeProvider(String(values.provider), fx);
    const out = values.out ?? join(results, today(), "suite-" + p.name + ".jsonl");
    try {
      const rows = await runSuite(p, fx, {
        only: list(values.only),
        skip: list(values.skip),
        light: values.light,
        repeat: Number(values.repeat),
        retries: Number(values.retries),
        out,
        runId: runId(),
      });
      const count = (s: string) => rows.filter((r) => r.status === s).length;
      console.log(
        "suite " +
          p.name +
          ": " +
          count("pass") +
          " pass, " +
          count("fail") +
          " fail, " +
          count("error") +
          " error, " +
          count("skip") +
          " skip -> " +
          out,
      );
      // Exit with the gate's case verdict: a case fails only if no attempt
      // passed and thresholds.json does not list it as known-failing.
      const known = existsSync(String(values.thresholds))
        ? readThresholds(String(values.thresholds))
        : undefined;
      const verdict = evaluateCases(
        rows,
        p.name,
        known?.provider === p.name ? known.knownFailing : {},
      );
      for (const l of verdict.lines) console.log(l);
      process.exitCode = verdict.ok ? 0 : 1;
    } finally {
      await p.close();
    }
    return;
  }
  if (command === "perf") {
    const { runPerf } = await import("./perf.ts");
    const fx = fixtureFromEnv();
    const p = makeProvider(String(values.provider), fx);
    const out = values.out ?? join(results, today(), "perf-" + p.name + ".jsonl");
    try {
      await runPerf(p, fx, { out, quick: values.quick, only: list(values.only), runId: runId() });
    } finally {
      await p.close();
    }
    return;
  }
  if (command === "report") {
    const { writeReport } = await import("./report.ts");
    await writeReport(results, values.out ?? "RESULTS.md");
    return;
  }
  if (command === "gate") {
    const { gate } = await import("./gate.ts");
    process.exitCode = (await gate(results, String(values.thresholds))) ? 0 : 1;
    return;
  }
  if (command === "compare") {
    const { writeComparison } = await import("./compare.ts");
    writeComparison(String(values.arms ?? ""), values.out ?? "COMPARISON.md");
    return;
  }
  console.error("usage: cli.ts suite|perf|report|gate|compare [options]");
  process.exitCode = 2;
}

main().catch((error) => {
  console.error(error instanceof Error ? (error.stack ?? error.message) : String(error));
  process.exitCode = 1;
});
