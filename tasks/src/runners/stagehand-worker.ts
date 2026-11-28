// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { setTimeout as delay } from "node:timers/promises";
import { createAnthropic } from "@ai-sdk/anthropic";
import { createGoogleGenerativeAI } from "@ai-sdk/google";
import { createOpenAI } from "@ai-sdk/openai";
import { browserbase, localBrowser, Stagehand } from "@browserbasehq/stagehand";
import { chromium } from "playwright";
import { classify, RunError } from "../failure.js";
import { attachUpload, defaultContext } from "../provider.js";
import { zeroUsage } from "../result.js";
import type { AgentReply, AgentRequest } from "./protocol.js";
import { runStagehandAgent } from "./stagehand.js";

async function execute(request: AgentRequest): Promise<AgentReply> {
  const [provider, name] = request.model.split("/", 2);
  const keys = {
    openai: () => process.env.OPENAI_API_KEY,
    anthropic: () => process.env.ANTHROPIC_API_KEY,
    google: () => process.env.GOOGLE_API_KEY ?? process.env.GEMINI_API_KEY,
  };
  if (provider !== "openai" && provider !== "anthropic" && provider !== "google") {
    return { answer: "", usage: zeroUsage, failure: "agent_error" };
  }
  const apiKey = keys[provider]();
  if (!apiKey || !name) return { answer: "", usage: zeroUsage, failure: "agent_error" };
  const model =
    provider === "openai"
      ? createOpenAI({ apiKey })(name)
      : provider === "anthropic"
        ? createAnthropic({ apiKey })(name)
        : createGoogleGenerativeAI({ apiKey })(name);

  const browser = await (request.remote
    ? browserbase.connect({
        ...request.remote,
        sessionId: request.session_id,
        clientOptions: { timeout: 20_000, maxRetries: 0 },
      })
    : localBrowser.connect({ cdpUrl: request.cdp_url })
  ).catch(() => {
    throw new RunError("infra_error", "Stagehand could not attach to the browser session");
  });
  try {
    const stagehand = await Stagehand.create({
      browser,
      model: { modelName: request.model, apiKey },
      logging: { level: "off" },
      cache: false,
    }).catch(() => {
      throw new RunError("infra_error", "Stagehand extension initialization failed");
    });
    const page = async () => {
      const active = (await browser.context.activePage()) ?? (await browser.context.pages())[0];
      if (!active) throw new RunError("infra_error", "The browser session has no active page");
      return active;
    };
    const attach = async () => {
      const connection = await chromium.connectOverCDP(request.cdp_url, {
        noDefaults: true,
        timeout: 15_000,
      });
      try {
        const target = defaultContext(connection).pages().at(-1);
        if (!target) throw new RunError("infra_error", "Upload page is missing");
        await attachUpload(target, request.upload_path, Boolean(request.remote));
      } finally {
        await connection.close();
      }
    };
    const result = await runStagehandAgent(
      stagehand,
      {
        snapshot: async () =>
          (await (await page()).snapshot({ includeIframes: true })).formattedTree,
        scroll: async (direction) =>
          (await page()).scroll(500, 450, 0, direction === "down" ? 720 : -720),
        ...(request.upload_path && { attach }),
      },
      model,
      request.goal,
    );
    return browser.connected ? result : { ...result, failure: "infra_error" };
  } finally {
    // Disconnecting can wait on a hung call; the reply matters more.
    await Promise.race([browser.disconnect().catch(() => {}), delay(5_000)]);
  }
}

const chunks: Buffer[] = [];
for await (const chunk of process.stdin) chunks.push(chunk);
let result: AgentReply;
try {
  result = await execute(JSON.parse(Buffer.concat(chunks).toString("utf8")));
} catch (error) {
  result = { answer: "", usage: null, failure: classify(error, "stagehand", "execute") };
}
// Exit once the reply is flushed: a hung tool call would otherwise keep the
// process alive until the parent's deadline kills it and the reply is lost.
process.stdout.write(JSON.stringify(result), () => process.exit(0));
