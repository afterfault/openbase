// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { performance } from "node:perf_hooks";
import { setTimeout as delay } from "node:timers/promises";
import { type Browser, chromium, type Page } from "playwright-core";
import WebSocket from "ws";
import { check, type Fixture, TestFailure } from "../src/fixture";

export const example = "https://example.com/";
export const pageTitle = "Example Domain";
// The clients use a bounded connection and navigation budget, independent of the session timeout.
export const browserTimeout = 15_000;

export async function poll<T>(
  read: (signal: AbortSignal) => Promise<T>,
  accept: (value: T) => boolean,
  timeout: number,
  message: string,
  interval = 1_000,
) {
  const deadline = performance.now() + timeout;
  const signal = AbortSignal.timeout(timeout);
  try {
    while (performance.now() < deadline) {
      const value = await read(signal);
      if (accept(value)) return value;
      await delay(
        Math.max(0, Math.min(interval, deadline - performance.now())),
        undefined,
        { signal },
      );
    }
  } catch (error) {
    if (!signal.aborted) throw error;
  }
  throw new TestFailure(message);
}

export async function withPlaywright<T>(
  fixture: Fixture,
  url: string,
  use: (page: Page, browser: Browser) => Promise<T>,
): Promise<T> {
  check(/^wss?:\/\//.test(url), "Expected a WebSocket CDP URL");
  const browser = await chromium
    .connectOverCDP(url, { timeout: browserTimeout })
    .catch(() => {
      throw new TestFailure("Playwright could not connect over CDP");
    });
  fixture.upgrade(101, false);
  try {
    const page = browser.contexts()[0]?.pages()[0];
    check(page, "Default browser page is missing");
    page.setDefaultTimeout(browserTimeout);
    return await use(page, browser);
  } finally {
    await browser.close();
  }
}

export async function navigate(page: Page) {
  await page
    .goto(example, { waitUntil: "domcontentloaded", timeout: browserTimeout })
    .catch(() => {
      throw new TestFailure("Playwright could not navigate to example.com");
    });
  check(
    (await page.title()) === pageTitle,
    "Expected the Example Domain title",
  );
}

export function legacyUrl(
  fixture: Fixture,
  connectUrl: string,
  id: string,
  key: string,
) {
  const url =
    fixture.config.target === "browserbase"
      ? new URL("wss://connect.browserbase.com/")
      : new URL(connectUrl);
  // Never send an API key to a host supplied by the API response.
  check(
    fixture.config.target === "browserbase" ||
      url.host === fixture.config.base.host,
    "Local legacy CDP host does not match the API host",
  );
  check(
    url.protocol === "ws:" || url.protocol === "wss:",
    "Legacy endpoint is not a WebSocket URL",
  );
  url.username = "";
  url.password = "";
  url.hash = "";
  url.search = new URLSearchParams({ apiKey: key, sessionId: id }).toString();
  return url;
}

export async function probeUpgrade(
  fixture: Fixture,
  url: string | URL,
  legacy: boolean,
) {
  return await new Promise<number>((resolve, reject) => {
    const ws = new WebSocket(url, {
      handshakeTimeout: browserTimeout,
      followRedirects: false,
    });
    ws.on("error", () =>
      reject(new TestFailure("CDP upgrade did not return an HTTP response")),
    );
    ws.once("open", () => {
      fixture.upgrade(101, legacy);
      ws.close();
      // Wait for the connection to be closed before releasing its session.
      ws.once("close", () => resolve(101));
      const timeout = setTimeout(() => ws.terminate(), 1_000);
      ws.once("close", () => clearTimeout(timeout));
    });
    ws.once("unexpected-response", (_request, response) => {
      const status = response.statusCode ?? 0;
      const chunks: Buffer[] = [];
      const timeout = setTimeout(
        () => response.destroy(new Error("CDP response timed out")),
        browserTimeout,
      );
      response.on("data", (chunk: Buffer) => chunks.push(chunk));
      response.once("error", () =>
        reject(new TestFailure("Could not read CDP rejection response")),
      );
      response.once("close", () => clearTimeout(timeout));
      response.once("end", () => {
        const text = Buffer.concat(chunks).toString();
        let body: unknown = text || undefined;
        if (
          text &&
          response.headers["content-type"]?.startsWith("application/json")
        ) {
          try {
            body = JSON.parse(text);
          } catch {
            /* preserve its string type */
          }
        }
        fixture.upgrade(status, legacy, body);
        ws.terminate();
        resolve(status);
      });
    });
  });
}

// Puppeteer's protocol timeout starts after the connection opens. Supply a
// transport so the HTTP upgrade also has a deadline and can be observed.
export async function puppeteerTransport(fixture: Fixture, url: string) {
  check(/^wss?:\/\//.test(url), "Expected a WebSocket CDP URL");
  return await new Promise<import("puppeteer-core").ConnectionTransport>(
    (resolve, reject) => {
      const socket = new WebSocket(url, {
        handshakeTimeout: browserTimeout,
        followRedirects: false,
      });
      const transport: import("puppeteer-core").ConnectionTransport = {
        send: (message) => socket.send(message),
        close: () => socket.close(),
      };
      socket.on("message", (data) => transport.onmessage?.(data.toString()));
      socket.once("close", () => transport.onclose?.());
      socket.on("error", () =>
        reject(new TestFailure("Puppeteer WebSocket handshake failed")),
      );
      socket.once("open", () => {
        fixture.upgrade(101, false);
        resolve(transport);
      });
    },
  );
}
