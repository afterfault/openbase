// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { spawn } from "node:child_process";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import { check, type Fixture } from "../src/fixture";

type WireResponse = {
  method: string;
  path: string;
  status: number;
  media: string;
  body: unknown;
};
const python = fileURLToPath(new URL("../python/", import.meta.url));

export async function pythonSmoke(fixture: Fixture) {
  const child = spawn(
    "uv",
    ["run", "--locked", "--project", python, "python", `${python}smoke.py`],
    {
      stdio: ["ignore", "pipe", "pipe"],
      env: {
        PATH: process.env.PATH,
        UV_CACHE_DIR: process.env.UV_CACHE_DIR,
        CONFORMANCE_BASE_URL: fixture.config.base.origin,
        CONFORMANCE_API_KEY: fixture.config.key,
      },
      timeout: 65_000,
      killSignal: "SIGKILL",
    },
  );
  const lines = createInterface({ input: child.stdout });
  let malformed = false;
  lines.on("line", (line) => {
    try {
      const { method, path, status, media, body } = JSON.parse(
        line,
      ) as WireResponse;
      fixture.observe(method, path, status, media, body);
    } catch {
      malformed = true;
    }
  });
  // The runner's stderr says why it failed; keep its end for the failure.
  let stderr = "";
  child.stderr.on("data", (chunk: Buffer) => {
    stderr = (stderr + chunk.toString()).slice(-2000);
  });
  let spawnError: NodeJS.ErrnoException | undefined;
  child.on("error", (error) => {
    spawnError = error;
  });
  const code = await new Promise<number | null>((resolve) => {
    child.once("close", resolve);
  });
  check(
    spawnError?.code !== "ENOENT",
    "uv is required for the official Python SDK test",
  );
  check(!malformed, "Python SDK runner returned a malformed response frame");
  const key = fixture.config.key;
  const why = (key ? stderr.split(key).join("***") : stderr).trim();
  check(
    code === 0,
    `Python SDK create, retrieve or release failed (exit ${code}): ${why}`,
  );
  check(
    fixture.exchanges.length === 3 &&
      fixture.exchanges.map(({ status }) => status).join(",") === "201,200,200",
    "Python SDK did not complete the expected create, retrieve and release exchanges",
  );
}
