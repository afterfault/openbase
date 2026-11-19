import type { Browser, Page } from "playwright";
import { classify, RunError, type RunStep } from "./failure.js";
import { costUsd, type PricedModel } from "./pricing.js";
import { attachUpload, defaultContext, type Attempt, type Lease, type Provider } from "./provider.js";
import { addUsage, type Failure, type ProviderName, type Result, type RunnerName, type Usage, zeroUsage } from "./result.js";
import { runModel } from "./runners/protocol.js";
import type { Requirement, Task } from "./task.js";

export function missingRequirements(required: readonly Requirement[], supported: ReadonlySet<Requirement>): Requirement[] {
  return required.filter((feature) => !supported.has(feature));
}

export async function schedule<T>(
  jobs: readonly T[], concurrency: number, budget: number, execute: (job: T) => Promise<number | null>,
): Promise<number> {
  let next = 0;
  let spent = 0;
  let stopped = false;
  // Token rates are quoted in USD per million with at most three decimal places.
  const budgetNano = Math.ceil(budget * 1e9);
  const workers = Array.from({ length: Math.min(concurrency, jobs.length) }, async () => {
    while (next < jobs.length && spent < budgetNano && !stopped) {
      const job = jobs[next++]!;
      try {
        const cost = await execute(job);
        if (cost === null) stopped = true;
        else spent += Math.round(cost * 1e9);
      } catch (error) {
        stopped = true;
        throw error;
      }
    }
  });
  const outcomes = await Promise.allSettled(workers);
  const rejected = outcomes.find((result) => result.status === "rejected");
  if (rejected) throw rejected.reason;
  return next;
}

type RunConfig = { providerName: ProviderName; provider: Provider } & (
  { runner: "oracle"; model: null } | { runner: "stagehand" | "browser-use"; model: PricedModel }
);

const details: Record<Failure, string> = {
  agent_error: "Agent execution failed",
  blocked: "The site denied access",
  captcha: "A CAPTCHA blocked the task",
  grader_mismatch: "The grader could not verify the requested outcome",
  infra_error: "Browser session or provider operation failed",
  site_changed: "The public site or grading source no longer behaved as expected",
  timeout: "Agent execution timed out",
};

async function siteChallenge(page: Page): Promise<RunError | undefined> {
  const title = await page.title();
  if (/captcha|verify (?:that )?you (?:are|’re) human|just a moment/i.test(title) ||
      await page.locator('iframe[src*="recaptcha"][title*="challenge"], iframe[src*="hcaptcha"][title*="challenge"]').first().isVisible()) {
    return new RunError("captcha", details.captcha);
  }
  if (/^(?:403|access denied|request blocked|forbidden)\b/i.test(title)) {
    return new RunError("blocked", details.blocked);
  }
}

