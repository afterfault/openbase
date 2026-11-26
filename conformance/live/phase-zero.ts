// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { randomUUID } from "node:crypto";
import { performance } from "node:perf_hooks";
import { toFile } from "@browserbasehq/sdk";
import { strToU8, zipSync } from "fflate";
import type { ConformanceCase } from "../src/cases";
import { cover } from "../src/coverage-matrix";
import {
  check,
  debug,
  extensionCreate,
  extensionDelete,
  extensionGet,
  type Fixture,
  logs,
  projectGet,
  projectList,
  sessionCreate,
  sessionGet,
  sessionList,
  sessionRelease,
  TestFailure,
} from "../src/fixture";
import {
  browserTimeout,
  example,
  legacyUrl,
  navigate,
  pageTitle,
  poll,
  probeUpgrade,
  puppeteerTransport,
  withPlaywright,
} from "./browser";
import { pythonSmoke } from "./python";

const sessions = cover(sessionCreate, sessionRelease);
const projectCases = cover(projectList, projectGet);
const extensions = cover(extensionCreate, extensionDelete);
const ordinary = (
  name: string,
  operations: readonly string[],
  run: ConformanceCase["run"],
  options: Omit<
    Partial<ConformanceCase>,
    "name" | "phase" | "operations" | "run"
  > = {},
): ConformanceCase => ({ name, phase: 0, operations, run, ...options });

async function projectPair(fixture: Fixture) {
  const primary = await fixture.api.projects.list();
  const other = await fixture.request<typeof primary>(projectList, 200, {
    key: "second",
  });
  check(
    primary.length > 0 && other.length > 0,
    "Both configured keys must expose a project",
  );
  const a = primary.find(
    (project) => !other.some(({ id }) => id === project.id),
  );
  const b = other.find(
    (project) => !primary.some(({ id }) => id === project.id),
  );
  check(a && b, "Configured keys must expose distinct projects");
  return { a, b };
}

async function uploadExtension(fixture: Fixture) {
  const manifest = JSON.stringify({
    manifest_version: 3,
    name: "OpenBase Conformance",
    version: "1.0.0",
    content_scripts: [
      { matches: ["https://example.com/*"], js: ["content.js"] },
    ],
  });
  const archive = zipSync({
    "manifest.json": strToU8(manifest),
    "content.js": strToU8(
      'document.documentElement.dataset.openbaseConformance = "ran"',
    ),
  });
  return fixture.api.extensions.create({
    file: await toFile(Buffer.from(archive), "conformance.zip", {
      type: "application/zip",
    }),
  });
}

