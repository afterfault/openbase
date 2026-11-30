// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// scene.mjs: a split-screen capture. A command runs in kitty on the left; a
// Chromium window on the right shows whatever the scene opens in it (the
// dashboard, a handoff page). The command signals progress through files in
// the output directory: <name>.session (a session id), <name>.done.
import { existsSync, mkdirSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { dashboard, env, sleep } from "./lib.mjs";
import { kitty, record, startX, stopAll } from "./xscene.mjs";

export const W = 1440;
export const H = 810;
export const TERM_W = 520;

// waitFile waits for a file the command writes and returns its content.
export async function waitFile(file, ms, what, exitFile) {
  for (let t = 0; t < ms && !existsSync(file); t += 100) {
    if (exitFile && existsSync(exitFile) && readFileSync(exitFile, "utf8").trim() !== "0" && !existsSync(file)) {
      const err = exitFile.replace(/\.exit$/, ".err");
      throw new Error(`the scene's command failed while we waited for ${what}:\n${existsSync(err) ? readFileSync(err, "utf8").slice(-2000) : ""}`);
    }
    await sleep(100);
  }
  if (!existsSync(file)) throw new Error(`timed out waiting for ${what}`);
  return readFileSync(file, "utf8").trim();
}

// splitScene records the scene to <out>/<name>-raw.mp4. right(ctx) drives the
// right-hand window while the command runs; the recording stops tailMs after
// the command writes <name>.done.
// width, height and termWidth size the display and the terminal column;
// fontSize is the terminal's, scale the right window's device scale factor.
export async function splitScene({ name, script, display, out, startUrl, right, tailMs = 2500, timeoutMs = 240000, signedIn = true, width = W, height = H, termWidth = TERM_W, fontSize = 12, scale = 1 }) {
  const e = env();
  mkdirSync(out, { recursive: true });
  const files = { session: join(out, `${name}.session`), done: join(out, `${name}.done`), handoff: join(out, `${name}.handoff`), exit: join(out, `${name}.exit`), err: join(out, `${name}.err`) };
  for (const f of Object.values(files)) rmSync(f, { force: true });
  let close;
  try {
    await startX(display, width, height);
    // startUrl null: the right window opens later, when right() calls open(url),
    // so a page that only exists mid-scene (a handoff link) loads as an app
    // window with no address bar.
    const open = async (url) => {
      const d = await dashboard(signedIn ? e : { ...e, OPENBASE_ADMIN_KEY: "" }, { headed: true, scale, x: termWidth, y: 0, width: width - termWidth, height, url });
      close = d.close;
      return d.page;
    };
    let page;
    if (startUrl !== null) {
      const url = startUrl ?? `${e.OPENBASE_URL}/dashboard/#/p/${e.OPENBASE_PROJECT}/sessions`;
      page = await open(url);
      await page.goto(url);
      await page.reload();
    }
    await kitty(["bash", "-c", `printf "\\e[?25l\\e[90m$\\e[0m node ${script}\\n"; sleep 1.2; node ${script} 2>\"$DEMOS_ERR_FILE\"; echo $? >\"$DEMOS_EXIT_FILE\"; sleep 600`], {
      x: 0, y: 0, width: termWidth, height, fontSize, title: `${name}-term`,
      env: { DEMOS_SESSION_FILE: files.session, DEMOS_DONE_FILE: files.done, DEMOS_HANDOFF_FILE: files.handoff, DEMOS_EXIT_FILE: files.exit, DEMOS_ERR_FILE: files.err, NODE_NO_WARNINGS: "1" },
    });
    const stop = record(join(out, `${name}-raw.mp4`), { width, height });
    const started = Date.now();
    await right?.({ e, page, open, files, wait: (f, what) => waitFile(f, timeoutMs, what, files.exit) });
    await waitFile(files.done, timeoutMs - (Date.now() - started), `${script} to finish`, files.exit);
    await sleep(tailMs);
    await stop();
  } finally {
    await close?.();
    await stopAll();
  }
}

// followSession clicks the new session in the dashboard's list once the
// command has created it, then brings the live view to the top.
export async function followSession({ page, files, wait }) {
  const id = await wait(files.session, "a session");
  const row = page.locator(`a[href$="/s/${id}"]`);
  await row.waitFor({ timeout: 15000 });
  await sleep(700);
  await row.click();
  await page.locator("iframe.viewer").waitFor({ timeout: 15000 });
  await sleep(600);
  await page.evaluate(() => document.querySelector("iframe.viewer").closest(".panel").scrollIntoView({ behavior: "smooth", block: "start" }));
  return id;
}
