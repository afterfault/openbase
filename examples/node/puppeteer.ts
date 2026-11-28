// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

// Puppeteer on OpenBase. Standard Browserbase code with one change: baseURL
// points at your OpenBase server.
//
//   eval "$(openbase up | grep '^  export')"
//   bun install && bun puppeteer.ts
import Browserbase from "@browserbasehq/sdk";
import puppeteer from "puppeteer-core";

const url = process.env.EXAMPLE_URL ?? "https://example.com";
// The only OpenBase-specific line is baseURL.
const bb = new Browserbase({
  apiKey: process.env.BROWSERBASE_API_KEY,
  baseURL: process.env.BROWSERBASE_BASE_URL ?? "http://localhost:8080",
});

const session = await bb.sessions.create();
try {
  const browser = await puppeteer.connect({ browserWSEndpoint: session.connectUrl, defaultViewport: null });
  const [page = await browser.newPage()] = await browser.pages();
  await page.goto(url);
  console.log(`The page title is ${JSON.stringify(await page.title())}.`);
  await browser.disconnect();
} finally {
  await bb.sessions.update(session.id, { status: "REQUEST_RELEASE" });
}