export const phaseZero: ConformanceCase[] = [
  ordinary(
    "X-BB-API-Key authenticates and the project is retrievable",
    projectCases,
    async ({ api }) => {
      const projects = await api.projects.list();
      check(
        projects.length > 0,
        "Authenticated key returned an empty project list",
      );
      const project = await api.projects.retrieve(projects[0].id);
      check(
        project.id === projects[0].id,
        "Retrieved project does not match the listed project",
      );
    },
  ),
  ordinary(
    "Authorization: Bearer authenticates (OpenBase only)",
    cover(projectList),
    async (f) => {
      await f.request(projectList, 200, { key: "bearer" });
    },
    { openbaseOnly: true },
  ),
  ordinary(
    "Missing and wrong API keys return 401",
    cover(projectList),
    async (f) => {
      await f.request(projectList, 401, { key: "none" });
      await f.request(projectList, 401, { key: "wrong" });
    },
  ),
  ordinary(
    "Foreign projectId returns 401 on create and 404 on project retrieve (hosted codes unverified)",
    cover(projectList, projectGet, ...sessions),
    async (f) => {
      const { b } = await projectPair(f);
      await f.request(projectGet, 404, { id: b.id });
      await f.request(sessionCreate, 401, {
        body: { projectId: b.id, timeout: 60 },
      });
    },
    { secondProject: true },
  ),
  ordinary(
    "Default session, retrieve, unfiltered and status-filtered lists, idempotent release",
    cover(...sessions, sessionGet, sessionList, projectGet),
    async (f) => {
      const session = await f.api.sessions.create();
      const project = await f.api.projects.retrieve(session.projectId);
      check(session.status === "RUNNING", "New session was not RUNNING");
      check(
        session.keepAlive === false,
        "New session did not default to keepAlive false",
      );
      check(
        session.region === "us-west-2",
        "New session did not default to us-west-2",
      );
      check(
        Date.parse(session.expiresAt) - Date.parse(session.startedAt) ===
          project.defaultTimeout * 1_000,
        "Default expiry differs from project defaultTimeout",
      );
      const retrieved = await f.api.sessions.retrieve(session.id);
      check(
        retrieved.id === session.id && retrieved.status === "RUNNING",
        "Retrieved session does not match the live session",
      );
      const all = await f.api.sessions.list();
      check(
        all.some(({ id }) => id === session.id),
        "Unfiltered list omitted the session",
      );
      const running = await f.api.sessions.list({ status: "RUNNING" });
      check(
        running.some(({ id }) => id === session.id) &&
          running.every(({ status }) => status === "RUNNING"),
        "RUNNING filter omitted the session or returned another status",
      );
      const completed = await f.api.sessions.list({ status: "COMPLETED" });
      check(
        !completed.some(({ id }) => id === session.id) &&
          completed.every(({ status }) => status === "COMPLETED"),
        "COMPLETED filter returned a running session",
      );
      const released = await f.api.sessions.update(session.id, {
        status: "REQUEST_RELEASE",
      });
      check(
        released.status === "COMPLETED" && released.endedAt,
        "Release did not return COMPLETED with endedAt",
      );
      const repeated = await f.api.sessions.update(session.id, {
        status: "REQUEST_RELEASE",
      });
      // The reference does not specify a second release. OpenBase defines this as idempotent.
      check(
        repeated.id === session.id &&
          repeated.status === "COMPLETED" &&
          repeated.endedAt === released.endedAt,
        "Repeated release changed the terminal state or end timestamp",
      );
    },
  ),
  ordinary(
    "Custom timeout, metadata, keepAlive and viewport take effect",
    sessions,
    async (f) => {
      const viewport = { width: 1000, height: 700 };
      const session = await f.api.sessions.create({
        api_timeout: 90,
        keepAlive: true,
        userMetadata: { source: "conformance", nested: { ok: true } },
        browserSettings: { viewport },
      });
      check(
        session.keepAlive &&
          Date.parse(session.expiresAt) - Date.parse(session.startedAt) ===
            90_000,
        "Custom keepAlive or timeout did not take effect",
      );
      check(
        session.userMetadata?.source === "conformance" &&
          (session.userMetadata?.nested as { ok?: boolean } | undefined)?.ok ===
            true,
        "Custom metadata was not returned",
      );
      await withPlaywright(f, session.connectUrl, async (page) => {
        const dimensions = await page.evaluate(() => ({
          width: window.innerWidth,
          height: window.innerHeight,
        }));
        check(
          dimensions.width === viewport.width &&
            dimensions.height === viewport.height,
          "Browser viewport does not match requested dimensions",
        );
      });
    },
  ),
  ...[
    ["timeout=59", { timeout: 59 }],
    ["timeout=21601", { timeout: 21601 }],
    ["unknown region", { timeout: 60, region: "unknown-conformance-region" }],
    // A negative dimension is invalid in Chromium. Browserbase's schema only declares integer.
    [
      "negative viewport",
      {
        timeout: 60,
        browserSettings: { viewport: { width: -1, height: 700 } },
      },
    ],
  ].map(([label, body]) =>
    ordinary(`Create rejects ${label} with 400`, sessions, async (f) => {
      await f.request(sessionCreate, 400, { body });
    }),
  ),
  ordinary("Unknown session returns 404", cover(sessionGet), async (f) => {
    await f.request(sessionGet, 404, { id: randomUUID() });
  }),
  ordinary(
    "Playwright navigates and debug plus CDP logs describe the navigation",
    cover(...sessions, debug, logs),
    async (f) => {
      const session = await f.api.sessions.create({ api_timeout: 60 });
      await withPlaywright(f, session.connectUrl, async (page) => {
        await navigate(page);
        await poll(
          (signal) => f.api.sessions.debug(session.id, { signal }),
          (urls) =>
            /^wss?:\/\//.test(urls.wsUrl) &&
            urls.pages.some(
              ({ url, title }) => url === example && title === pageTitle,
            ),
          5_000,
          "Debug URLs did not report the navigated page and a WebSocket URL",
          500,
        );
        await poll(
          (signal) => f.api.sessions.logs.list(session.id, { signal }),
          (entries) =>
            entries.some(
              (entry) =>
                entry.method === "Page.navigate" &&
                entry.sessionId === session.id &&
                entry.request?.params?.url === example &&
                !!entry.response &&
                typeof entry.request.rawBody === "string" &&
                typeof entry.response.rawBody === "string",
            ),
          10_000,
          "No Page.navigate log contained both request and response halves",
        );
        // Release while connected, so the lifecycle case can separately test disconnect.
        await f.release(session.id);
      });
    },
  ),
  ordinary(
    "Puppeteer navigates and a client disconnect completes a non-keepAlive session",
    cover(...sessions, sessionGet),
    async (f) => {
      const session = await f.api.sessions.create({ api_timeout: 60 });
      const { default: puppeteer } = await import("puppeteer-core");
      const transport = await puppeteerTransport(f, session.connectUrl);
      const browser = await puppeteer
        .connect({
          transport,
          defaultViewport: null,
          protocolTimeout: browserTimeout,
        })
        .catch(() => {
          transport.close();
          throw new TestFailure("Puppeteer could not connect over CDP");
        });
      try {
        const [page] = await browser.pages();
        check(page, "Puppeteer default page is missing");
        await page.goto(example, {
          waitUntil: "domcontentloaded",
          timeout: browserTimeout,
        });
        check(
          (await page.title()) === pageTitle,
          "Expected the Example Domain title",
        );
      } finally {
        await browser.disconnect();
      }
      const start = performance.now();
      try {
        await poll(
          (signal) => f.api.sessions.retrieve(session.id, { signal }),
          ({ status }) => {
            check(
              status === "RUNNING" || status === "COMPLETED",
              "Unexpected state after last client disconnected",
            );
            return status === "COMPLETED";
          },
          30_000,
          "Session did not complete within 30 seconds of disconnect",
        );
      } finally {
        f.timing("disconnectToCompletedMs", start);
      }
    },
    { timeoutMs: 90_000 },
  ),
  ordinary(
    "Legacy CDP WebSocket upgrade authenticates by API key and session ID",
    sessions,
    async (f) => {
      const session = await f.api.sessions.create({ api_timeout: 60 });
      check(f.config.key, "Test API key is missing");
      check(
        (await probeUpgrade(
          f,
          legacyUrl(f, session.connectUrl, session.id, f.config.key),
          true,
        )) === 101,
        "Legacy CDP upgrade was refused",
      );
    },
  ),
  ordinary(
    "Released sessions reject their original signed CDP URL",
    sessions,
    async (f) => {
      const session = await f.api.sessions.create({ api_timeout: 60 });
      check(
        (await f.release(session.id)).status === "COMPLETED",
        "Release did not complete the session",
      );
      const status = await probeUpgrade(f, session.connectUrl, false);
      // The reference does not specify the released-WebSocket rejection code.
      check(
        status >= 400 && status < 500,
        "Released CDP URL did not return a client-side rejection",
      );
    },
  ),
  ordinary(
    "KeepAlive preserves page URL and window state across reconnect",
    sessions,
    async (f) => {
      const session = await f.api.sessions.create({
        api_timeout: 60,
        keepAlive: true,
      });
      await withPlaywright(f, session.connectUrl, async (page) => {
        await navigate(page);
        await page.evaluate(() =>
          Reflect.set(window, "openbaseConformance", "preserved"),
        );
      });
      await withPlaywright(f, session.connectUrl, async (page) => {
        check(
          page.url() === example &&
            (await page.evaluate(() =>
              Reflect.get(window, "openbaseConformance"),
            )) === "preserved",
          "Reconnected browser lost its URL or JavaScript state",
        );
        await f.release(session.id);
      });
    },
  ),
  ordinary(
    "[slow] An unconnected 60-second session reaches TIMED_OUT",
    cover(...sessions, sessionGet),
    async (f) => {
      const session = await f.api.sessions.create({ api_timeout: 60 });
      const started = performance.now();
      const expired = await poll(
        (signal) => f.api.sessions.retrieve(session.id, { signal }),
        ({ status }) => {
          check(
            status === "RUNNING" || status === "TIMED_OUT",
            "Unconnected session left RUNNING without reaching TIMED_OUT",
          );
          return status === "TIMED_OUT";
        },
        85_000,
        "Unconnected session did not time out within the observation window",
        2_000,
      );
      f.timing("createResponseToTimedOutMs", started);
      check(
        expired.endedAt &&
          Date.parse(expired.endedAt) >= Date.parse(session.expiresAt),
        "Session timed out before its advertised expiry",
      );
    },
    { timeoutMs: 115_000 },
  ),
  ordinary(
    "MV3 extension uploads, runs a content script, retrieves and deletes",
    cover(...extensions, extensionGet, ...sessions),
    async (f) => {
      const extension = await uploadExtension(f);
      const retrieved = await f.api.extensions.retrieve(extension.id);
      check(
        retrieved.id === extension.id &&
          retrieved.fileName === extension.fileName,
        "Retrieved extension differs from the uploaded extension",
      );
      const session = await f.api.sessions.create({
        extensionId: extension.id,
        api_timeout: 60,
      });
      await withPlaywright(f, session.connectUrl, async (page) => {
        await navigate(page);
        await page
          .waitForFunction(
            () =>
              document.documentElement.dataset.openbaseConformance === "ran",
            undefined,
            { timeout: 5_000 },
          )
          .catch(() => {
            throw new TestFailure("MV3 content script did not run");
          });
        await f.release(session.id);
      });
      await f.request(extensionDelete, 204, { id: extension.id });
      // The extension reference documents 204. A repeated delete returning 404 is the brief's assumption.
      await f.request(extensionDelete, 404, { id: extension.id });
    },
  ),
  ordinary("Invalid extension ZIP returns 400", extensions, async (f) => {
    const form = new FormData();
    form.set(
      "file",
      new Blob(["invalid ZIP"], { type: "application/zip" }),
      "conformance.zip",
    );
    await f.request(extensionCreate, 400, { body: form });
  }),
  ordinary(
    "Stagehand 4 browserbase.launch and model-free Stagehand.create, pages and title",
    cover(...extensions, ...sessions),
    async (f) => {
      const { browserbase, Stagehand } = await import(
        "@browserbasehq/stagehand"
      );
      check(f.config.key, "Test API key is missing");
      const browser = await browserbase
        .launch({
          apiKey: f.config.key,
          baseUrl: f.config.base.origin,
          api_timeout: 60,
          keepAlive: true,
          clientOptions: {
            fetch: f.fetch,
            timeout: browserTimeout,
            maxRetries: 0,
          },
        })
        .catch(() => {
          throw new TestFailure("Stagehand browserbase.launch failed");
        });
      f.upgrade(101, false);
      try {
        // Stagehand 4.4 exposes browser.context only after Stagehand.create. With
        // no model configured, create starts Stagehand's in-browser worker, which
        // opens its own CDP connection to the session's connectUrl, and makes no
        // model calls.
        await Stagehand.create({ browser });
        const [page] = await browser.context.pages();
        check(page, "Stagehand default page is missing");
        await page.goto(example, {
          waitUntil: "domcontentloaded",
          timeout: browserTimeout,
        });
        check(
          (await page.title()) === pageTitle,
          "Expected the Example Domain title",
        );
      } finally {
        await browser.close();
      }
      for (const operation of [...extensions, ...sessions]) {
        const [method, path] = operation.split(" ");
        check(
          f.exchanges.some(
            (exchange) =>
              exchange.method === method &&
              exchange.path === path &&
              exchange.status >= 200 &&
              exchange.status < 300,
          ),
          `Stagehand did not complete ${operation}`,
        );
      }
    },
    { timeoutMs: 90_000 },
  ),
  ordinary(
    "Project B cannot retrieve, release, debug, log, list or connect to project A resources",
    cover(
      projectList,
      ...sessions,
      sessionGet,
      sessionList,
      debug,
      logs,
      ...extensions,
      extensionGet,
    ),
    async (f) => {
      const { a } = await projectPair(f);
      const extension = await uploadExtension(f);
      check(
        extension.projectId === a.id,
        "Extension was not created in the primary test project",
      );
      const session = await f.api.sessions.create({
        projectId: a.id,
        api_timeout: 60,
      });
      check(f.config.keyB, "Second project key is missing");
      // Cross-scope rejection is the boundary. The hosted reference does not fix 401 versus 404.
      for (const operation of [sessionGet, sessionRelease, debug, logs]) {
        await f.request(operation, [401, 404], {
          id: session.id,
          key: "second",
          ...(operation === sessionRelease
            ? { body: { status: "REQUEST_RELEASE" } }
            : {}),
        });
      }
      for (const operation of [extensionGet, extensionDelete]) {
        await f.request(operation, [401, 404], {
          id: extension.id,
          key: "second",
        });
      }
      const list = await f.request<{ id: string }[]>(sessionList, 200, {
        key: "second",
      });
      check(
        !list.some(({ id }) => id === session.id),
        "Project B list leaked a session from project A",
      );
      const status = await probeUpgrade(
        f,
        legacyUrl(f, session.connectUrl, session.id, f.config.keyB),
        true,
      );
      check(
        status === 401 || status === 404,
        "Project B's legacy CDP attempt was not rejected with 401 or 404",
      );
      check(
        (await f.api.sessions.retrieve(session.id)).status === "RUNNING",
        "Project B's release affected project A's session",
      );
      check(
        (await f.api.extensions.retrieve(extension.id)).id === extension.id,
        "Project B's delete affected project A's extension",
      );
    },
    { secondProject: true },
  ),
  ordinary(
    "Official Python SDK creates, retrieves and releases using base_url",
    cover(...sessions, sessionGet),
    pythonSmoke,
    { timeoutMs: 90_000 },
  ),
];
