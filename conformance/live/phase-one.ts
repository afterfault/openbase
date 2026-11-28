// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { randomUUID } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";
import { toFile } from "@browserbasehq/sdk";
import { strFromU8, unzipSync } from "fflate";
import type { ConformanceCase } from "../src/cases";
import { cover } from "../src/coverage-matrix";
import {
  check,
  contextDelete,
  downloadDelete,
  labelDelete,
  projectList,
  sessionCreate,
  sessionGet,
  sessionList,
  sessionRelease,
} from "../src/fixture";
import { navigate, poll, withPlaywright } from "./browser";

const sessions = cover(sessionCreate, sessionRelease);
const contextCreate = "POST /v1/contexts";
const contextGet = "GET /v1/contexts/{id}";
const contextUpdate = "PUT /v1/contexts/{id}";
const sessionUpload = "POST /v1/sessions/{id}/uploads";
const downloadList = "GET /v1/downloads";
const downloadGet = "GET /v1/downloads/{id}";
const downloadZip = "GET /v1/sessions/{id}/downloads";
const recording = "GET /v1/sessions/{id}/recording";
type ReplayList = {
  pageCount?: number;
  pages: { pageId: string; startTimeMs: number; endTimeMs: number }[];
};
type DownloadList = {
  downloads?: { status: string; downloadUrl?: string }[];
};
const replays = "GET /v1/sessions/{id}/replays";
const replayPage = "GET /v1/sessions/{id}/replays/{pageId}";
const recordingDownloadsCreate = "POST /v1/sessions/{id}/recording/downloads";
const recordingDownloadsList = "GET /v1/sessions/{id}/recording/downloads";
const labelCreate = "POST /v1/labels";
const labelList = "GET /v1/labels";
const labelUpdate = "PATCH /v1/labels/{labelId}";
const labelSet = "PUT /v1/sessions/{id}/labels";
const projectUsage = "GET /v1/projects/{id}/usage";

const phaseOneCase = (
  name: string,
  operations: readonly string[],
  run: ConformanceCase["run"],
): ConformanceCase => ({ name, phase: 1, operations, run, timeoutMs: 110_000 });

