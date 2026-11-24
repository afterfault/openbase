import { describe, expect, it } from "vitest";
import { evaluateGate, type Thresholds } from "../src/gate.ts";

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

describe("evaluateGate", () => {
  it("passes a clean run and absorbs a retried flake", () => {
    const r = evaluateGate(
      [
        row("a.one", "pass"),
        row("a.two", "fail"),
        row("a.two", "pass"),
        { kind: "perf", provider: "openbase", metric: "cdp.rtt", summary: { p95: 4 } },
      ],
      t,
    );
    expect(r.ok).toBe(true);
    expect(r.lines.some((l) => l.startsWith("FLAKE"))).toBe(true);
  });
  it("fails on a regression, a missing case and a slow metric", () => {
    const r = evaluateGate(
      [
        row("a.one", "fail"),
        row("a.one", "error"),
        { kind: "perf", provider: "openbase", metric: "cdp.rtt", summary: { p95: 40 } },
      ],
      t,
    );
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
      ],
      t,
    );
    expect(r.ok).toBe(true);
    expect(r.lines.some((l) => l.startsWith("KNOWN"))).toBe(true);
    const fixed = evaluateGate(
      [row("a.one", "pass"), row("a.two", "pass"), row("files.upload-large", "pass")],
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
});
