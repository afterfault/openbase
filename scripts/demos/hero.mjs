// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// hero.mjs: the README hero clip, 1600x900. hero-flow.mjs (left, in kitty) is a
// coding agent's loop over OpenBase MCP, scripted with no model: it checks a
// local dev server through a tunnel and proves sign-up works. The dashboard
// (right) follows the same session live, then shows the run's steps.
import { sleep } from "./lib.mjs";
import { followSession, splitScene } from "./scene.mjs";

const out = process.argv[2] ?? "out";
process.env.DEMOS_RELEASE_AFTER_MS ??= "6000";
await splitScene({
  name: "hero", script: "hero-flow.mjs", display: Number(process.env.DEMOS_DISPLAY ?? 186), out, tailMs: 3500,
  width: 1600, height: 900, termWidth: 600, fontSize: 15,
  right: async (ctx) => {
    await followSession(ctx);
    await ctx.wait(ctx.files.done, "the run to end");
    await sleep(900);
    await ctx.page.evaluate(() => document.querySelector(".panel.runs").scrollIntoView({ behavior: "smooth", block: "start" }));
  },
});
