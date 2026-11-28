// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Summarises a diet bench run: bun bench/diet/analyze.ts <rows.jsonl>
// Pairs each URL's direct "off" and "agent" loads, keeps pairs where both
// loaded, and reports per-URL and aggregate wire-byte reduction, DOM checks,
// and how the session count compares with what a customer proxy carried.
import { readFileSync } from "node:fs";

type Row = Record<string, any>;
const rows: Row[] = readFileSync(process.argv[2], "utf8")
  .split("\n")
  .filter(Boolean)
  .map((l) => JSON.parse(l));
const skipped = rows.filter((r) => r.skipped);
const direct = rows.filter((r) => r.via === "direct");
const byUrl = new Map<string, { off?: Row; agent?: Row }>();
for (const r of direct) {
  const e = byUrl.get(r.url) ?? {};
  e[r.mode as "off" | "agent"] = r;
  byUrl.set(r.url, e);
}
const ok = (r?: Row) => r && !r.error && r.egressBytes > 0 && r.status >= 200 && r.status < 400;
const pairs: { url: string; off: Row; agent: Row; cut: number; domOK: boolean }[] = [];
const failed: string[] = [];
for (const [url, { off, agent }] of byUrl) {
  if (!ok(off) || !ok(agent)) {
    failed.push(
      `${url} off=${off?.error ?? off?.status} "${off?.title ?? ""}" agent=${agent?.error ?? agent?.status} "${agent?.title ?? ""}"`,
    );
    continue;
  }
  // Same document: same title or h1, and at least 80% of the text.
  const domOK =
    (off!.title === agent!.title || (off!.h1 && off!.h1 === agent!.h1)) &&
    agent!.textLen >= 0.8 * off!.textLen;
  pairs.push({
    url,
    off: off!,
    agent: agent!,
    cut: 1 - agent!.egressBytes / off!.egressBytes,
    domOK,
  });
}
pairs.sort((a, b) => b.cut - a.cut);
const sum = (xs: number[]) => xs.reduce((a, b) => a + b, 0);
const offB = sum(pairs.map((p) => p.off.egressBytes)),
  agentB = sum(pairs.map((p) => p.agent.egressBytes));
const cuts = pairs.map((p) => p.cut).sort((a, b) => a - b);
const q = (f: number) => cuts[Math.min(cuts.length - 1, Math.floor(f * cuts.length))];
const pct = (x: number) => (100 * x).toFixed(1) + "%";
const mb = (x: number) => (x / 1e6).toFixed(2);
console.log(`pairs ${pairs.length}, failed ${failed.length}, robots-skipped ${skipped.length}`);
console.log(
  `aggregate: off ${mb(offB)} MB, agent ${mb(agentB)} MB, reduction ${pct(1 - agentB / offB)}`,
);
console.log(
  `per-URL reduction: p25 ${pct(q(0.25))}, median ${pct(q(0.5))}, p75 ${pct(q(0.75))}; DOM checks passed ${pairs.filter((p) => p.domOK).length}/${pairs.length}`,
);
const blocked: Record<string, number> = {};
for (const p of pairs)
  for (const [k, v] of Object.entries(p.agent.blocked ?? {}))
    blocked[k] = (blocked[k] ?? 0) + (v as number);
console.log("blocked requests (agent):", JSON.stringify(blocked));
console.log("\n| URL | off MB | agent MB | reduction | DOM |\n| --- | --- | --- | --- | --- |");
for (const p of pairs)
  console.log(
    `| ${p.url} | ${mb(p.off.egressBytes)} | ${mb(p.agent.egressBytes)} | ${pct(p.cut)} | ${p.domOK ? "ok" : "differs"} |`,
  );
if (failed.length) console.log("\nnot paired:\n" + failed.map((f) => "- " + f).join("\n"));
if (skipped.length)
  console.log("\nrobots.txt:\n" + skipped.map((s) => `- ${s.url}: ${s.skipped}`).join("\n"));
const proxied = rows.filter((r) => r.via === "proxy" && !r.error && r.proxyCarried > 0);
if (proxied.length) {
  console.log(
    "\n| via proxy | mode | session egressBytes | session proxyBytes | proxy carried | proxyBytes / carried |\n| --- | --- | --- | --- | --- | --- |",
  );
  for (const r of proxied)
    console.log(
      `| ${r.url} | ${r.mode} | ${r.egressBytes} | ${r.proxyBytes} | ${r.proxyCarried} | ${(r.proxyBytes / r.proxyCarried).toFixed(3)} |`,
    );
}
