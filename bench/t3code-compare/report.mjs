// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Aggregates runs: tokens (o200k) of every tool result the model reads, plus tool-list tokens, and median latency.
import { readdirSync, readFileSync } from "node:fs";
import { getEncoding } from "js-tiktoken";

const dir = process.env.OUT || "results";
const enc = getEncoding("o200k_base");
const tok = (s) => enc.encode(s).length;
const med = (a) => {
  const s = [...a].sort((x, y) => x - y);
  return s.length ? s[Math.floor(s.length / 2)] : NaN;
};
const toolsTok = (f) => {
  const j = JSON.parse(readFileSync(dir + "/" + f, "utf8"));
  return { n: j.tools.length, t: tok(JSON.stringify(j.tools)) };
};
const arms = {
  t3: /^t3-run-\d+\.json$/,
  "ob-default": /^ob-run-default-\d+\.json$/,
  "ob-interactive": /^ob-run-interactive-\d+\.json$/,
  "ob-compact": /^ob-run-compact-\d+\.json$/,
};
const files = readdirSync(dir);
const res = {};
for (const [arm, re] of Object.entries(arms)) {
  const runs = files
    .filter((f) => re.test(f))
    .map((f) => JSON.parse(readFileSync(dir + "/" + f, "utf8")));
  if (!runs.length) continue;
  const r0 = runs[0];
  const body = (o) =>
    o.text !== undefined ? o.text : o.result == null ? "" : JSON.stringify(o.result);
  const perStep = r0.out.map((o) => ({ step: o.step, tool: o.tool, tokens: tok(body(o)) }));
  const byKind = (pred) => runs.map((r) => r.out.filter(pred).map((o) => o.ms));
  const acts = runs.flatMap((r) =>
    r.out.filter((o) => /act|click|fill|select_option|type/.test(o.tool)).map((o) => o.ms),
  );
  const snaps = runs.flatMap((r) =>
    r.out.filter((o) => o.tool.includes("snapshot")).map((o) => o.ms),
  );
  const totals = runs.map((r) => r.out.reduce((a, o) => a + o.ms, 0));
  res[arm] = {
    ok: runs.every((r) => r.ok),
    runs: runs.length,
    calls: r0.out.length,
    taskTokens: perStep.reduce((a, s) => a + s.tokens, 0),
    perStep,
    actMedianMs: med(acts),
    snapMedianMs: med(snaps),
    taskWallMedianMs: med(totals),
  };
}
res.toolLists = {
  t3: toolsTok("t3-tools.json"),
  obFull: toolsTok("ob-tools-full.json"),
  obBrowse: toolsTok("ob-tools-browse.json"),
};
console.log(JSON.stringify(res, null, 1));
