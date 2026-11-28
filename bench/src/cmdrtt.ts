// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import type { Cdp } from "./cdp.ts";

/** The three commands the gateway-overhead step times, each a plain echo of work Chromium does fast. */
export const commands = ["evaluate", "getDocument", "mouseMove"] as const;

/** Round-trip times (ms) of n rounds of each command on one attached page. */
export async function commandRtt(
  cdp: Cdp,
  sid: string,
  n: number,
): Promise<Record<string, number[]>> {
  const out: Record<string, number[]> = { evaluate: [], getDocument: [], mouseMove: [] };
  const time = async (name: string, method: string, params: Record<string, unknown>) => {
    const t0 = performance.now();
    await cdp.send(method, params, sid);
    out[name]?.push(performance.now() - t0);
  };
  for (let i = 0; i < n; i++) {
    await time("evaluate", "Runtime.evaluate", { expression: String(i), returnByValue: true });
    await time("getDocument", "DOM.getDocument", { depth: 1 });
    await time("mouseMove", "Input.dispatchMouseEvent", {
      type: "mouseMoved",
      x: 10 + (i % 100),
      y: 10,
    });
  }
  return out;
}
