// term-shot.mjs: a still of "openbase term" on Wikipedia in kitty, 2560x1600.
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { env, sleep } from "./lib.mjs";
import { waitForWikipedia } from "./wikipedia.mjs";
import { grab, kitty, startX, stopAll, xdo } from "./xscene.mjs";

const out = join(process.argv[2] ?? "out", "shots");
mkdirSync(out, { recursive: true });
const e = env();
// ?banner=none keeps Wikipedia's fundraising and event banners out of the shot.
const url = "https://en.wikipedia.org/wiki/Web_browser?banner=none";
await waitForWikipedia(url);
try {
  await startX(Number(process.env.DEMOS_DISPLAY ?? 185), 2560, 1600);
  await kitty([process.env.DEMOS_OPENBASE_BIN ?? new URL("../../bin/openbase", import.meta.url).pathname, "term", "--fps", "15", url], {
    x: 0, y: 0, width: 2560, height: 1600, fontSize: 24, title: "term-shot", env: { OPENBASE_URL: e.OPENBASE_URL, OPENBASE_API_KEY: e.OPENBASE_API_KEY },
  });
  await sleep(9000);
  grab(join(out, "terminal-kitty.png"), { width: 2560, height: 1600 });
  xdo(["key", "ctrl+bracketright"]);
  xdo(["key", "q"]);
  await sleep(1500);
} finally {
  await stopAll();
}
