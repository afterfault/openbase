// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import type { Target } from "./schema";

export type Config = {
  target: Target;
  base: URL;
  key?: string;
  keyB?: string;
  phase: number;
};

export function config(env = process.env): Config {
  const target = env.CONFORMANCE_TARGET ?? "openbase";
  if (target !== "openbase" && target !== "browserbase") {
    throw new Error("CONFORMANCE_TARGET must be openbase or browserbase");
  }
  const phase = Number(env.CONFORMANCE_PHASE ?? "0");
  if (
    !/^\d+$/.test(env.CONFORMANCE_PHASE ?? "0") ||
    !Number.isSafeInteger(phase)
  ) {
    throw new Error("CONFORMANCE_PHASE must be a non-negative integer");
  }
  let base: URL;
  try {
    base = new URL(
      env.CONFORMANCE_BASE_URL ??
        (target === "openbase"
          ? "http://127.0.0.1:8080"
          : "https://api.browserbase.com"),
    );
  } catch {
    throw new Error("CONFORMANCE_BASE_URL must be an HTTP(S) origin");
  }
  if (
    !["https:", "http:"].includes(base.protocol) ||
    base.username ||
    base.password ||
    base.pathname !== "/" ||
    base.search ||
    base.hash
  ) {
    throw new Error("CONFORMANCE_BASE_URL must be an HTTP(S) origin");
  }
  return {
    target,
    base,
    phase,
    key: env.CONFORMANCE_API_KEY || undefined,
    keyB: env.CONFORMANCE_API_KEY_B || undefined,
  };
}

export async function preflight({ base, key, target }: Config) {
  const response = await fetch(new URL("/v1/projects", base), {
    headers: key ? { "X-BB-API-Key": key } : undefined,
    signal: AbortSignal.timeout(4_000),
    redirect: "manual",
  }).catch(() => {
    throw new Error(
      `cannot reach target ${target} at ${base.origin} (GET /v1/projects)`,
    );
  });
  await response.body?.cancel();
  if (!key) throw new Error("CONFORMANCE_API_KEY is required");
  if (response.status !== 200) {
    throw new Error(
      `Target preflight GET /v1/projects returned HTTP ${response.status} (expected 200)`,
    );
  }
}
