// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";
import { z } from "zod";
import { RunError } from "../failure.js";
import type { PricedModel } from "../pricing.js";
import { failureSchema, usageSchema } from "../result.js";

export type AgentRequest = {
  goal: string;
  start_url: string;
  cdp_url: string;
  session_id: string;
  model: PricedModel;
  upload_path?: string;
  /** The upload's bytes, for a runner that sends local files through the page (browser-use). */
  upload_content?: string;
  remote?: { apiKey: string; baseUrl: string };
};

export const replySchema = z.strictObject({
  answer: z.string(),
  usage: usageSchema.nullable(),
  failure: failureSchema.nullable(),
  /** usage covers only the calls that finished: the run stopped part way. */
  usagePartial: z.literal(true).optional(),
});

export type AgentReply = z.infer<typeof replySchema>;

export async function runSubprocess(
  command: string,
  args: string[],
  request: AgentRequest,
): Promise<AgentReply> {
  const signal = AbortSignal.timeout(240_000);
  const child = spawn(command, args, {
    stdio: ["pipe", "pipe", "ignore"],
    signal,
    killSignal: "SIGKILL",
  });
  return new Promise((resolve, reject) => {
    let stdout = "";
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk: string) => {
      stdout += chunk;
      if (stdout.length > 1_048_576) {
        child.kill("SIGKILL");
        reject(new RunError("agent_error", "Runner output exceeded its limit"));
      }
    });
    child.on("error", () =>
      reject(
        signal.aborted
          ? new RunError("timeout", "Runner subprocess exceeded its deadline")
          : new RunError("infra_error", "Runner subprocess could not start"),
      ),
    );
    child.on("close", (code) => {
      if (code !== 0) {
        reject(new RunError("agent_error", "Runner subprocess exited without a result"));
        return;
      }
      try {
        resolve(replySchema.parse(JSON.parse(stdout)));
      } catch {
        reject(new RunError("agent_error", "Runner subprocess returned invalid JSON"));
      }
    });
    child.stdin.on("error", () => {});
    child.stdin.end(JSON.stringify(request));
  });
}

const pythonProject = fileURLToPath(new URL("../../browser_use/", import.meta.url));
const stagehandWorker = fileURLToPath(new URL("./stagehand-worker.ts", import.meta.url));
export function runModel(
  runner: "browser-use" | "stagehand",
  request: AgentRequest,
): Promise<AgentReply> {
  if (runner === "stagehand")
    return runSubprocess(
      process.execPath,
      ["--import", import.meta.resolve("tsx"), stagehandWorker],
      request,
    );
  return runSubprocess(
    "uv",
    ["run", "--no-sync", "--project", pythonProject, "python", `${pythonProject}runner.py`],
    request,
  );
}
