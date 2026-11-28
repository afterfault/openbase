// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Where the fixture server is, as seen by the browser and by the harness.
import { createHash, X509Certificate } from "node:crypto";
import { readFileSync } from "node:fs";

export type Fixture = {
  /** Origins the browser loads. a and b are different sites. */
  httpA: string;
  httpB: string;
  httpsA: string;
  httpsB: string;
  /** Proxy URL the browser (or the provider) connects to. */
  proxy: string;
  /** Base URL the harness uses to read fixture logs. */
  api: string;
  /** PEM of the CA that signed the HTTPS leaf, when the fixture is private. */
  caPem?: string;
  /** base64 SHA-256 of the leaf's SPKI, for local Chromium. */
  leafSpki?: string;
};

export function fixtureFromEnv(env: NodeJS.ProcessEnv = process.env): Fixture {
  const http = Number(env.BENCH_FIXTURE_HTTP_PORT ?? 18110);
  const https = Number(env.BENCH_FIXTURE_HTTPS_PORT ?? 18143);
  const proxy = Number(env.BENCH_FIXTURE_PROXY_PORT ?? 18112);
  const caPem = env.BENCH_FIXTURE_CA ? readFileSync(env.BENCH_FIXTURE_CA, "utf8") : undefined;
  let leafSpki: string | undefined;
  if (env.BENCH_FIXTURE_LEAF) {
    const cert = new X509Certificate(readFileSync(env.BENCH_FIXTURE_LEAF));
    leafSpki = createHash("sha256")
      .update(cert.publicKey.export({ type: "spki", format: "der" }))
      .digest("base64");
  }
  // A public deployment (needed for Browserbase) sets explicit origins.
  return {
    httpA: env.BENCH_FIXTURE_HTTP_A ?? "http://fixa.test:" + http,
    httpB: env.BENCH_FIXTURE_HTTP_B ?? "http://fixb.test:" + http,
    httpsA: env.BENCH_FIXTURE_HTTPS_A ?? "https://fixa.test:" + https,
    httpsB: env.BENCH_FIXTURE_HTTPS_B ?? "https://fixb.test:" + https,
    proxy: env.BENCH_FIXTURE_PROXY ?? "http://proxy.test:" + proxy,
    api: env.BENCH_FIXTURE_API ?? "http://127.0.0.1:" + http,
    caPem,
    leafSpki,
  };
}

export async function fixtureJson<T>(fx: Fixture, path: string): Promise<T> {
  const res = await fetch(fx.api + path, { signal: AbortSignal.timeout(10_000) });
  if (!res.ok) throw new Error("fixture " + path + " returned " + res.status);
  return (await res.json()) as T;
}
