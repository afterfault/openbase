// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { z } from "zod";

export const providerSchema = z.enum(["openbase", "browserbase", "local"]);
export const runnerSchema = z.enum(["oracle", "stagehand", "browser-use"]);
export const failureSchema = z.enum([
  "agent_error",
  "grader_mismatch",
  "blocked",
  "captcha",
  "timeout",
  "infra_error",
  "site_changed",
]);

export const usageSchema = z
  .strictObject({
    inputTokens: z.int().nonnegative(),
    outputTokens: z.int().nonnegative(),
    cachedInputTokens: z.int().nonnegative(),
    cacheWriteTokens: z.int().nonnegative(),
    reasoningTokens: z.int().nonnegative(),
    // Tokens from model calls whose prompt exceeded a long-context threshold
    // (see pricing.ts). They are already included in the totals above.
    longContextInputTokens: z.int().nonnegative().optional(),
    longContextOutputTokens: z.int().nonnegative().optional(),
  })
  .refine(
    (usage) =>
      usage.cachedInputTokens + usage.cacheWriteTokens <= usage.inputTokens &&
      (usage.longContextInputTokens ?? 0) <= usage.inputTokens &&
      (usage.longContextOutputTokens ?? 0) <= usage.outputTokens,
  );

export type Usage = z.infer<typeof usageSchema>;
export const zeroUsage: Usage = {
  inputTokens: 0,
  outputTokens: 0,
  cachedInputTokens: 0,
  cacheWriteTokens: 0,
  reasoningTokens: 0,
};

export function addUsage(a: Usage, b: Usage): Usage {
  const sum: Usage = {
    inputTokens: a.inputTokens + b.inputTokens,
    outputTokens: a.outputTokens + b.outputTokens,
    cachedInputTokens: a.cachedInputTokens + b.cachedInputTokens,
    cacheWriteTokens: a.cacheWriteTokens + b.cacheWriteTokens,
    reasoningTokens: a.reasoningTokens + b.reasoningTokens,
  };
  if (a.longContextInputTokens !== undefined || b.longContextInputTokens !== undefined) {
    sum.longContextInputTokens = (a.longContextInputTokens ?? 0) + (b.longContextInputTokens ?? 0);
    sum.longContextOutputTokens =
      (a.longContextOutputTokens ?? 0) + (b.longContextOutputTokens ?? 0);
  }
  return sum;
}

export const resultSchema = z
  .strictObject({
    taskId: z.string().regex(/^[a-z0-9]+(?:-[a-z0-9]+)*$/),
    provider: providerSchema,
    runner: runnerSchema,
    model: z.string().min(1).nullable(),
    pass: z.boolean(),
    detail: z.string().min(1),
    failureCategory: failureSchema.nullable(),
    durationMs: z.int().nonnegative(),
    sessionId: z.string().min(1).nullable(),
    tokenUsage: usageSchema.nullable(),
    costUsd: z.number().nonnegative().nullable(),
    /** tokenUsage and costUsd are a lower bound: the runner stopped mid-call. */
    usagePartial: z.literal(true).optional(),
  })
  .refine(
    (row) =>
      row.pass === (row.failureCategory === null) &&
      (row.runner === "oracle") === (row.model === null) &&
      (row.tokenUsage === null) === (row.costUsd === null) &&
      (!row.pass || (row.sessionId !== null && row.tokenUsage !== null)),
  );

export type Result = z.infer<typeof resultSchema>;
export type ProviderName = z.infer<typeof providerSchema>;
export type RunnerName = z.infer<typeof runnerSchema>;
export type Failure = z.infer<typeof failureSchema>;
