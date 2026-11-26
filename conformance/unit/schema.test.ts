// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, test } from "vitest";
import { createValidator, readSpec } from "../src/schema";

const date = "2026-11-20T00:00:00Z";
const session = {
  id: "session",
  projectId: "project",
  createdAt: date,
  updatedAt: date,
  startedAt: date,
  expiresAt: "2026-11-20T00:05:00Z",
  status: "RUNNING",
  proxyBytes: 0,
  keepAlive: false,
  region: "us-west-2",
  userMetadata: { labels: ["one", { nested: true }] },
  connectUrl: "wss://example.com/?signingKey=private",
  seleniumRemoteUrl: "https://example.com/selenium",
  signingKey: "private",
};
const validate = createValidator(readSpec());
const create = (
  data: unknown,
  target: "openbase" | "browserbase" = "openbase",
) => validate("POST /v1/sessions", 201, "application/json", data, target);

describe("published response validation", () => {
  test("composes allOf and permits documented metadata keys", () => {
    expect(create(session)).toEqual({ errors: [], extras: [] });
    expect(create({ ...session, signingKey: undefined }).errors).toContain(
      "/ signingKey required",
    );
    expect(create({ ...session, startedAt: undefined }).errors).toContain(
      "/ startedAt required",
    );
    const { signingKey: _key, ...optionalConnectionFields } = session;
    expect(
      validate(
        "GET /v1/sessions/{id}",
        200,
        "application/json",
        optionalConnectionFields,
        "openbase",
      ).errors,
    ).toEqual([]);
  });

  test("rejects bad dates, URLs, types and enum values", () => {
    expect(
      create({
        ...session,
        createdAt: "2026-11-20",
        connectUrl: "relative",
        keepAlive: 1,
        region: "unknown",
      }).errors,
    ).toEqual(
      expect.arrayContaining([
        "/createdAt format",
        "/connectUrl format",
        "/keepAlive type",
        "/region enum",
      ]),
    );
  });

  test("flags extras for OpenBase and only inventories them for Browserbase", () => {
    const extra = { ...session, extraField: "private" };
    expect(create(extra)).toEqual({
      errors: ["/extraField additional property"],
      extras: ["/extraField"],
    });
    expect(create(extra, "browserbase")).toEqual({
      errors: [],
      extras: ["/extraField"],
    });
  });

  test("handles nested extras, nullable cursors and response media types", () => {
    const data = { data: [], limit: 20, nextCursor: null };
    expect(
      validate("GET /v1/labels", 200, "application/json", data, "openbase")
        .errors,
    ).toEqual([]);
    expect(
      validate(
        "GET /v1/downloads/{id}",
        200,
        "application/octet-stream",
        Uint8Array.of(1),
        "openbase",
      ).errors,
    ).toEqual([]);
    expect(
      validate("GET /v1/downloads/{id}", 200, "text/html", "file", "openbase")
        .errors,
    ).not.toEqual([]);
    const nested = { id: "id", name: "test", extra: 1 };
    const debug = {
      debuggerFullscreenUrl: "https://example.com/",
      debuggerUrl: "https://example.com/",
      wsUrl: "wss://example.com/",
      pages: [
        {
          ...nested,
          url: "about:blank",
          faviconUrl: "data:,",
          title: "",
          debuggerUrl: "https://example.com/",
          debuggerFullscreenUrl: "https://example.com/",
        },
      ],
    };
    expect(
      validate(
        "GET /v1/sessions/{id}/debug",
        200,
        "application/json",
        debug,
        "browserbase",
      ).extras,
    ).toEqual(["/pages/0/extra", "/pages/0/name"]);
  });

  test("validates undocumented errors against the published shared envelope", () => {
    const error = {
      statusCode: 401,
      error: "Unauthorized",
      message: "Missing key",
    };
    expect(
      validate("GET /v1/projects", 401, "application/json", error, "openbase")
        .errors,
    ).toEqual([]);
    expect(
      validate(
        "GET /v1/projects",
        401,
        "application/json",
        { ...error, statusCode: 400 },
        "openbase",
      ).errors,
    ).toContain("/statusCode does not match HTTP status");
    expect(
      validate("GET /v1/projects", 201, "application/json", [], "openbase")
        .errors,
    ).not.toEqual([]);
  });
});
