// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import Browserbase from "@browserbasehq/sdk";
import { chromium } from "playwright-core";

const sdk = new Browserbase({ maxRetries: 0 });
let session;
let browser;
let step = "create";

try {
  session = await sdk.sessions.create({ keepAlive: true });
  assert.equal(session.status, "RUNNING");
  console.log("SDK create:", session.status);

  step = "retrieve";
  const retrieved = await sdk.sessions.retrieve(session.id);
  assert.equal(retrieved.id, session.id);
  assert.equal(retrieved.connectUrl, session.connectUrl);
  console.log("SDK retrieve:", retrieved.status);

  step = "debug";
  const debug = await sdk.sessions.debug(session.id);
  assert.equal(debug.wsUrl, session.connectUrl);
  assert.ok(debug.pages.length > 0);
  console.log("SDK debug:", debug.pages.length, "page(s)");

  step = "connectOverCDP";
  browser = await chromium.connectOverCDP(session.connectUrl);
  step = "navigate";
  const [context] = browser.contexts();
  const page = await context.newPage();
  await page.goto("https://example.com", { waitUntil: "domcontentloaded" });
  const title = await page.title();
  assert.equal(title, "Example Domain");
  console.log("Playwright https://example.com:", title);
} catch (error) {
  // SDK and WebSocket errors can contain connect credentials. Report only the
  // stage and the status/network code needed to locate a failing check.
  console.error("Smoke check failed at", step, error.status ?? error.message?.match(/net::ERR_[A-Z_]+/)?.[0] ?? error.name);
  process.exitCode = 1;
} finally {
  if (browser) await browser.close();
  if (session) {
    const released = await sdk.sessions.update(session.id, { status: "REQUEST_RELEASE" });
    assert.equal(released.status, "COMPLETED");
    console.log("SDK release:", released.status);
  }
}
