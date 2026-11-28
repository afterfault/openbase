// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// sites.mjs: the page the terminal scenes open, and a wait for it to answer.
// DEMOS_TERM_SITE picks it: "mdn" (default) or "wikipedia". Wikipedia answers
// 429 for a while to an address that loads it often (a shared egress IP, say),
// which would put an error page in the capture, so it is opt-in.
import { api, env, sleep } from "./lib.mjs";

const SITES = {
  mdn: {
    start: "https://developer.mozilla.org/en-US/docs/Web/HTML",
    next: "https://developer.mozilla.org/en-US/docs/Web/CSS",
  },
  wikipedia: {
    // ?banner=none keeps the fundraising and event banners out of the capture.
    start: "https://en.wikipedia.org/wiki/Web_browser?banner=none",
    next: "https://en.wikipedia.org/wiki/Chromium_(web_browser)",
  },
};

export function termSite() {
  const name = process.env.DEMOS_TERM_SITE ?? "mdn";
  const site = SITES[name];
  if (!site) throw new Error(`DEMOS_TERM_SITE=${name}: want one of ${Object.keys(SITES).join(", ")}`);
  return { name, ...site };
}

// waitForSite polls /v1/fetch with the browser engine until the page answers
// 200, so a rate-limited site delays the scene instead of spoiling it.
export async function waitForSite(url, ms = 15 * 60 * 1000) {
  const e = env();
  for (let t = 0; ; t += 30000) {
    const r = await api(e, "POST", "/v1/fetch", { url, format: "markdown", engine: "browser" }).catch((err) => ({ statusCode: String(err) }));
    if (r.statusCode === 200) return;
    if (t >= ms) throw new Error(`${url} still answers ${r.statusCode}`);
    console.error(`[site] ${url} answered ${r.statusCode}; waiting`);
    await sleep(30000);
  }
}
