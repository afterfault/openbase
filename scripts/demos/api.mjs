// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// api.mjs: the Fetch and Search clip: api-tour.sh typed and run in kitty.
import { join } from "node:path";
import { env, sleep } from "./lib.mjs";
import { kitty, record, startX, stopAll } from "./xscene.mjs";
import { existsSync, rmSync } from "node:fs";

const out = process.argv[2] ?? "out";
const e = env();
const W = 1280, H = 720;
const done = join(out, "api.done");
rmSync(done, { force: true });
try {
  await startX(Number(process.env.DEMOS_DISPLAY ?? 187), W, H);
  await kitty(["bash", "-c", `bash ${new URL("api-tour.sh", import.meta.url).pathname}; touch ${done}; sleep 600`], {
    x: 0, y: 0, width: W, height: H, fontSize: 12.5, title: "api-term",
    env: { OPENBASE_URL: e.OPENBASE_URL, OPENBASE_API_KEY: e.OPENBASE_API_KEY },
  });
  const stop = record(join(out, "api-raw.mp4"), { width: W, height: H });
  for (let t = 0; t < 180000 && !existsSync(done); t += 200) await sleep(200);
  if (!existsSync(done)) throw new Error("api-tour.sh did not finish");
  await sleep(1000);
  await stop();
} finally {
  await stopAll();
}
