// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Builds bench/RESULTS.md from suite, perf and agent-eval JSONL, and writes
// every row it used to one combined raw JSONL next to it.
import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { round, taskBootstrap, wilson } from "./stats.ts";

type Row = Record<string, unknown> & { kind?: string; provider?: string };

function jsonlFiles(dir: string): string[] {
  const out: string[] = [];
  const walk = (d: string) => {
    for (const name of readdirSync(d)) {
      const p = join(d, name);
      if (statSync(p).isDirectory()) walk(p);
      else if (name.endsWith(".jsonl")) out.push(p);
    }
  };
  try {
    walk(dir);
  } catch {
    // missing directory: nothing to report
  }
  return out.sort();
}

export function loadRows(dirs: string[]): Row[] {
  const rows: Row[] = [];
  for (const dir of dirs) {
    for (const f of jsonlFiles(dir)) {
      for (const line of readFileSync(f, "utf8").split("\n")) {
        if (!line.trim()) continue;
        try {
          const r = JSON.parse(line) as Row;
          if (!r.kind && typeof r.taskId === "string") r.kind = "agent";
          rows.push(r);
        } catch {
          // a torn last line from an interrupted run
        }
      }
    }
  }
  return rows;
}

const PROVIDERS = ["local", "openbase", "browserbase"];
const fmt = (v: unknown, d = 1) =>
  typeof v === "number" && Number.isFinite(v) ? String(round(v, d)) : "–";
const pct = (v: number) => Math.round(v * 100) + "%";

function cv(samples: unknown): string {
  if (!Array.isArray(samples) || samples.length < 3) return "–";
  const xs = samples as number[];
  const mean = xs.reduce((a, b) => a + b, 0) / xs.length;
  const sd = Math.sqrt(xs.reduce((a, b) => a + (b - mean) ** 2, 0) / (xs.length - 1));
  return mean ? pct(sd / mean) : "–";
}

