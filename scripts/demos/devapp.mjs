// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// devapp.mjs: start the Fieldnotes dev server and "openbase tunnel" to it, as a
// developer would before handing the app to a coding agent.
import { spawn } from "node:child_process";
import { say, style } from "./lib.mjs";

export async function startDevApp(e, port, flag) {
  const dev = spawn("node", [new URL("devserver.mjs", import.meta.url).pathname, String(port), flag ?? ""], { stdio: "ignore" });
  await say(`${style.dim("$")} openbase tunnel ${port}`);
  const bin = process.env.DEMOS_OPENBASE_BIN ?? new URL("../../bin/openbase", import.meta.url).pathname;
  const tunnel = spawn(bin, ["tunnel", String(port)], { stdio: ["ignore", "pipe", "pipe"], env: { ...process.env, OPENBASE_URL: e.OPENBASE_URL, OPENBASE_API_KEY: e.OPENBASE_API_KEY } });
  let err = "";
  tunnel.stderr.on("data", (b) => (err += b));
  await new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(`the tunnel did not open: ${err}`)), 15000);
    tunnel.on("exit", (code) => reject(new Error(`openbase tunnel exited with ${code}: ${err}`)));
    tunnel.stdout.on("data", (b) => {
      if (String(b).includes(" open")) {
        clearTimeout(t);
        resolve();
      }
    });
  });
  return [dev, tunnel];
}
