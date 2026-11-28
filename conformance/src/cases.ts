// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import type { Config } from "./config";
import type { Fixture } from "./fixture";

export type ConformanceCase = {
  name: string;
  phase: number;
  operations: readonly string[];
  timeoutMs?: number;
  openbaseOnly?: boolean;
  secondProject?: boolean;
  run: (fixture: Fixture) => Promise<void>;
};

export function skipReason(
  item: ConformanceCase,
  config: Config,
): string | undefined {
  if (config.phase < item.phase) return `phase ${item.phase}`;
  if (item.openbaseOnly && config.target !== "openbase") return "OpenBase only";
  if (item.secondProject && !config.keyB)
    return "CONFORMANCE_API_KEY_B is absent";
}
