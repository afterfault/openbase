// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { fileURLToPath } from "node:url";
import type { Reporter, TestModule } from "vitest/node";
import { skipReason } from "./cases";
import { config } from "./config";
import { type Report, writeReport } from "./report";

const output = fileURLToPath(new URL("../.results/", import.meta.url));

export default class ConformanceReporter implements Reporter {
  async onTestRunEnd(modules: readonly TestModule[]) {
    const live = modules.filter((module) => module.project.name === "live");
    if (!live.length || !live.some((module) => module.children.size > 0))
      return;
    const { cases } = await import("../live/catalog");
    const definitions = new Map(cases.map((item) => [item.name, item]));
    const options = config();
    const report: Report = {
      version: 1,
      target: options.target,
      phase: options.phase,
      timestamp: new Date().toISOString(),
      browserMinutes: 0,
      tests: [],
    };
    for (const module of live) {
      for (const test of module.children.allTests()) {
        const item = definitions.get(test.name);
        if (!item) continue;
        const result = test.result();
        const reason =
          result.state === "skipped"
            ? (skipReason(item, options) ?? "filtered by Vitest")
            : undefined;
        const meta = test.meta().conformance;
        report.browserMinutes += meta?.browserMinutes ?? 0;
        report.tests.push({
          name: item.name,
          phase: item.phase,
          operations: item.operations,
          status: result.state === "pending" ? "failed" : result.state,
          ...(reason ? { reason } : {}),
          durationMs: Math.round(test.diagnostic()?.duration ?? 0),
          exchanges: meta?.exchanges ?? [],
          ...(meta && Object.keys(meta.observations).length
            ? { observations: meta.observations }
            : {}),
        });
      }
    }
    report.browserMinutes = Number(report.browserMinutes.toFixed(3));
    for (const reason of new Set(
      report.tests.flatMap((test) => (test.reason ? [test.reason] : [])),
    )) {
      const count = report.tests.filter(
        (test) => test.reason === reason,
      ).length;
      console.log(`${count} skipped (${reason})`);
    }
    console.log(
      `Estimated browser-minutes used: ${report.browserMinutes.toFixed(3)}`,
    );
    console.log(`Conformance report: ${writeReport(output, report)}`);
  }
}
