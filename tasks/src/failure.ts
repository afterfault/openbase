// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import type { Failure, RunnerName } from "./result.js";

export type RunStep = "infra" | "execute" | "grade";

export class RunError extends Error {
  constructor(
    public readonly category: Failure,
    detail: string,
  ) {
    super(detail);
  }
}

export function classify(error: unknown, runner: RunnerName, step: RunStep): Failure {
  if (error instanceof RunError) {
    if (runner === "oracle" && error.category !== "infra_error") return "site_changed";
    return error.category;
  }
  const message = error instanceof Error ? error.message : "";
  if (
    step === "infra" ||
    /browser has disconnected|browser, context or page has been closed|CDP (?:connection|transport) (?:closed|lost)|BrowserConnectionLost|browser crashed|websocket (?:closed|disconnected)|ECONNRESET/i.test(
      message,
    )
  )
    return "infra_error";
  if (runner === "oracle") return "site_changed";
  if (/timeout|timed out/i.test(message)) return "timeout";
  return step === "grade" ? "grader_mismatch" : "agent_error";
}
