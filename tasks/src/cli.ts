// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { appendFile, mkdir } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { fixtureEnv, fixtureTasks } from "./fixture-tasks.js";
import { isPricedModel, pricing } from "./pricing.js";
import { providerConfig } from "./provider.js";
import { readResults, report } from "./report.js";
import { providerSchema, resultSchema, runnerSchema } from "./result.js";
import { missingRequirements, runTask, schedule } from "./run.js";
import { tasks as publicTasks } from "./tasks.js";

const help = `Usage
  bunx tsx src/cli.ts run --provider <openbase|browserbase|local> --runner <oracle|stagehand|browser-use>
    [--task <id>...] [--runs N] [--concurrency N] [--budget-usd X] [--model <provider/model>]
  bunx tsx src/cli.ts report <results.jsonl>...`;

function positive(value: string, flag: string, integral = true): number {
  const number = Number(value);
  if (
    !/^\d+(?:\.\d+)?$/.test(value) ||
    !Number.isFinite(number) ||
    number <= 0 ||
    (integral && !Number.isSafeInteger(number))
  ) {
    throw new Error(`${flag} must be a positive ${integral ? "integer" : "number"}`);
  }
  return number;
}

async function main([command, ...args]: string[]) {
  if (!command || command === "--help" || command === "-h") {
    console.log(help);
    return;
  }
  if (command === "report") {
    if (!args.length) throw new Error("Give report at least one JSONL file");
    console.log(report(await readResults(args)));
    return;
  }
  if (command !== "run") throw new Error("Expected run or report");

  const { values } = parseArgs({
    args,
    options: {
      help: { type: "boolean", short: "h" },
      provider: { type: "string" },
      runner: { type: "string" },
      task: { type: "string", multiple: true },
      runs: { type: "string", default: "1" },
      concurrency: { type: "string", default: "1" },
      "budget-usd": { type: "string" },
      model: { type: "string" },
    },
  });
  if (values.help) {
    console.log(help);
    return;
  }
  const providerName = providerSchema.safeParse(values.provider);
  const runnerName = runnerSchema.safeParse(values.runner);
  if (!providerName.success || !runnerName.success)
    throw new Error("Give run a supported --provider and --runner");
  const name = providerName.data;
  const runner = runnerName.data;
  const model = values.model;
  const budget = values["budget-usd"];
  if (runner === "oracle" && (model !== undefined || budget !== undefined))
    throw new Error("Oracle runs accept neither --model nor --budget-usd");
  if (runner !== "oracle" && (!model || !budget || !isPricedModel(model))) {
    throw new Error(
      `Model runners require --budget-usd and a priced --model (${Object.keys(pricing).join(", ")})`,
    );
  }

  const fixture = fixtureEnv();
  const tasks = [...publicTasks, ...(fixture ? fixtureTasks(fixture) : [])];
  if (!fixture) console.log("Fixture tasks skipped: set TASKS_FIXTURE_URL to include them");
  const selected = new Set(values.task ?? tasks.map((task) => task.id));
  for (const selection of selected) {
    if (!tasks.some((task) => task.id === selection)) throw new Error(`Unknown task: ${selection}`);
  }
  const concurrency = positive(values.concurrency, "--concurrency");
  const runs = positive(values.runs, "--runs");
  const limit = budget ? positive(budget, "--budget-usd", false) : Number.POSITIVE_INFINITY;
  const provider = providerConfig(name, runner);
  const eligible = tasks.filter((task) => {
    if (!selected.has(task.id)) return false;
    const missing = missingRequirements(task.requires, provider.requirements);
    if (!missing.length) return true;
    console.log(`SKIP ${task.id} (${name} requires support for ${missing.join(", ")})`);
    return false;
  });
  if (!eligible.length) return;

  const jobs = Array.from({ length: runs }, () => eligible).flat();
  const directory = fileURLToPath(
    new URL(`../.results/${new Date().toISOString().slice(0, 10)}/`, import.meta.url),
  );
  await mkdir(directory, { recursive: true });
  const path = join(directory, `${name}-${runner}.jsonl`);
  let failures = 0;
  let unknownUsage = false;
  const completed = await schedule(jobs, concurrency, limit, async (task) => {
    const config =
      runner === "oracle"
        ? ({ runner, model: null } as const)
        : { runner, model: model as keyof typeof pricing };
    const row = resultSchema.parse(
      await runTask(task, { ...config, provider, providerName: name }),
    );
    await appendFile(path, `${JSON.stringify(row)}\n`);
    if (!row.pass) failures++;
    if (row.costUsd === null) unknownUsage = true;
    console.log(
      `${row.pass ? "PASS" : "FAIL"} ${row.taskId} (${row.durationMs} ms)${row.failureCategory ? ` [${row.failureCategory}]` : ""} ${row.detail}`,
    );
    return row.costUsd;
  });
  if (completed < jobs.length)
    console.log(
      `Stopped scheduling after ${completed}/${jobs.length} runs (${unknownUsage ? "model usage unavailable" : "budget reached"})`,
    );
  console.log(`Results written to ${path}`);
  process.exitCode = failures ? 1 : 0;
}

try {
  await main(process.argv.slice(2));
} catch (error) {
  console.error(error instanceof Error ? error.message : "Task command failed");
  process.exitCode = 1;
}
