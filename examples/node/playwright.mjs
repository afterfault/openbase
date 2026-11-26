// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Playwright connectOverCDP on OpenBase. Standard Browserbase code with one
// change: baseURL points at your OpenBase server.
//
//   eval "$(openbase up | grep '^  export')"
//   bun install && node playwright.mjs
//
// Run it with Node: Playwright's connectOverCDP does not connect under Bun 1.3.
import Browserbase from "@browserbasehq/sdk";
import { chromium } from "playwright-core";

const url = process.env.EXAMPLE_URL ?? "https://example.com";
// The only OpenBase-specific line is baseURL.
const bb = new Browserbase({
  apiKey: process.env.BROWSERBASE_API_KEY,
  baseURL: process.env.BROWSERBASE_BASE_URL ?? "http://localhost:8080",
});

const session = await bb.sessions.create();
try {
  const browser = await chromium.connectOverCDP(session.connectUrl);
  const context = browser.contexts()[0];
  const page = context.pages()[0] ?? (await context.newPage());
  await page.goto(url);
  console.log(`The page title is ${JSON.stringify(await page.title())}.`);
  await browser.close();
} finally {
  await bb.sessions.update(session.id, { status: "REQUEST_RELEASE" });
}
