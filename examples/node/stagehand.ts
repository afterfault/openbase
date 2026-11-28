// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Stagehand on OpenBase. Standard Stagehand code with one change: baseUrl
// points at your OpenBase server. No model is configured here, so the example
// makes no model calls; add one to Stagehand.create to use act/extract/agent.
//
//   eval "$(openbase up | grep '^  export')"
//   bun install && bun stagehand.ts
import { browserbase, Stagehand } from "@browserbasehq/stagehand";

const url = process.env.EXAMPLE_URL ?? "https://example.com";
const browser = await browserbase.launch({
  apiKey: process.env.BROWSERBASE_API_KEY ?? "",
  // The only OpenBase-specific line is baseUrl.
  baseUrl: process.env.BROWSERBASE_BASE_URL ?? "http://localhost:8080",
});
try {
  await Stagehand.create({ browser });
  const [page] = await browser.context.pages();
  await page.goto(url);
  console.log(`The page title is ${JSON.stringify(await page.title())}.`);
} finally {
  await browser.close();
}
