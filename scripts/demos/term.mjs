// term.mjs: "openbase term" browsing Wikipedia inside kitty, captured from a
// private X display. The keys are sent with xdotool, as a person would type
// them: open a page, scroll, edit the URL, go back, quit.
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { env, sleep } from "./lib.mjs";
import { waitForWikipedia } from "./wikipedia.mjs";
import { kitty, record, startX, stopAll, typeText, xdo } from "./xscene.mjs";

const e = env();
const out = process.argv[2] ?? "out";
mkdirSync(out, { recursive: true });
const W = 1280;
const H = 760;
const bin = process.env.DEMOS_OPENBASE_BIN ?? new URL("../../bin/openbase", import.meta.url).pathname;
// ?banner=none keeps Wikipedia's fundraising and event banners out of the clip.
const start = "https://en.wikipedia.org/wiki/Web_browser?banner=none";
const leader = async (key) => {
  xdo(["key", "ctrl+bracketright"]);
  await sleep(150);
  xdo(["key", key]);
};
const wheel = async (button, n, gap = 140) => {
  for (let i = 0; i < n; i++) {
    xdo(["click", button]);
    await sleep(gap);
  }
};

await waitForWikipedia(start);
try {
  await startX(Number(process.env.DEMOS_DISPLAY ?? 187), W, H);
  await kitty(["bash", "-c", `printf "\\e[90m$\\e[0m openbase term $1\\n"; sleep 1; exec "$0" term --fps 30 "$1"`, bin, start], {
    width: W, height: H, fontSize: 12, title: "term",
    env: { OPENBASE_URL: e.OPENBASE_URL, OPENBASE_API_KEY: e.OPENBASE_API_KEY },
  });
  const stop = record(join(out, "term-raw.mp4"), { width: W, height: H });
  await sleep(7000); // session start and first frame
  await sleep(1500);
  xdo(["mousemove", String(W / 2), String(H / 2)]);
  await sleep(300);
  await wheel(5, 10);
  await sleep(1800);
  await wheel(4, 10, 90);
  await sleep(1000);
  await leader("l");
  await sleep(500);
  xdo(["key", "ctrl+u"]);
  await typeText("https://en.wikipedia.org/wiki/Chromium_(web_browser)", 35);
  xdo(["key", "Return"]);
  await sleep(4500);
  await wheel(5, 6);
  await sleep(2200);
  await leader("b");
  await sleep(3500);
  await leader("q");
  await sleep(1500);
  await stop();
} finally {
  await stopAll();
}