export const phaseOne = [
  phaseOneCase(
    "Context restores cookies and localStorage in a new browser",
    cover(contextCreate, contextGet, contextDelete, ...sessions),
    async (f) => {
      const name = `conformance-${randomUUID()}`;
      const context = await f.api.contexts.create({ name });
      const retrieved = await f.api.contexts.retrieve(context.id);
      check(
        retrieved.id === context.id && retrieved.name === name,
        "Retrieved context does not match created context",
      );
      const first = await f.api.sessions.create({
        api_timeout: 60,
        keepAlive: true,
        browserSettings: { context: { id: context.id, persist: true } },
      });
      await withPlaywright(f, first.connectUrl, async (page) => {
        await navigate(page);
        await page
          .context()
          .addCookies([
            { name: "openbaseConformance", value: "restored", url: page.url() },
          ]);
        await page.evaluate(() =>
          localStorage.setItem("openbaseConformance", "restored"),
        );
        await f.release(first.id);
      });
      // The context guide documents a delay but does not specify a readiness endpoint.
      await delay(5_000);
      const second = await f.api.sessions.create({
        api_timeout: 60,
        keepAlive: true,
        browserSettings: { context: { id: context.id, persist: false } },
      });
      await withPlaywright(f, second.connectUrl, async (page) => {
        await navigate(page);
        const state = await page.evaluate(() => ({
          cookie: document.cookie
            .split("; ")
            .includes("openbaseConformance=restored"),
          value: localStorage.getItem("openbaseConformance"),
        }));
        check(
          state.cookie && state.value === "restored",
          "A new session did not restore both the cookie and localStorage",
        );
        await f.release(second.id);
      });
    },
  ),
  {
    ...phaseOneCase(
      "Deprecated SDK context update returns upload metadata (OpenBase only)",
      cover(contextCreate, contextUpdate, contextDelete),
      async (f) => {
        const context = await f.api.contexts.create();
        const updated = await f.api.contexts.update(context.id);
        check(
          updated.id === context.id && !!updated.uploadUrl,
          "Deprecated update did not return its SDK upload metadata",
        );
      },
    ),
    openbaseOnly: true,
  },
  phaseOneCase(
    "Session Uploads API puts remote file bytes into an HTML file input",
    cover(...sessions, sessionUpload),
    async (f) => {
      const file = "openbase-conformance.txt";
      const contents = "Conformance upload bytes.";
      const session = await f.api.sessions.create({
        api_timeout: 60,
        keepAlive: true,
      });
      await f.api.sessions.uploads.create(session.id, {
        file: await toFile(Buffer.from(contents), file, { type: "text/plain" }),
      });
      await withPlaywright(f, session.connectUrl, async (page) => {
        await page.setContent('<input type="file" id="upload">');
        // Locator.setInputFiles can transfer local bytes itself. CDP must use the remote file.
        const cdp = await page.context().newCDPSession(page);
        const { root } = await cdp.send("DOM.getDocument");
        const { nodeId } = await cdp.send("DOM.querySelector", {
          nodeId: root.nodeId,
          selector: "#upload",
        });
        check(nodeId > 0, "CDP could not find the fixture input");
        await cdp.send("DOM.setFileInputFiles", {
          nodeId,
          files: [`/tmp/.uploads/${file}`],
        });
        const attached = await page
          .locator("#upload")
          .evaluate(async (node) => {
            const upload = (node as HTMLInputElement).files?.[0];
            return upload && { name: upload.name, text: await upload.text() };
          });
        check(
          attached?.name === file && attached.text === contents,
          "Remote input did not contain the uploaded name and bytes",
        );
        await f.release(session.id);
      });
    },
  ),
  phaseOneCase(
    "Downloads list, Accept negotiation, legacy ZIP and deletion",
    cover(...sessions, downloadList, downloadGet, downloadZip, downloadDelete),
    async (f) => {
      const filename = "openbase-conformance.txt";
      const payload = "Conformance download bytes.";
      const session = await f.api.sessions.create({
        api_timeout: 90,
        keepAlive: true,
      });
      await withPlaywright(f, session.connectUrl, async (page) => {
        const cdp = await page.context().newCDPSession(page);
        await cdp.send("Browser.setDownloadBehavior", {
          behavior: "allow",
          downloadPath: "downloads",
          eventsEnabled: true,
        });
        await page.setContent(
          `<a download="${filename}" href="data:text/plain,${encodeURIComponent(payload)}">Download</a>`,
        );
        await Promise.all([
          page.waitForEvent("download"),
          page.getByText("Download").click(),
        ]);

        const list = await poll(
          (signal) =>
            f.api.downloads.list({ sessionId: session.id }, { signal }),
          ({ downloads }) => {
            for (const file of downloads) {
              if (file.sessionId === session.id)
                f.track(downloadDelete, file.id);
            }
            return downloads.some(
              (file) =>
                file.filename === filename && file.sessionId === session.id,
            );
          },
          20_000,
          "Downloaded file did not appear in the session download list",
          2_000,
        );
        const file = list.downloads.find(
          (entry) =>
            entry.filename === filename && entry.sessionId === session.id,
        );
        check(file, "Download list did not return a matching file");
        const metadata = await f.api.downloads.retrieve(file.id, {
          headers: { Accept: "application/json" },
        });
        check(
          metadata.id === file.id &&
            metadata.sessionId === session.id &&
            metadata.size === Buffer.byteLength(payload),
          "Download metadata differs from the saved file",
        );
        const bytes = await f.request<Uint8Array>(downloadGet, 200, {
          id: file.id,
          accept: "application/octet-stream",
        });
        check(
          new TextDecoder().decode(bytes) === payload,
          "Octet-stream response did not contain the downloaded bytes",
        );

        // The SDK advertises application/zip. Archived filenames may gain a server timestamp.
        const archive = await f.api.sessions.downloads.list(session.id);
        const members = Object.entries(
          unzipSync(new Uint8Array(await archive.arrayBuffer())),
        );
        check(
          members.some(
            ([path, content]) =>
              path.includes("openbase-conformance") &&
              strFromU8(content) === payload,
          ),
          "Legacy ZIP did not contain the downloaded fixture",
        );
        await f.request(downloadDelete, 204, { id: file.id });
        await f.release(session.id);
      });
    },
  ),
  phaseOneCase(
    "Deprecated SDK recording contains rrweb events",
    cover(...sessions, recording),
    async (f) => {
      const session = await f.api.sessions.create({
        api_timeout: 60,
        keepAlive: true,
        browserSettings: { recordSession: true },
      });
      await withPlaywright(f, session.connectUrl, async (page) => {
        await navigate(page);
        await page.evaluate(() => {
          document.body.dataset.rrwebFixture = "touched";
        });
        await f.release(session.id);
      });
      // The SDK types describe rrweb events; current hosted docs emphasize HLS and MP4.
      await poll(
        (signal) => f.api.sessions.recording.retrieve(session.id, { signal }),
        (events) =>
          events.some(
            (event) =>
              event.sessionId === session.id &&
              event.timestamp > 0 &&
              event.type === 2,
          ),
        20_000,
        "Legacy recording did not contain a full rrweb snapshot",
      );
    },
  ),
  phaseOneCase(
    "Labels create, rename, list, replace and clear session assignments",
    cover(
      ...sessions,
      sessionGet,
      labelCreate,
      labelList,
      labelUpdate,
      labelSet,
      labelDelete,
    ),
    async (f) => {
      const name = `conformance-${randomUUID()}`;
      const created = await f.api.labels.create({ name });
      const nextName = `${name}-renamed`;
      const updated = await f.api.labels.update(created.id, { name: nextName });
      check(
        updated.id === created.id && updated.name === nextName,
        "Label rename did not preserve its ID",
      );
      const listed = await f.api.labels.list({ limit: 100 });
      check(
        listed.data.some(
          ({ id, name }) => id === created.id && name === nextName,
        ),
        "Label list omitted the renamed label",
      );
      const session = await f.api.sessions.create({ api_timeout: 60 });
      const assigned = await f.api.sessions.setLabels(session.id, {
        labels: [nextName],
      });
      check(
        assigned.labels.length === 1 && assigned.labels[0].id === created.id,
        "Session label assignment returned a different label",
      );
      const retrieved = await f.api.sessions.retrieve(session.id, {
        includeLabels: true,
      });
      check(
        retrieved.labels?.some(({ id }) => id === created.id),
        "Session retrieval with includeLabels omitted the assignment",
      );
      const cleared = await f.api.sessions.setLabels(session.id, {
        labels: [],
      });
      check(
        cleared.labels.length === 0,
        "Replacing session labels with an empty set did not clear assignments",
      );
    },
  ),
  phaseOneCase(
    "Project usage has browserMinutes and proxyBytes counters",
    cover(projectList, projectUsage),
    async (f) => {
      const [project] = await f.api.projects.list();
      check(project, "Authenticated key returned an empty project list");
      await f.request(projectUsage, 200, { id: project.id });
    },
  ),
  phaseOneCase(
    "Session metadata q finds an exact match and excludes a non-match",
    cover(...sessions, sessionList),
    async (f) => {
      const runId = randomUUID();
      const session = await f.api.sessions.create({
        api_timeout: 60,
        userMetadata: { conformance: runId },
      });
      const query = (id: string) => `user_metadata['conformance']:'${id}'`;
      await poll(
        (signal) => f.api.sessions.list({ q: query(runId) }, { signal }),
        (matches) => matches.length === 1 && matches[0].id === session.id,
        5_000,
        "Metadata query did not return exactly the matching session",
      );
      const noMatches = await f.api.sessions.list({ q: query(randomUUID()) });
      check(
        noMatches.length === 0,
        "Metadata query returned a non-matching session",
      );
    },
  ),
  phaseOneCase(
    "Browser does not report automation (navigator.webdriver is false)",
    cover(...sessions),
    async (f) => {
      const session = await f.api.sessions.create({ api_timeout: 60 });
      await withPlaywright(f, session.connectUrl, async (page) => {
        await navigate(page);
        const webdriver = await page.evaluate(() => navigator.webdriver);
        check(webdriver === false, "navigator.webdriver was not false");
        await f.release(session.id);
      });
    },
  ),
  {
    ...phaseOneCase(
      "Egress proxy blocks metadata and private addresses (OpenBase only)",
      cover(...sessions),
      async (f) => {
        const session = await f.api.sessions.create({ api_timeout: 60 });
        await withPlaywright(f, session.connectUrl, async (page) => {
          for (const target of [
            "http://169.254.169.254/latest/meta-data/",
            "http://10.255.255.1/",
          ]) {
            const response = await page
              .goto(target, { timeout: 15_000 })
              .catch(() => null);
            check(
              !response || response.status() === 403,
              `${target} was reachable from the session`,
            );
          }
          await navigate(page);
          await f.release(session.id);
        });
      },
    ),
    openbaseOnly: true,
  },
  phaseOneCase(
    "Replays render HLS per page and MP4 downloads complete",
    cover(
      ...sessions,
      replays,
      replayPage,
      recordingDownloadsCreate,
      recordingDownloadsList,
    ),
    async (f) => {
      const session = await f.api.sessions.create({
        api_timeout: 60,
        keepAlive: true,
        browserSettings: { recordSession: true },
      });
      await withPlaywright(f, session.connectUrl, async (page) => {
        await navigate(page);
        await page.evaluate(() => {
          document.body.style.background = "#f4d35e";
        });
        await new Promise((resolve) => setTimeout(resolve, 1500));
        await f.release(session.id);
      });
      const headers = { "X-BB-API-Key": f.config.key ?? "" };
      const api = (path: string, init?: RequestInit) =>
        fetch(new URL(path, f.config.base), { ...init, headers });
      const list = await poll(
        async (): Promise<ReplayList> =>
          (await api(`/v1/sessions/${session.id}/replays`)).json(),
        (body: ReplayList) => (body.pageCount ?? 0) > 0,
        90_000,
        "Replay pages were not rendered",
      );
      const first = list.pages[0];
      check(
        first.endTimeMs >= first.startTimeMs && first.startTimeMs > 0,
        "Replay page times are invalid",
      );
      const playlist = await api(
        `/v1/sessions/${session.id}/replays/${first.pageId}`,
      );
      const text = await playlist.text();
      check(
        playlist.status === 200 && text.startsWith("#EXTM3U"),
        "Replay page is not an HLS playlist",
      );
      const segment = text
        .split("\n")
        .find((line) => line && !line.startsWith("#"));
      check(segment, "Playlist has no segments");
      const media = await fetch(new URL(segment, f.config.base));
      check(
        media.status === 200 && (await media.arrayBuffer()).byteLength > 0,
        "Replay segment could not be fetched",
      );
      const requested = await api(
        `/v1/sessions/${session.id}/recording/downloads`,
        { method: "POST" },
      );
      check(
        requested.status === 202,
        `Recording download request returned ${requested.status}`,
      );
      const done = await poll(
        async (): Promise<DownloadList> =>
          (await api(`/v1/sessions/${session.id}/recording/downloads`)).json(),
        (body: DownloadList) =>
          !!body.downloads?.length &&
          body.downloads.every(
            (d) => d.status === "COMPLETED" || d.status === "FAILED",
          ),
        120_000,
        "MP4 downloads did not finish",
      );
      const download = done.downloads?.[0];
      check(
        download?.status === "COMPLETED" && download?.downloadUrl,
        "MP4 download failed",
      );
      const mp4 = new Uint8Array(
        await (await fetch(download?.downloadUrl ?? "")).arrayBuffer(),
      );
      check(
        new TextDecoder().decode(mp4.slice(4, 8)) === "ftyp",
        "Download is not an MP4 file",
      );
    },
  ),
];
