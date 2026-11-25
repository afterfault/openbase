// wikipedia.mjs: wait until Wikipedia serves this host's sessions. Wikipedia
// answers 429 for a while after many requests from one address, which would
// put an error page in the terminal clips.
import { api, env, sleep } from "./lib.mjs";

export async function waitForWikipedia(url, ms = 15 * 60 * 1000) {
  const e = env();
  for (let t = 0; ; t += 30000) {
    const r = await api(e, "POST", "/v1/fetch", { url, format: "markdown", engine: "browser" }).catch((err) => ({ statusCode: String(err) }));
    if (r.statusCode === 200) return;
    if (t >= ms) throw new Error(`Wikipedia still answers ${r.statusCode} for ${url}`);
    console.error(`[wikipedia] ${url} answered ${r.statusCode}; waiting`);
    await sleep(30000);
  }
}