export function renderReport(rows: Row[], meta: { generatedAt: string }): string {
  const envs = rows.filter((r) => r.kind === "env");
  const cases = rows.filter((r) => r.kind === "case");
  const perf = rows.filter((r) => r.kind === "perf");
  const agent = rows.filter((r) => r.kind === "agent");
  const present = PROVIDERS.filter((p) => rows.some((r) => r.provider === p));
  const L: string[] = [];
  L.push("# OpenBase benchmark results", "");
  L.push(
    "Generated " +
      meta.generatedAt +
      " by bench/src/report.ts from the raw rows in results-raw.jsonl. Method and how to reproduce: docs/benchmarks.md.",
    "",
  );

  L.push("## Setup", "");
  const commits = [...new Set(envs.map((e) => String(e.commit)))];
  L.push("- Commit(s): " + (commits.join(", ") || "unknown"));
  const machine = envs.at(-1)?.machine as Record<string, unknown> | undefined;
  if (machine)
    L.push(
      "- Machine: " +
        Object.entries(machine)
          .filter(([k]) => k !== "host")
          .map(([k, v]) => k + " " + v)
          .join(", "),
    );
  for (const p of present) {
    const e = [...envs].reverse().find((x) => x.provider === p);
    const b = e?.browser as Record<string, string> | undefined;
    if (b)
      L.push(
        "- " +
          p +
          ": " +
          (b.browser ?? b.error ?? "unknown") +
          (b.userAgent ? " (" + b.userAgent + ")" : ""),
      );
  }
  const dates = rows
    .map((r) => String(r.at ?? ""))
    .filter(Boolean)
    .sort();
  if (dates.length) L.push("- Runs between " + dates[0] + " and " + dates.at(-1));
  L.push("");

  if (cases.length) {
    L.push("## Deterministic suite", "");
    const ids = [...new Set(cases.map((c) => String(c.id)))];
    const totals = present.map((p) => {
      const mine = cases.filter((c) => c.provider === p);
      const by = (s: string) => new Set(mine.filter((c) => c.status === s).map((c) => c.id)).size;
      const passIds = new Set(mine.filter((c) => c.status === "pass").map((c) => c.id));
      const ran = new Set(mine.filter((c) => c.status !== "skip").map((c) => c.id));
      return (
        p +
        ": " +
        passIds.size +
        "/" +
        ran.size +
        " cases passed" +
        (by("skip") ? ", " + by("skip") + " skipped (capability not offered)" : "")
      );
    });
    L.push(totals.join("; ") + ".", "");
    L.push(
      "| Case | Area | " + present.join(" | ") + " |",
      "|---|---|" + present.map(() => "---|").join(""),
    );
    const failures: string[] = [];
    for (const id of ids) {
      const area = String(cases.find((c) => c.id === id)?.area ?? "");
      const cells = present.map((p) => {
        const mine = cases.filter((c) => c.id === id && c.provider === p);
        if (!mine.length) return "–";
        const ran = mine.filter((c) => c.status !== "skip");
        if (!ran.length) return "skip";
        const pass = ran.filter((c) => c.status === "pass");
        const ms = pass.length
          ? pass.reduce((a, c) => a + Number(c.ms), 0) / pass.length
          : undefined;
        const last = ran.at(-1) as Row;
        if (pass.length < ran.length)
          failures.push(
            "- **" +
              id +
              "** on " +
              p +
              " (" +
              (ran.length - pass.length) +
              " of " +
              ran.length +
              "): " +
              String(
                last.status === "pass"
                  ? (ran.find((c) => c.status !== "pass")?.error ?? "")
                  : (last.error ?? ""),
              )
                .replace(/\|/g, "/")
                .slice(0, 300),
          );
        const label =
          pass.length === ran.length
            ? "pass"
            : pass.length
              ? "flaky " + pass.length + "/" + ran.length
              : String(last.status);
        return label + (ms ? " (" + (ms / 1000).toFixed(1) + " s)" : "");
      });
      L.push("| " + id + " | " + area + " | " + cells.join(" | ") + " |");
    }
    L.push("");
    if (failures.length) L.push("Failures and errors:", "", ...failures, "");
    const notes = cases.filter(
      (c) => c.notes && Object.keys(c.notes as object).length && c.status !== "skip",
    );
    const interesting = [
      "popupWithoutGesture",
      "unmutedAutoplayBlocked",
      "webglRenderer",
      "sessionCookiePersisted",
      "endAfterDisconnectMs",
      "endedAfterMs",
      "releaseMs",
      "contextReuseWaitMs",
      "iframeTargets",
      "softwareRenderer",
      "stageMs",
      "browserToServerMs",
      "replayReadyMs",
      "allLoadedMs",
    ];
    const noteLines: string[] = [];
    for (const key of interesting) {
      const vals = present
        .map((p) => {
          const hit = [...notes]
            .reverse()
            .find(
              (c) => c.provider === p && (c.notes as Record<string, unknown>)[key] !== undefined,
            );
          return hit
            ? p + " " + JSON.stringify((hit.notes as Record<string, unknown>)[key])
            : undefined;
        })
        .filter(Boolean);
      if (vals.length) noteLines.push("- " + key + ": " + vals.join("; "));
    }
    if (noteLines.length)
      L.push("Observations recorded by the cases (not pass/fail):", "", ...noteLines, "");
  }

  if (perf.length) {
    L.push("## Performance", "");
    L.push(
      "p50 / p95 / p99 in the unit shown; n is the sample count; CV is the coefficient of variation of the samples (a rough noise measure). Percentiles are nearest-rank, so p95 is shown only at n >= 20 and p99 only at n >= 100 (below that they are just the maximum); a dash marks a percentile the sample is too small for.",
      "",
    );
    // Per-session resources appear per step in the concurrency table below.
    const metrics = [
      ...new Set(
        perf
          .filter((r) => r.summary && !String(r.metric).startsWith("resources.perSession."))
          .map((r) => String(r.metric)),
      ),
    ];
    L.push(
      "| Metric | Unit | " + present.map((p) => p + " p50 / p95 / p99 (n, CV)").join(" | ") + " |",
      "|---|---|" + present.map(() => "---|").join(""),
    );
    for (const m of metrics) {
      const unit = String(perf.find((r) => r.metric === m)?.unit ?? "");
      const cells = present.map((p) => {
        const r = [...perf].reverse().find((x) => x.metric === m && x.provider === p);
        const s = r?.summary as Record<string, number> | undefined;
        if (!s?.n) return "–";
        return (
          fmt(s.p50) +
          " / " +
          (s.n >= 20 ? fmt(s.p95) : "–") +
          " / " +
          (s.n >= 100 ? fmt(s.p99) : "–") +
          " (" +
          s.n +
          ", " +
          cv(r?.samples) +
          ")" +
          (r?.errors ? ", " + r.errors + " err" : "")
        );
      });
      L.push("| " + m + " | " + unit + " | " + cells.join(" | ") + " |");
    }
    L.push("");
    const scalars = [
      ...new Set(
        perf.filter((r) => !r.summary || r.value !== undefined).map((r) => String(r.metric)),
      ),
    ].filter((m) => m !== "concurrency.step");
    if (scalars.length) {
      L.push(
        "| Single-value metric | " + present.join(" | ") + " |",
        "|---|" + present.map(() => "---|").join(""),
      );
      for (const m of scalars) {
        const cells = present.map((p) => {
          const r = [...perf].reverse().find((x) => x.metric === m && x.provider === p);
          if (!r) return "–";
          return (
            String(r.value ?? "–") +
            " " +
            String(r.unit ?? "") +
            (r.errors ? " (" + r.errors + " err)" : "") +
            (r.params && m !== "throughput.sessionsPerMinute"
              ? " " + JSON.stringify(r.params).slice(0, 160)
              : "")
          );
        });
        L.push("| " + m + " | " + cells.join(" | ").replace(/\|(?= )/g, "|") + " |");
      }
      L.push("");
    }
    const steps = perf.filter((r) => r.metric === "concurrency.step");
    if (steps.length) {
      L.push(
        "Concurrency ramp (each step opens N sessions at once, loads /load/heavy in each, then sends 20 CDP probes per session):",
        "",
      );
      L.push(
        "| Provider | N | Stable | Errors | Create p95 ms | CDP p95 ms | Mem per session MiB (tree PSS) | Chromium only MiB | CPU per session % | Host free GiB |",
        "|---|---|---|---|---|---|---|---|---|---|",
      );
      for (const r of steps) {
        const q = r.params as Record<string, unknown>;
        L.push(
          "| " +
            r.provider +
            " | " +
            r.value +
            " | " +
            (q.stable ? "yes" : "no") +
            " | " +
            (r.errors ?? 0) +
            " | " +
            q.createP95 +
            " | " +
            q.rttP95 +
            " | " +
            q.memMiBMean +
            " | " +
            (q.chromiumMemMiBMean ?? "–") +
            " | " +
            q.cpuPctMean +
            " | " +
            q.hostFreeGiB +
            " |",
        );
      }
      L.push("");
    }
  }

  if (agent.length) {
    L.push("## Agent eval", "");
    L.push(
      "Success rate with two 95% intervals. Wilson treats every run as independent. The task bootstrap resamples whole tasks (10,000 resamples, fixed seed), so it also counts how much the rate depends on which tasks are in the set; it is the honest one for comparing providers. Cost is the mean estimated USD per run from token counts (a lower bound when a run's usage is partial or unknown); duration is the mean wall time.",
      "",
    );
    const keys = [...new Set(agent.map((a) => a.runner + "|" + a.model + "|" + a.provider))].sort();
    L.push(
      "| Runner | Model | Provider | Pass | Rate (95% Wilson) | 95% task bootstrap | Mean cost $ | Mean duration s |",
      "|---|---|---|---|---|---|---|---|",
    );
    for (const k of keys) {
      const [runner, model, provider] = k.split("|");
      const mine = agent.filter(
        (a) => a.runner === runner && String(a.model) === model && a.provider === provider,
      );
      const pass = mine.filter((a) => a.pass === true).length;
      const [lo, hi] = wilson(pass, mine.length);
      const perTask = new Map<string, { pass: number; runs: number }>();
      for (const a of mine) {
        const c = perTask.get(String(a.taskId)) ?? { pass: 0, runs: 0 };
        c.runs++;
        if (a.pass === true) c.pass++;
        perTask.set(String(a.taskId), c);
      }
      const [blo, bhi] = taskBootstrap([...perTask.values()]);
      const costs = mine.map((a) => a.costUsd).filter((c): c is number => typeof c === "number");
      const dur = mine.map((a) => Number(a.durationMs) / 1000);
      L.push(
        "| " +
          runner +
          " | " +
          model +
          " | " +
          provider +
          " | " +
          pass +
          "/" +
          mine.length +
          " | " +
          pct(pass / mine.length) +
          " (" +
          pct(lo) +
          "–" +
          pct(hi) +
          ") | " +
          pct(blo) +
          "–" +
          pct(bhi) +
          " | " +
          (costs.length ? (costs.reduce((a, b) => a + b, 0) / costs.length).toFixed(4) : "–") +
          " | " +
          (dur.reduce((a, b) => a + b, 0) / dur.length).toFixed(1) +
          " |",
      );
    }
    L.push("");
    const tasks = [...new Set(agent.map((a) => String(a.taskId)))].sort();
    const cols = [...new Set(agent.map((a) => a.runner + "/" + a.provider))].sort();
    L.push(
      "Per task (passes / runs):",
      "",
      "| Task | " + cols.join(" | ") + " |",
      "|---|" + cols.map(() => "---|").join(""),
    );
    for (const t of tasks) {
      L.push(
        "| " +
          t +
          " | " +
          cols
            .map((c) => {
              const mine = agent.filter((a) => a.taskId === t && a.runner + "/" + a.provider === c);
              return mine.length ? mine.filter((a) => a.pass).length + "/" + mine.length : "–";
            })
            .join(" | ") +
          " |",
      );
    }
    L.push("");
    const failCats = new Map<string, number>();
    for (const a of agent)
      if (!a.pass)
        failCats.set(String(a.failureCategory), (failCats.get(String(a.failureCategory)) ?? 0) + 1);
    if (failCats.size)
      L.push(
        "Failure categories: " + [...failCats].map(([k, v]) => k + " " + v).join(", ") + ".",
        "",
      );
    const spend = agent.reduce((a, r) => a + (typeof r.costUsd === "number" ? r.costUsd : 0), 0);
    L.push("Total estimated model spend in these rows: $" + spend.toFixed(2) + ".", "");
  }

  L.push("## Known variance and limits", "");
  L.push(
    "- All providers ran on the same shared VPS; other tenants' load moves latency numbers. Compare p50s across providers from the same run, and treat differences under ~20% as noise unless repeated.",
    "- The local baseline is Playwright's Chromium build on the host, launched with --headless=new, with no container and no gateway, and with --no-sandbox when the harness runs as root (as on the VPS). OpenBase runs its Debian Chromium headful under Xvfb in a container behind the CDP gateway, with the sandbox on, so the browser versions differ. The local launch sets no download behaviour, no SwiftShader flag and no stealth settings, so its download, WebGL and fingerprint results describe this harness's launch config, not what Chromium can do.",
    "- That local baseline is for the suite and perf only. In the agent eval, local Stagehand ran the browser image's Chromium headful under Xvfb with OpenBase's flags, and local browser-use ran Playwright's headless build; docs/benchmarks.md says which comparisons are matched.",
    "- Agent-eval rates come from few runs per task; read the task-bootstrap interval, not the point estimate.",
    "",
  );
  return L.join("\n");
}

export async function writeReport(resultsDir: string, out: string) {
  const dirs = [
    resultsDir,
    ...(process.env.BENCH_AGENT_RESULTS ? process.env.BENCH_AGENT_RESULTS.split(",") : []),
  ];
  const rows = loadRows(dirs);
  writeFileSync(out, renderReport(rows, { generatedAt: new Date().toISOString() }));
  writeFileSync(
    join(dirname(out), "results-raw.jsonl"),
    rows.map((r) => JSON.stringify(r)).join("\n") + "\n",
  );
  console.log("wrote " + out + " from " + rows.length + " rows");
}
