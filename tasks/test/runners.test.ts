import { fileURLToPath } from "node:url";
import { MockLanguageModelV4 } from "ai/test";
import { expect, it, vi } from "vitest";
import { type AgentRequest, runSubprocess } from "../src/runners/protocol.js";
import { runStagehandAgent } from "../src/runners/stagehand.js";

const request: AgentRequest = {
  goal: "Read the headline",
  start_url: "https://example.com/",
  cdp_url: "ws://127.0.0.1:9999/devtools/browser/example",
  session_id: "example",
  upload_path: "/tmp/.uploads/report-q3.csv",
  model: "openai/gpt-5.4-mini",
};

it("routes a mocked Stagehand agent thought through its browser tools and bills all model calls", async () => {
  const usage = {
    inputTokens: { total: 10, noCache: 8, cacheRead: 2, cacheWrite: 0 },
    outputTokens: { total: 3, text: 2, reasoning: 1 },
  };
  const model = new MockLanguageModelV4({
    doGenerate: [
      {
        content: [{ type: "tool-call", toolCallId: "read", toolName: "snapshot", input: "{}" }],
        finishReason: { unified: "tool-calls", raw: undefined },
        usage,
        warnings: [],
      },
      {
        content: [{ type: "text", text: "Example Domain" }],
        finishReason: { unified: "stop", raw: undefined },
        usage,
        warnings: [],
      },
    ],
  });
  const stagehand = {
    act: vi.fn(),
    extract: vi.fn(),
    metrics: vi.fn().mockResolvedValue({
      totalPromptTokens: 7,
      totalCompletionTokens: 5,
      totalCachedInputTokens: 1,
      totalReasoningTokens: 2,
    }),
  };
  const snapshot = vi.fn().mockResolvedValue("heading: Example Domain");
  const result = await runStagehandAgent(
    stagehand,
    { snapshot, scroll: vi.fn() },
    model,
    request.goal,
  );
  expect(snapshot).toHaveBeenCalledOnce();
  expect(model.doGenerateCalls).toHaveLength(2);
  expect(model.doGenerateCalls[1]?.prompt).toEqual(
    expect.arrayContaining([
      expect.objectContaining({
        role: "tool",
        content: expect.arrayContaining([expect.objectContaining({ toolCallId: "read" })]),
      }),
    ]),
  );
  expect(result).toEqual({
    answer: "Example Domain",
    failure: null,
    usage: {
      inputTokens: 27,
      outputTokens: 11,
      cachedInputTokens: 5,
      cacheWriteTokens: 0,
      reasoningTokens: 4,
    },
  });
});

it("passes the task spec to the browser-use adapter and parses its usage and output", async () => {
  const root = fileURLToPath(new URL("../browser_use/", import.meta.url));
  const fixture = fileURLToPath(new URL("./fixtures/browser-use-double.py", import.meta.url));
  const reply = await runSubprocess(
    "uv",
    ["run", "--no-sync", "--project", root, "python", fixture],
    request,
  );
  expect(reply).toEqual({
    answer: "Example Domain",
    failure: null,
    usage: {
      inputTokens: 50,
      outputTokens: 8,
      cachedInputTokens: 5,
      cacheWriteTokens: 3,
      reasoningTokens: 2,
    },
  });
});

it("rejects a runner that writes invalid JSON", async () => {
  await expect(
    runSubprocess(process.execPath, ["-e", "console.log('not JSON')"], request),
  ).rejects.toMatchObject({ category: "agent_error" });
});
