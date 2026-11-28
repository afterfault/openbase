// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import type { Usage } from "./result.js";

type ModelName = `${"openai" | "anthropic" | "google"}/${string}`;
type Rates = {
  input: number;
  cached: number;
  cacheWrite?: number;
  output: number;
  /** Every token of a call whose prompt exceeds thresholdInputTokens costs multiplier times the base rate. */
  longContext?: { thresholdInputTokens: number; multiplier: number };
  source: string;
  checked: string;
};

// USD per million tokens at standard, on-demand text rates.
export const pricing = {
  "openai/gpt-5.4-mini": {
    input: 0.75,
    cached: 0.075,
    output: 4.5,
    checked: "2026-11-20",
    source: "https://developers.openai.com/api/docs/models/gpt-5.4-mini",
  },
  "anthropic/claude-sonnet-4-6": {
    input: 3,
    cached: 0.3,
    cacheWrite: 3.75,
    output: 15,
    checked: "2026-11-20",
    source: "https://platform.claude.com/docs/en/about-claude/pricing",
  },
  "anthropic/claude-haiku-5-5": {
    input: 0.1,
    cached: 0.01,
    cacheWrite: 0.125,
    output: 0.5,
    longContext: { thresholdInputTokens: 100_000, multiplier: 5 },
    checked: "2026-11-24",
    source: "https://platform.claude.com/docs/en/about-claude/pricing",
  },
  "google/gemini-2.5-flash": {
    input: 0.3,
    cached: 0.03,
    output: 2.5,
    checked: "2026-11-20",
    source: "https://ai.google.dev/gemini-api/docs/pricing#gemini-2.5-flash",
  },
} as const satisfies Partial<Record<ModelName, Rates>>;

export type PricedModel = keyof typeof pricing;
export function isPricedModel(value: string): value is PricedModel {
  return Object.hasOwn(pricing, value);
}

/** Calls with a prompt above this many tokens are reported separately by the runners. */
export const longContextThreshold = 100_000;

export function costUsd(model: PricedModel, usage: Usage): number {
  const rate: Rates = pricing[model];
  const uncached = usage.inputTokens - usage.cachedInputTokens - usage.cacheWriteTokens;
  const base =
    uncached * rate.input +
    usage.cachedInputTokens * rate.cached +
    usage.cacheWriteTokens * (rate.cacheWrite ?? rate.input) +
    usage.outputTokens * rate.output;
  // Long-context calls are priced conservatively: their input is surcharged at the
  // uncached rate even when part of it was a cache read.
  const long = rate.longContext
    ? (rate.longContext.multiplier - 1) *
      ((usage.longContextInputTokens ?? 0) * rate.input +
        (usage.longContextOutputTokens ?? 0) * rate.output)
    : 0;
  return (base + long) / 1_000_000;
}
