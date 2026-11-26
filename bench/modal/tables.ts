// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Prints the Modal tables of docs/benchmarks.md from the committed rows in
// bench/modal/runs, written by cmd/openbase/bench_integration_test.go
// (OPENBASE_BENCH_OUT). Run from the repository root:
//
//   bun bench/modal/tables.ts
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

type Summary = { p50: number; p95: number; p99: number; min: number; max: number };
type Row = {
  kind: "env" | "perf";
  run: string;
  commit: string;
  dirty?: boolean;
  image?: string;
  nameservers?: string[];
  session?: { cpus: number; memoryMiB: number };
  metric?: string;
  summary?: Summary;
  samples?: number[];
  n?: number;
  ok?: number;
  wall?: number;
  error?: string;
};

// Each file holds one run; its name says which.
const runs: Record<string, string> = {
  "modal-direct-dns": "Modal, direct DNS (best case: fast parallel resolver)",
  "modal-host-dns": "Modal, host resolver",
  docker: "Docker, no pool",
  "docker-warm": "Docker, warm pool of 2",
};

const dir = join(import.meta.dirname, "runs");
const loaded = new Map<string, { env: Row; perf: Map<string, Row> }>();
for (const file of readdirSync(dir).filter((f) => f.endsWith(".jsonl"))) {
  const name = file.replace(/\.jsonl$/, "");
  if (!(name in runs)) throw new Error(`${file}: unknown run; add it to runs`);
  const rows = readFileSync(join(dir, file), "utf8")
    .split("\n")
    .filter(Boolean)
    .map((l) => JSON.parse(l) as Row);
  const env = rows.find((r) => r.kind === "env");
  if (!env || rows.some((r) => r.run !== env.run)) throw new Error(`${file}: want one run`);
  if (env.dirty) throw new Error(`${file}: measured from uncommitted code`);
  loaded.set(name, {
    env,
    perf: new Map(rows.filter((r) => r.kind === "perf").map((r) => [r.metric!, r])),
  });
}

const f2 = (x: number | undefined) => (x === undefined ? "" : x.toFixed(2));
const get = (run: string, metric: string) => loaded.get(run)?.perf.get(metric);

console.log("Runs:\n");
for (const [name, { env }] of loaded) {
  console.log(
    `- ${runs[name]}: commit \`${env.commit}\`, run ${env.run}, image \`${env.image}\`, ` +
      `${env.session?.cpus} CPU and ${env.session?.memoryMiB} MiB per session, nameservers ${env.nameservers?.join(", ")}`,
  );
}

console.log("\n### Create and first CDP, sequential (seconds)\n");
console.log("| runtime | samples | create p50 | p95 | p99 | first CDP p50 | p95 | p99 | errors |");
console.log("|---|---|---|---|---|---|---|---|---|");
for (const [name, label] of Object.entries(runs)) {
  const c = get(name, "seq.create");
  const d = get(name, "seq.firstCdp");
  if (!c || !d) continue;
  const s = c.summary!;
  const t = d.summary!;
  console.log(
    `| ${label} | ${c.n} | ${f2(s.p50)} | ${f2(s.p95)} | ${f2(s.p99)} | ${f2(t.p50)} | ${f2(t.p95)} | ${f2(t.p99)} | ${c.n! - c.ok!} |`,
  );
}

console.log("\n### Burst\n");
console.log("| run | ok | create p50 | p95 | first CDP p50 | p95 | p99 | wall |");
console.log("|---|---|---|---|---|---|---|---|");
for (const [name, label] of Object.entries(runs)) {
  const c = get(name, "burst.create");
  const d = get(name, "burst.firstCdp");
  if (!c || !d) continue;
  console.log(
    `| ${label} | ${c.ok}/${c.n} | ${f2(c.summary?.p50)} | ${f2(c.summary?.p95)} | ${f2(d.summary?.p50)} | ${f2(d.summary?.p95)} | ${f2(d.summary?.p99)} | ${c.wall?.toFixed(1)} s |`,
  );
}

console.log("\n### Checkpoint, restore and fork\n");
console.log(
  "| run | checkpoint | restore create p50 / p95 | restore first CDP p50 / p95 | fork | response | all answering CDP | first CDP p50 |",
);
console.log("|---|---|---|---|---|---|---|---|");
for (const [name, label] of Object.entries(runs)) {
  const ck = get(name, "fork.checkpoint");
  const rc = get(name, "restore.create");
  const rd = get(name, "restore.firstCdp");
  const resp = get(name, "fork.response");
  const all = get(name, "fork.allFirstCdp");
  const each = get(name, "fork.firstCdp");
  if (!ck || !rc || !rd || !resp || !all || !each) continue;
  console.log(
    `| ${label} | ${f2(ck.summary?.p50)} s | ${f2(rc.summary?.p50)} / ${f2(rc.summary?.p95)} s (${rc.ok}/${rc.n}) | ` +
      `${f2(rd.summary?.p50)} / ${f2(rd.summary?.p95)} s | ${resp.ok}/${resp.n} | ${f2(resp.summary?.p50)} s | ` +
      `${f2(all.summary?.p50)} s | ${f2(each.summary?.p50)} s |`,
  );
}
