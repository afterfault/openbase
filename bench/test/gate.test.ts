// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { evaluateCases, evaluateGate, type Thresholds } from "../src/gate.ts";

const t: Thresholds = {
  provider: "openbase",
  knownFailing: { "files.upload-large": "limit" },
  required: ["a.one", "a.two"],
  perf: { "cdp.rtt": { stat: "p95", max: 10 } },
};
const row = (id: string, status: string, provider = "openbase") => ({
  kind: "case",
  provider,
  id,
  status,
});
const rtt = (p95: number, extra: Record<string, unknown> = {}) => ({
  kind: "perf",
  provider: "openbase",
  metric: "cdp.rtt",
  summary: { n: 50, p50: p95 / 2, p95 },
  ...extra,
});

describe("evaluateGate", () => {
  it("passes a clean run and absorbs a retried flake", () => {
    const r = evaluateGate(
      [row("a.one", "pass"), row("a.two", "fail"), row("a.two", "pass"), rtt(4)],
      t,
    );
    expect(r.ok).toBe(true);
    expect(r.lines.some((l) => l.startsWith("FLAKE"))).toBe(true);
  });
  it("fails on a regression, a missing case and a slow metric", () => {
    const r = evaluateGate([row("a.one", "fail"), row("a.one", "error"), rtt(40)], t);
    expect(r.ok).toBe(false);
    expect(r.lines.filter((l) => l.startsWith("REGRESS"))).toHaveLength(2);
    expect(r.lines.some((l) => l.startsWith("MISSING  a.two"))).toBe(true);
  });
  it("tolerates known failures, flags fixed ones, ignores other providers", () => {
    const r = evaluateGate(
      [
        row("a.one", "pass"),
        row("a.two", "pass"),
        row("files.upload-large", "error"),
        row("x.local-only", "fail", "local"),
        rtt(4),
      ],
      t,
    );
    expect(r.ok).toBe(true);
    expect(r.lines.some((l) => l.startsWith("KNOWN"))).toBe(true);
    const fixed = evaluateGate(
      [row("a.one", "pass"), row("a.two", "pass"), row("files.upload-large", "pass"), rtt(4)],
      t,
    );
    expect(fixed.lines.some((l) => l.startsWith("FIXED?"))).toBe(true);
  });
  it("fails a metric that produced no number", () => {
    const r = evaluateGate(
      [
        row("a.one", "pass"),
        row("a.two", "pass"),
        { kind: "perf", provider: "openbase", metric: "cdp.rtt" },
      ],
      t,
    );
    expect(r.ok).toBe(false);
  });

  // Reproduced in review: every required case passed and perf only wrote create.failed.
  it("fails when a perf phase crashed and its metrics are missing", () => {
    const r = evaluateGate(
      [
        row("a.one", "pass"),
        row("a.two", "pass"),
        {
          kind: "perf",
          provider: "openbase",
          metric: "create.failed",
          value: null,
          errors: 1,
          note: "boom",
        },
      ],
      t,
    );
    expect(r.ok).toBe(false);
    expect(r.lines).toContain("REGRESS  create.failed: boom");
    expect(r.lines).toContain("MISSING  cdp.rtt produced no row");
  });
  // Reproduced in review: every required case skipped, no perf thresholds.
  it("fails when every required case only skipped", () => {
    const r = evaluateGate([row("a.one", "skip"), row("a.two", "skip"), row("a.two", "skip")], {
      ...t,
      perf: {},
    });
    expect(r.ok).toBe(false);
    expect(r.lines.filter((l) => l.includes("skipped on every attempt"))).toHaveLength(2);
  });
  it("fails a crashed phase even when the gated metric is present", () => {
    const r = evaluateGate(
      [
        row("a.one", "pass"),
        row("a.two", "pass"),
        rtt(4),
        { kind: "perf", provider: "openbase", metric: "liveview.failed" },
      ],
      t,
    );
    expect(r.ok).toBe(false);
  });
  it("fails a gated metric that recorded failures, such as failed creates", () => {
    const r = evaluateGate([row("a.one", "pass"), row("a.two", "pass"), rtt(4, { errors: 3 })], t);
    expect(r.ok).toBe(false);
    expect(r.lines).toContain("REGRESS  cdp.rtt recorded 3 error(s)");
  });
  it("refuses a p95 gate on too few samples", () => {
    const small = { ...rtt(4), summary: { n: 5, p50: 2, p95: 4 } };
    const r = evaluateGate([row("a.one", "pass"), row("a.two", "pass"), small], t);
    expect(r.ok).toBe(false);
    expect(r.lines[r.lines.length - 1]).toMatch(/^CONFIG/);
    const p50 = evaluateGate([row("a.one", "pass"), row("a.two", "pass"), small], {
      ...t,
      perf: { "cdp.rtt": { stat: "p50", max: 10 } },
    });
    expect(p50.ok).toBe(true);
  });
});

// The suite command's exit code is evaluateCases over the rows it wrote.
describe("suite exit verdict", () => {
  it("exits 0 when a case fails once and passes on its retry", () => {
    const rows = [row("a.one", "pass"), row("a.two", "fail"), row("a.two", "pass")];
    expect(evaluateCases(rows, "openbase", {}).ok).toBe(true);
  });
  it("exits 0 for a case listed as known-failing", () => {
    const rows = [row("files.upload-large", "error"), row("files.upload-large", "error")];
    expect(evaluateCases(rows, "openbase", t.knownFailing).ok).toBe(true);
    expect(evaluateCases(rows, "openbase", {}).ok).toBe(false);
  });
  it("exits 1 when every attempt of a case failed", () => {
    const rows = [row("a.one", "fail"), row("a.one", "error"), row("a.two", "pass")];
    expect(evaluateCases(rows, "openbase", {}).ok).toBe(false);
  });
  it("does not fail on skips", () => {
    expect(evaluateCases([row("a.one", "skip")], "openbase", {}).ok).toBe(true);
  });
});