export async function runTask(task: Task, config: RunConfig): Promise<Result> {
  const start = performance.now();
  const { provider, providerName, runner, model } = config;
  let attempt: Attempt | undefined;
  let lease: Lease | undefined;
  let driver: Browser | undefined;
  let grader: Browser | undefined;
  let sessionId: string | null = null;
  let usage: Usage | null = zeroUsage;
  let failureCategory: Failure | null = null;
  let detail = "";
  let step: RunStep = "infra";
  let operation = "Create browser session";
  let answer = "";
  let runnerFailure: Failure | null = null;

  try {
    attempt = await provider.attempt(task.requires);
    lease = await attempt.open();
    sessionId = lease.id;

    for (const [index, current] of task.stages.entries()) {
      operation = `Attach to session for stage ${index + 1}`;
      step = "infra";
      driver = await lease.connect();
      const context = defaultContext(driver);
      const page = context.pages().at(-1) ?? await context.newPage();
      page.setDefaultTimeout(12_000);
      page.setDefaultNavigationTimeout(25_000);
      if (task.requires.includes("downloads")) lease.captureDownloads(page);
      await current.prepare?.(page);

      step = "execute";
      operation = `Open the public site for stage ${index + 1}`;
      if (current.startUrl) {
        const response = await page.goto(current.startUrl, { waitUntil: "domcontentloaded" });
        const challenge = await siteChallenge(page);
        if (challenge) throw challenge;
        const status = response?.status();
        if (status && status >= 400) {
          const category = status === 401 || status === 403 || status === 429 ? "blocked" : "site_changed";
          throw new RunError(category, `Public site returned HTTP ${status}`);
        }
      }

      operation = `Run stage ${index + 1}`;
      if (config.runner === "oracle") {
        const activeLease = lease;
        answer = (await current.oracle({
          stagePage: page,
          attachUpload: () => attachUpload(page, activeLease.uploadPath, Boolean(activeLease.remote)),
        })) ?? "";
      } else {
        const startingUrl = page.url();
        const previousUsage: Usage | null = usage;
        usage = null;
        const reply = await runModel(config.runner, {
          goal: current.goal, start_url: startingUrl, model: config.model,
          cdp_url: lease.cdpUrl, session_id: lease.id, upload_path: lease.uploadPath,
          ...(config.runner === "stagehand" && { remote: lease.remote }),
        });
        usage = previousUsage && reply.usage ? addUsage(previousUsage, reply.usage) : null;
        answer = reply.answer;
        runnerFailure = reply.failure;
        if (runnerFailure === "infra_error" || usage === null) {
          const category = runnerFailure ?? "agent_error";
          throw new RunError(category, details[category]);
        }
      }

      const activePage = context.pages().at(-1) ?? page;
      const challenge = await siteChallenge(activePage);
      if (challenge) throw challenge;

      operation = `Verify stage ${index + 1} before changing connections`;
      step = "grade";
      if (current.checkpoint && !await current.checkpoint(activePage)) {
        throw new RunError(runnerFailure ?? "grader_mismatch", "Stage did not reach its required browser checkpoint");
      }

      if (current.next) {
        step = "infra";
        operation = current.next === "restore" ? "Open a second session with the saved profile" : "Disconnect all task clients";
        await driver.close();
        driver = undefined;
        if (current.next === "restore") {
          await lease.release();
          lease = undefined;
          lease = await attempt.open();
          sessionId = lease.id;
        } else {
          await lease.detachOwner();
        }
      }
    }

    operation = "Attach a fresh CDP grader";
    step = "infra";
    grader = await lease.connect(true);
    const pages = defaultContext(grader).pages();
    for (const page of pages) page.setDefaultTimeout(5_000);
    step = "grade";
    operation = "Grade the final browser state";
    const grade = await task.grade({ pages, answer, download: lease.download });
    if (grade instanceof RunError) {
      if (runnerFailure && grade.category === "grader_mismatch") throw new RunError(runnerFailure, `${details[runnerFailure]}. ${grade.message}`);
      throw grade;
    }
    detail = grade;
  } catch (error) {
    if (runner === "oracle" && providerName === "local" && process.env.OPENBASE_TASK_DEBUG_ORACLE === "1") {
      console.error(task.id, operation, error);
    }
    failureCategory = classify(error, runner, step);
    detail = error instanceof RunError ? error.message : `${operation}. ${details[failureCategory]}`;
  } finally {
    for (const resource of [grader, driver, lease, attempt]) {
      try {
        if (resource && "release" in resource) await resource.release();
        else if (resource) await resource.close();
      } catch {
        detail = `${detail ? `${detail}. ` : ""}Provider resource cleanup failed`;
        failureCategory = "infra_error";
      }
    }
  }

  return {
    taskId: task.id, provider: providerName, runner, model, pass: failureCategory === null,
    detail, failureCategory, durationMs: Math.round(performance.now() - start), sessionId, tokenUsage: usage,
    costUsd: usage === null ? null : model ? costUsd(model, usage) : 0,
  };
}
