// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Strips credentials from text before it enters a result row or the CI
// artifact. Session URLs carry signingKey=..., and Playwright's connect errors
// quote the whole connect URL.
const patterns: [RegExp, string][] = [
  [/\b(signingKey|signing_key|live|token|apiKey|api_key|key)=[^&\s"'\\]+/gi, "$1=[redacted]"],
  [/\bBearer\s+[A-Za-z0-9._~+/=-]+/g, "Bearer [redacted]"],
  [/\bob_[A-Za-z0-9_]{16,}/g, "ob_[redacted]"],
];

export function redact(text: string): string {
  let out = text;
  for (const [re, to] of patterns) out = out.replace(re, to);
  return out;
}
