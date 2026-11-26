// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import assert from "node:assert/strict";
import { chromium } from "playwright-core";
import puppeteer from "puppeteer-core";

const endpoint = process.env.TEST_CDP_URL;
const fixture = process.env.TEST_PAGE_URL;

function checkPNG(name, png, title) {
  const width = png.readUInt32BE(16);
  const height = png.readUInt32BE(20);
  assert.equal(title, "OpenBase fixture");
  assert.ok(width >= 1280 && height >= 3800);
  assert.ok(png.length > 10 * 1024 * 1024);
  console.log(`${name}: title="${title}", ${width}x${height}, ${png.length} PNG bytes`);
}

try {
  const pw = await chromium.connectOverCDP(endpoint);
  try {
    const page = await pw.contexts()[0].newPage();
    await page.goto(fixture);
    checkPNG("Playwright", await page.screenshot({ fullPage: true }), await page.title());
    await page.close();
  } finally {
    await pw.close();
  }
  const pp = await puppeteer.connect({ browserWSEndpoint: endpoint, defaultViewport: null });
  try {
    const page = await pp.newPage();
    await page.goto(fixture);
    checkPNG("Puppeteer", Buffer.from(await page.screenshot({ fullPage: true })), await page.title());
    await page.close();
  } finally {
    await pp.disconnect();
  }
} catch (error) {
  // Client diagnostics can echo the complete connect URL.
  console.error(String(error.message).replaceAll(endpoint, "[connect URL]").replace(/(signingKey|apiKey)=[^\s&]+/g, "$1=[redacted]"));
  process.exitCode = 1;
}
