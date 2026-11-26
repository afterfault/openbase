// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// mcp.mjs: the coding-agent clip. mcp-flow.mjs (left) drives OpenBase over MCP;
// the dashboard (right) shows the session's live view, then the run's steps
// and the grader's verdict.
import { sleep } from "./lib.mjs";
import { followSession, splitScene } from "./scene.mjs";

const out = process.argv[2] ?? "out";
process.env.DEMOS_ARTIFACTS ??= out + "/mcp";
process.env.DEMOS_RELEASE_AFTER_MS ??= "8000";
await splitScene({
  name: "mcp", script: "mcp-flow.mjs", display: Number(process.env.DEMOS_DISPLAY ?? 188), out, tailMs: 5000,
  right: async (ctx) => {
    await followSession(ctx);
    await ctx.wait(ctx.files.done, "the run to end");
    await sleep(1200);
    await ctx.page.evaluate(() => document.querySelector(".panel.runs").scrollIntoView({ behavior: "smooth", block: "start" }));
  },
});
