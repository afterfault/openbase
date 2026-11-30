// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { randomUUID } from "node:crypto";
import { lstat, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import Browserbase, { toFile } from "@browserbasehq/sdk";
import {
  browserbase,
  getExtensionArchive,
  localBrowser,
  type StagehandBrowser,
} from "@browserbasehq/stagehand";
import { unzipSync } from "fflate";
import { type Browser, type BrowserContext, type Cookie, chromium, type Page } from "playwright";
import type { ProviderName, RunnerName } from "./result.js";
import type { Requirement } from "./task.js";

export const uploadName = "report-q3.csv";
export const uploadContent = "quarter,total\nQ3,42\n";
const remoteUpload = `/tmp/.uploads/${uploadName}`;
const allRequirements: Requirement[] = ["contexts", "uploads", "downloads", "keepAlive"];
// Extra Chromium flags for local runs, e.g. --host-resolver-rules for the fixture hosts.
const localArgs = (process.env.TASKS_LOCAL_CHROMIUM_ARGS ?? "")
  .split("\n")
  .map((arg) => arg.trim())
  .filter(Boolean);

export type RemoteOptions = { apiKey: string; baseUrl: string };
export type Lease = {
  id: string;
  cdpUrl: string;
  remote?: RemoteOptions;
  uploadPath?: string;
  connect: (grader?: boolean) => Promise<Browser>;
  captureDownloads: (page: Page) => void;
  download: (name: string) => Promise<Uint8Array | undefined>;
  detachOwner: () => Promise<void>;
  release: () => Promise<void>;
};

async function attach(cdpUrl: string, isLocal: boolean, grader = false): Promise<Browser> {
  return chromium.connectOverCDP(cdpUrl, {
    timeout: 15_000,
    isLocal,
    noDefaults: grader || !isLocal,
  });
}

function cleanup(...actions: (() => Promise<unknown>)[]): () => Promise<void> {
  return async () => {
    const failures: string[] = [];
    for (const action of actions) {
      try {
        await action();
      } catch (error) {
        failures.push(error instanceof Error ? error.message : String(error));
      }
    }
    if (failures.length) throw new Error(failures.join("; ").slice(0, 300));
  };
}

function localLease(
  id: string,
  cdpUrl: string,
  downloadsDir: string,
  uploadPath: string | undefined,
  close: () => Promise<void>,
  detachOwner: () => Promise<void>,
): Lease {
  const downloads = new Map<string, Promise<Buffer>>();
  return {
    id,
    cdpUrl,
    uploadPath,
    connect: (grader) => attach(cdpUrl, true, grader),
    captureDownloads: (page) => {
      page.on("download", (download) => {
        const content = download.path().then((path) => readFile(path));
        // The connection may disappear before grading. Keep the rejection handled until then.
        void content.catch(() => {});
        downloads.set(download.suggestedFilename(), content);
      });
    },
    download: async (name) => {
      for (let i = 0; i <= 20; i++) {
        const content = downloads.get(name);
        if (content) return content;
        if ((await readdir(downloadsDir)).includes(name)) return readFile(join(downloadsDir, name));
        if (i < 20) await delay(250);
      }
    },
    release: close,
    detachOwner,
  };
}

export type Attempt = {
  open: () => Promise<Lease>;
  close: () => Promise<void>;
};

export type Provider = {
  requirements: ReadonlySet<Requirement>;
  attempt: (requires: readonly Requirement[]) => Promise<Attempt>;
};

export function providerConfig(name: ProviderName, runner: RunnerName): Provider {
  if (name === "local")
    return {
      requirements: new Set(allRequirements),
      attempt: (requires) => localAttempt(runner, requires),
    };

  const apiKey =
    name === "openbase" ? process.env.OPENBASE_API_KEY : process.env.BROWSERBASE_API_KEY;
  const baseUrl =
    name === "openbase" ? process.env.OPENBASE_BASE_URL : "https://api.browserbase.com";
  if (!apiKey || !baseUrl) {
    throw new Error(
      name === "openbase"
        ? "Set OPENBASE_BASE_URL and OPENBASE_API_KEY"
        : "Set BROWSERBASE_API_KEY",
    );
  }
  const url = URL.parse(baseUrl);
  if (
    !url ||
    !["http:", "https:"].includes(url.protocol) ||
    url.username ||
    url.password ||
    url.search ||
    url.hash
  ) {
    throw new Error(
      "Provider base URL must be an HTTP(S) URL without credentials, query or fragment",
    );
  }
  const remote: RemoteOptions = { apiKey, baseUrl: baseUrl.replace(/\/+$/, "") };
  const sdk = new Browserbase({ apiKey, baseURL: remote.baseUrl, timeout: 20_000, maxRetries: 0 });
  const requirements = new Set<Requirement>(name === "openbase" ? ["keepAlive"] : allRequirements);
  if (name === "openbase") {
    for (const requirement of (process.env.OPENBASE_TASK_FEATURES ?? "")
      .split(",")
      .filter(Boolean)) {
      const feature = allRequirements.find((value) => value === requirement.trim());
      if (!feature) throw new Error("OPENBASE_TASK_FEATURES contains an unknown feature");
      requirements.add(feature);
    }
  }
  return {
    requirements,
    attempt: (requires) => remoteAttempt(sdk, remote, runner, requires, name === "openbase"),
  };
}

async function localAttempt(
  runner: RunnerName,
  requires: readonly Requirement[],
): Promise<Attempt> {
  const dir = await mkdtemp(join(tmpdir(), "openbase-tasks-"));
  const profile = join(dir, "profile");
  const downloadsDir = join(dir, "downloads");
  const uploadPath = requires.includes("uploads") ? join(dir, uploadName) : undefined;
  // Retries cover Chromium helper processes that exit a moment after the browser.
  const close = () => rm(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
  try {
    await mkdir(downloadsDir);
    if (uploadPath) await writeFile(uploadPath, uploadContent);
  } catch (error) {
    await close();
    throw error;
  }
  async function launch(): Promise<Lease> {
    if (runner === "stagehand") {
      const browser = await localBrowser.launch({
        // TASKS_LOCAL_HEADFUL=1 runs a windowed browser (give it a DISPLAY, or an
        // executable that brings its own); TASKS_LOCAL_IGNORE_DEFAULT_ARGS=1 drops
        // Stagehand's default flags so TASKS_LOCAL_CHROMIUM_ARGS is the whole set.
        // Together they let the local baseline match another provider's launch.
        headless: process.env.TASKS_LOCAL_HEADFUL !== "1",
        ...(process.env.TASKS_LOCAL_IGNORE_DEFAULT_ARGS === "1" && {
          ignoreDefaultArgs: true as const,
        }),
        // The same window as the OpenBase and Playwright paths below.
        viewport: { width: 1440, height: 1000 },
        locale: "en-US",
        userDataDir: profile,
        preserveUserDataDir: true,
        acceptDownloads: true,
        downloadsPath: downloadsDir,
        // Playwright adds this itself; without it the first cookie read waits ~25 s for a D-Bus keyring.
        args: ["--restore-last-session", "--password-store=basic", ...localArgs],
        ...(process.env.STAGEHAND_CHROME_PATH
          ? { executablePath: process.env.STAGEHAND_CHROME_PATH }
          : {}),
      });
      const cdpUrl = browser.cdpUrl;
      if (!cdpUrl) {
        await browser.close();
        throw new Error("Stagehand local browser did not expose a CDP URL");
      }
      // Stagehand's extension serves one client at a time and the runner subprocess
      // must be that client, so the harness gives up its launch handle at once. The
      // browser keeps running; release closes it over plain CDP.
      await browser.disconnect();
      return localLease(
        randomUUID(),
        cdpUrl,
        downloadsDir,
        uploadPath,
        async () => {
          const connection = await attach(cdpUrl, true, true);
          try {
            const session = await connection.newBrowserCDPSession();
            await session.send("Browser.close").catch((error: unknown) => {
              if (connection.isConnected()) throw error;
            });
          } finally {
            await connection.close();
          }
          // Browser.close returns before Chromium exits. Removing or reusing the
          // profile while it still writes fails (ENOTEMPTY, profile in use), so wait
          // for the endpoint to go and for Chromium to drop its SingletonLock.
          const version = `http://${new URL(cdpUrl).host}/json/version`;
          const lock = join(profile, "SingletonLock");
          for (let i = 0; i < 100; i++) {
            const up = await fetch(version, { signal: AbortSignal.timeout(1_000) }).then(
              () => true,
              () => false,
            );
            const locked = await lstat(lock).then(
              () => true,
              () => false,
            );
            if (!up && !locked) return;
            await delay(100);
          }
          throw new Error("Stagehand local browser did not exit after Browser.close");
        },
        async () => {},
      );
    }

    const context = await chromium.launchPersistentContext(profile, {
      args: [
        "--remote-debugging-address=127.0.0.1",
        "--remote-debugging-port=0",
        "--restore-last-session",
        ...localArgs,
      ],
      locale: "en-US",
      acceptDownloads: true,
      downloadsPath: downloadsDir,
      viewport: { width: 1440, height: 1000 },
    });
    try {
      const [port, endpoint] = (await readFile(join(profile, "DevToolsActivePort"), "utf8"))
        .trim()
        .split("\n");
      if (!port || !endpoint) throw new Error("Chromium did not expose a CDP endpoint");
      return localLease(
        randomUUID(),
        `ws://127.0.0.1:${port}${endpoint}`,
        downloadsDir,
        uploadPath,
        () => context.close(),
        async () => {},
      );
    } catch (error) {
      await context.close();
      throw error;
    }
  }

  let sessionCookies: Cookie[] | undefined;
  return {
    close,
    open: async () => {
      const lease = await launch();
      if (!requires.includes("contexts")) return lease;
      if (sessionCookies) {
        try {
          const connection = await lease.connect(true);
          try {
            await defaultContext(connection).addCookies(sessionCookies);
          } finally {
            await connection.close();
          }
        } catch (error) {
          await lease.release();
          throw error;
        }
        return lease;
      }
      return {
        ...lease,
        release: async () => {
          // Chromium drops session cookies on shutdown even when the profile directory is reused.
          // Keep this part of the saved context in memory between local sessions.
          try {
            const connection = await lease.connect(true);
            try {
              sessionCookies = (await defaultContext(connection).cookies()).filter(
                (cookie) => cookie.expires === -1,
              );
            } finally {
              await connection.close();
            }
          } finally {
            await lease.release();
          }
        },
      };
    },
  };
}

async function remoteAttempt(
  sdk: Browserbase,
  remote: RemoteOptions,
  runner: RunnerName,
  requires: readonly Requirement[],
  openbase: boolean,
): Promise<Attempt> {
  const contextId = requires.includes("contexts") ? (await sdk.contexts.create()).id : undefined;
  const keepAlive = requires.includes("keepAlive");
  return {
    close: async () => {
      if (contextId) await sdk.contexts.delete(contextId);
    },
    open: async () => {
      let extensionId: string | undefined;
      let owner: StagehandBrowser | undefined;
      let sessionId: string | undefined;
      let detached = false;
      const release = cleanup(
        async () => {
          if (owner && !detached) await owner.close();
          else if (sessionId) await sdk.sessions.update(sessionId, { status: "REQUEST_RELEASE" });
        },
        async () => {
          if (extensionId) await sdk.extensions.delete(extensionId);
        },
      );

      try {
        if (runner === "stagehand") {
          const archive = await getExtensionArchive();
          extensionId = (
            await sdk.extensions.create({
              file: await toFile(Buffer.from(archive), "stagehand.zip"),
            })
          ).id;
        }
        const params = {
          timeout: 600,
          keepAlive,
          browserSettings: {
            viewport: { width: 1440, height: 1000 },
            ...(contextId && { context: { id: contextId, persist: true } }),
            // An eval run is automation: never stealth, even with a personal context.
            ...(openbase && { mode: "automation" }),
          },
          ...(extensionId && { extensionId }),
        };
        if (runner === "stagehand") {
          owner = await browserbase.launch({
            ...remote,
            ...params,
            clientOptions: { timeout: 20_000, maxRetries: 0 },
          });
          sessionId = owner.sessionId;
          if (!sessionId) throw new Error("Stagehand did not return a session ID");
        }
        const session = sessionId
          ? await sdk.sessions.retrieve(sessionId)
          : await sdk.sessions.create(params);
        const { id, connectUrl } = session;
        sessionId = id;
        if (!id || !connectUrl) throw new Error("Provider did not return a session ID and CDP URL");

        const upload = requires.includes("uploads");
        if (upload)
          await sdk.sessions.uploads.create(id, {
            file: await toFile(Buffer.from(uploadContent), uploadName),
          });

        return {
          id,
          cdpUrl: connectUrl,
          remote,
          uploadPath: upload ? remoteUpload : undefined,
          connect: () => attach(connectUrl, false),
          captureDownloads: () => {},
          download: async (name) => {
            for (let attempt = 0; attempt < 5; attempt++) {
              try {
                const response = await sdk.sessions.downloads.list(id);
                const body = new Uint8Array(await response.arrayBuffer());
                if (body.length) {
                  const files = unzipSync(body, {
                    filter: (entry) =>
                      basename(entry.name) === name && entry.originalSize <= 32 * 1024 * 1024,
                  });
                  const file = Object.entries(files).find(([path]) => basename(path) === name)?.[1];
                  if (file) return file;
                }
              } catch (error) {
                if (!(error instanceof Browserbase.NotFoundError)) throw error;
              }
              if (attempt < 4) await delay(1_000);
            }
          },
          detachOwner: async () => {
            if (owner && !detached) await owner.disconnect();
            detached = true;
          },
          release,
        };
      } catch (error) {
        await release();
        throw error;
      }
    },
  };
}

export function defaultContext(browser: Browser): BrowserContext {
  const context = browser.contexts()[0];
  if (!context) throw new Error("CDP connection did not expose a default browser context");
  return context;
}

export async function attachUpload(
  page: Page,
  uploadPath: string | undefined,
  remote: boolean,
): Promise<void> {
  if (!uploadPath) throw new Error("No upload was provisioned for this task");
  const input = page.locator('input[type="file"]').first();
  if (!remote) return input.setInputFiles(uploadPath);
  const session = await page.context().newCDPSession(page);
  try {
    const { root } = await session.send("DOM.getDocument");
    const { nodeId } = await session.send("DOM.querySelector", {
      nodeId: root.nodeId,
      selector: 'input[type="file"]',
    });
    if (!nodeId) throw new Error("File input is missing");
    await session.send("DOM.setFileInputFiles", { nodeId, files: [uploadPath] });
  } finally {
    await session.detach();
  }
}
