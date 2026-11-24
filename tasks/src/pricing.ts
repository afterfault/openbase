import type { Usage } from "./result.js";

type ModelName = `${"openai" | "anthropic" | "google"}/${string}`;
type Rates = {
  input: number;
  cached: number;
  cacheWrite?: number;
  output: number;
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

export function costUsd(model: PricedModel, usage: Usage): number {
  const rate: Rates = pricing[model];
  const uncached = usage.inputTokens - usage.cachedInputTokens - usage.cacheWriteTokens;
  return (
    (uncached * rate.input +
      usage.cachedInputTokens * rate.cached +
      usage.cacheWriteTokens * (rate.cacheWrite ?? rate.input) +
      usage.outputTokens * rate.output) /
    1_000_000
  );
}
