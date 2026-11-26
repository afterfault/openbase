// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { once } from "node:events";
import { createServer } from "node:http";
import { toFile } from "@browserbasehq/sdk";
import { expect, test } from "vitest";
import {
  extensionCreate,
  extensionDelete,
  Fixture,
  sessionCreate,
  sessionRelease,
} from "../src/fixture";

test("captures the SDK's multipart stream, and releases even a schema-invalid created session", async () => {
  const key = "synthetic-api-key";
  const signingKey = "synthetic-signing-key";
  const id = "disposable-session";
  const extensionId = "disposable-extension";
  const timestamp = "2026-11-20T00:00:00Z";
  const calls: {
    method?: string;
    path?: string;
    body: string;
    key?: string | string[];
    type?: string;
  }[] = [];
  const server = createServer(async (request, response) => {
    const chunks: Buffer[] = [];
    for await (const chunk of request) chunks.push(chunk);
    calls.push({
      method: request.method,
      path: request.url,
      body: Buffer.concat(chunks).toString(),
      key: request.headers["x-bb-api-key"],
      type: request.headers["content-type"],
    });
    if (request.method === "DELETE") {
      response.writeHead(204).end();
      return;
    }
    response.setHeader("Content-Type", "application/json");
    if (request.url === "/v1/extensions") {
      response.end(
        JSON.stringify({
          id: extensionId,
          fileName: "fixture.zip",
          projectId: "project",
          createdAt: timestamp,
          updatedAt: timestamp,
        }),
      );
      return;
    }
    const isCreate = request.url === "/v1/sessions";
    const session = {
      id,
      projectId: "project",
      status: isCreate ? "RUNNING" : "COMPLETED",
      createdAt: timestamp,
      updatedAt: timestamp,
      startedAt: timestamp,
      expiresAt: "2026-11-20T00:01:00Z",
      keepAlive: false,
      proxyBytes: 0,
      region: "us-west-2",
    };
    response.statusCode = isCreate ? 201 : 200;
    response.end(
      JSON.stringify(
        isCreate
          ? {
              ...session,
              connectUrl: `ws://127.0.0.1/?signingKey=${signingKey}`,
              seleniumRemoteUrl: "https://example.com/selenium",
              signingKey,
              [signingKey]: true,
            }
          : { ...session, endedAt: "2026-11-20T00:00:06Z" },
      ),
    );
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  try {
    const address = server.address();
    if (!address || typeof address === "string")
      throw new Error("No test fixture address");
    const fixture = new Fixture(
      {
        target: "openbase",
        phase: 0,
        base: new URL(`http://127.0.0.1:${address.port}`),
        key,
      },
      [extensionCreate, extensionDelete, sessionCreate, sessionRelease],
    );
    try {
      await fixture.api.extensions.create({
        file: await toFile(Buffer.from("archive-bytes"), "fixture.zip"),
      });
      await fixture.api.sessions.create({ api_timeout: 60 });
      expect([...fixture.violations]).toEqual([
        "POST /v1/sessions HTTP 201: /[redacted] additional property",
      ]);
    } finally {
      await fixture.cleanup();
    }
    expect(calls.map((call) => [call.method, call.path])).toEqual([
      ["POST", "/v1/extensions"],
      ["POST", "/v1/sessions"],
      ["POST", `/v1/sessions/${id}`],
      ["DELETE", `/v1/extensions/${extensionId}`],
    ]);
    expect(calls.every((call) => call.key === key)).toBe(true);
    expect(calls[0].type).toMatch(/^multipart\/form-data; boundary=/);
    expect(calls[0].body).toContain("archive-bytes");
    expect(JSON.parse(calls[1].body)).toEqual({ timeout: 60 });
    expect(JSON.parse(calls[2].body)).toEqual({ status: "REQUEST_RELEASE" });
    expect(fixture.browserMinutes()).toBe(0.1);
    expect(JSON.stringify(fixture.exchanges)).not.toMatch(
      /synthetic-(api|signing)-key|disposable-(session|extension)/,
    );
  } finally {
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    );
  }
});
